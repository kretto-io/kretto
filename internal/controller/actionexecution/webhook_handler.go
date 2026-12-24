package actionexecution

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	aestatus "github.com/kretto-io/kretto/internal/actionexecutionstatus"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/tlsconfig"
)

const (
	// deliveryRequeueInterval is how soon a delivery is re-checked after a retryable reconcile error
	deliveryRequeueInterval = 1 * time.Minute

	// deliveryStuckWindow is how long delivery progress is awaited. When the attempts make no
	// progress for longer and no next attempt is scheduled, the delivery is finalized as Failed
	// with a reason, so the record does not stay in Pending/Retrying forever
	deliveryStuckWindow = 30 * time.Minute

	// maxRejectionBodyBytes caps how much of the receiver response body lands in the attempt error
	maxRejectionBodyBytes = 512

	// immediateRetryDelay is the "retry now" pause used when the next attempt timestamp has
	// already passed or is missing. controller-runtime treats a zero RequeueAfter as "do not
	// requeue", which would drop the object from work until the next event.
	immediateRetryDelay = time.Millisecond
)

func (r *Reconciler) handleWebhook(ctx context.Context, actionExec *actionv1.ActionExecution) (*ctrl.Result, error) {
	// Only a recorded outcome is notified. Without an outcome the delivery is neither
	// initialized nor run
	if actionExec.Status.Outcome == nil {
		return r.finalizeDeliveryWithoutOutcome(ctx, actionExec)
	}

	tracingCtx := ctx
	if actionExec.Annotations != nil {
		tracingCtx = observability.ExtractTracingFields(ctx, actionExec.Annotations)
	}

	// Read the parent Action to check the webhook configuration
	action := &actionv1.Action{}
	err := r.APIClient.Get(ctx, types.NamespacedName{
		Name:      actionExec.Spec.ParentRef.Name,
		Namespace: actionExec.Namespace,
	}, action)

	if err != nil {
		if k8s_errors.IsNotFound(err) {
			r.logger.DebugwCtx(ctx, "", "Parent Action not found, webhook delivery skipped", "action", actionExec.Spec.ParentRef.Name)

			return r.finalizeDeliveryAfterParentDeleted(ctx, actionExec)
		}

		return nil, fmt.Errorf("failed to get parent Action: %w", err)
	}

	// Check whether webhook delivery is needed
	if !r.isWebhookConfigured(action) {
		return r.finalizeDeliveryWithoutWebhook(ctx, actionExec)
	}

	// Initialize the delivery status when it is not initialized yet
	if actionExec.Status.Delivery == nil {
		return r.initDelivery(ctx, actionExec)
	}

	// Handle the delivery according to its current state
	switch actionExec.Status.Delivery.State {
	case actionv1.DeliveryStatePending, actionv1.DeliveryStateRetrying:
		return r.processDelivery(tracingCtx, actionExec, action)

	case actionv1.DeliveryStateDelivered, actionv1.DeliveryStateFailed:
		// The delivery is finished (successfully or not)
		return nil, nil
	}

	return nil, nil
}

// isWebhookConfigured reports whether the Action configures a webhook
func (r *Reconciler) isWebhookConfigured(action *actionv1.Action) bool {
	return action.Spec.Params != nil && action.Spec.Params.Completion.Webhook != nil && action.Spec.Params.Completion.Webhook.URL != ""
}

// initDelivery initializes the delivery status
func (r *Reconciler) initDelivery(ctx context.Context, actionExec *actionv1.ActionExecution) (*ctrl.Result, error) {
	_, err := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
		Writer:  aestatus.WriterDeliveryInit,
		HasBase: true,
		Mutate: func(exec *actionv1.ActionExecution) {
			// A concurrent pass may have initialized the delivery meanwhile: do not overwrite it
			if exec.Status.Outcome == nil || exec.Status.Delivery != nil {
				return
			}

			exec.Status.Delivery = &actionv1.DeliveryStatus{
				State:    actionv1.DeliveryStatePending,
				Attempts: []actionv1.DeliveryAttempt{},
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to init delivery status: %w", err)
	}

	r.logger.DebugwCtx(ctx, "", "Initialized webhook delivery", "execution", actionExec.Name)

	r.startupEvents <- event.GenericEvent{
		Object: actionExec,
	}

	return nil, nil
}

// processDelivery performs the webhook delivery
func (r *Reconciler) processDelivery(ctx context.Context, actionExec *actionv1.ActionExecution, action *actionv1.Action) (*ctrl.Result, error) {
	// Check the attempt limit
	maxAttempts := r.getMaxAttempts(action)
	currentAttempts := deliveryAttemptsInRound(actionExec.Status.Delivery.Attempts)

	if currentAttempts >= maxAttempts {
		return r.markDeliveryFailed(ctx, actionExec, fmt.Sprintf("exceeded maximum attempts (%d)", maxAttempts))
	}

	// Check whether the next attempt is due
	if next := actionExec.Status.Delivery.NextRetryTime; next != nil {
		if delay := time.Until(next.Time); delay > 0 {
			return &ctrl.Result{RequeueAfter: delay}, nil
		}
	}

	// Run one delivery attempt
	attempt := r.sendWebhook(ctx, actionExec, action)

	// Update the status after the attempt
	return r.updateAfterAttempt(ctx, action, actionExec, attempt, maxAttempts)
}

// getMaxAttempts returns the attempt limit from the configuration
func (r *Reconciler) getMaxAttempts(action *actionv1.Action) int32 {
	if action.Spec.Params.Completion.Webhook.RetryPolicy != nil && action.Spec.Params.Completion.Webhook.RetryPolicy.MaxAttempts > 0 {
		return action.Spec.Params.Completion.Webhook.RetryPolicy.MaxAttempts
	}

	return 10
}

// markDeliveryFailed marks the delivery as failed
func (r *Reconciler) markDeliveryFailed(ctx context.Context, actionExec *actionv1.ActionExecution, reason string) (*ctrl.Result, error) {
	now := metav1.Now()
	becameFailed := false

	_, err := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
		Writer:  aestatus.WriterDeliveryFailed,
		HasBase: true,
		Mutate: func(exec *actionv1.ActionExecution) {
			becameFailed = false

			delivery := exec.Status.Delivery
			if delivery == nil {
				return
			}

			// A transition, not a field write: re-recording an already Failed delivery does not move the counter
			becameFailed = delivery.State != actionv1.DeliveryStateFailed

			delivery.State = actionv1.DeliveryStateFailed
			delivery.NextRetryTime = nil

			if len(delivery.Attempts) == 0 || delivery.Attempts[len(delivery.Attempts)-1].Error != reason {
				delivery.Attempts = append(delivery.Attempts, actionv1.DeliveryAttempt{
					AttemptNumber: int32(len(delivery.Attempts)) + 1,
					TimeStamp:     now,
					Error:         reason,
					Duration:      actionv1.Duration{Duration: 0},
				})
				delivery.LastAttemptAt = &now
			}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to mark delivery as failed: %w", err)
	}

	if becameFailed {
		r.observeDeliveryFailed(actionExec.Spec.ParentRef.Name)
	}

	return nil, nil
}

// sendWebhook performs the HTTP request of the webhook delivery
func (r *Reconciler) sendWebhook(ctx context.Context, actionExec *actionv1.ActionExecution, action *actionv1.Action) actionv1.DeliveryAttempt {
	attempt, result := r.performDelivery(ctx, actionExec, action)

	r.observeDeliveryAttempt(action.Name, attempt, result)

	return attempt
}

// performDelivery runs one delivery attempt and returns its machine-readable outcome
func (r *Reconciler) performDelivery(ctx context.Context, actionExec *actionv1.ActionExecution, action *actionv1.Action) (actionv1.DeliveryAttempt, contracts.WebhookDeliveryResult) {
	attemptNumber := int32(len(actionExec.Status.Delivery.Attempts)) + 1
	startTime := time.Now()

	attempt := actionv1.DeliveryAttempt{
		AttemptNumber: attemptNumber,
		TimeStamp:     metav1.Time{Time: startTime},
	}

	webhookConfig := action.Spec.Params.Completion.Webhook

	// Record the address and method actually used, as a delta: on the first attempt and on change
	attempt.URL = redactURLQuery(webhookConfig.URL)
	attempt.Method = webhookConfig.Method

	if lastURL, lastMethod := lastRecordedTarget(actionExec.Status.Delivery.Attempts); lastURL == attempt.URL && lastMethod == attempt.Method {
		attempt.URL = ""
		attempt.Method = ""
	}

	// Create the span for the webhook request
	ctx, span := r.Tracing.StartSpan(ctx, "webhook.send", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		semconv.URLFull(webhookConfig.URL),
		semconv.HTTPRequestMethodKey.String(webhookConfig.Method),
		attribute.String("action.name", action.Name),
		attribute.String("execution.name", actionExec.Name),
		attribute.Int("attempt.number", int(attemptNumber)),
	))
	defer r.Tracing.EndSpan(span)

	// 1. No outcome
	if actionExec.Status.Outcome == nil {
		attempt.Error = "delivery without outcome"
		attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

		return attempt, contracts.WebhookDeliveryOther
	}

	// 2. The payload could not be built
	payloadBytes, err := json.Marshal(contracts.NewExecutionPayload(actionExec))
	if err != nil {
		r.Tracing.RecordError(span, err, "failed to marshal webhook payload")
		attempt.Error = fmt.Sprintf("failed to marshal payload: %v", err)
		attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

		return attempt, contracts.WebhookDeliveryOther
	}

	// 3. The HTTP client could not be built (TLS bundle/proxy)
	timeout := r.getTimeout(action)
	httpClient, err := r.createHTTPClient(ctx, webhookConfig, timeout)
	if err != nil {
		r.Tracing.RecordError(span, err, "failed to create HTTP client")
		attempt.Error = fmt.Sprintf("failed to create HTTP client: %v", err)
		attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

		return attempt, contracts.WebhookDeliveryConfig
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// 4. The request could not be built
	req, err := http.NewRequestWithContext(reqCtx, webhookConfig.Method, webhookConfig.URL, bytes.NewBuffer(payloadBytes))
	if err != nil {
		r.Tracing.RecordError(span, err, "failed to create HTTP request")
		attempt.Error = fmt.Sprintf("failed to create request: %v", err)
		attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

		return attempt, contracts.WebhookDeliveryOther
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kretto.io")

	// Add the bearer token
	if webhookConfig.Auth != nil {
		// 5. Bearer token from a Secret
		if webhookConfig.Auth.BearerToken != nil {
			token, err := r.getBearerToken(ctx, webhookConfig.Auth.BearerToken)
			if err != nil {
				r.Tracing.RecordError(span, err, "failed to get bearer token from secret")
				attempt.Error = fmt.Sprintf("failed to get bearer token: %v", err)
				attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

				return attempt, contracts.WebhookDeliveryAuthSource
			}

			req.Header.Set("Authorization", "Bearer "+token)
			r.Tracing.SetSpanAttributes(span, attribute.Bool("webhook.bearer_token", true))
		} else if webhookConfig.Auth.BasicAuth != nil {
			// Add basic authentication
			username, password, err := r.getBasicAuth(ctx, webhookConfig.Auth.BasicAuth)
			// 6. Basic auth from a Secret
			if err != nil {
				r.Tracing.RecordError(span, err, "failed to get basic auth credentials from secret")
				attempt.Error = fmt.Sprintf("failed to get basic auth credentials: %v", err)
				attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

				return attempt, contracts.WebhookDeliveryAuthSource
			}

			req.SetBasicAuth(username, password)
			r.Tracing.SetSpanAttributes(span, attribute.Bool("webhook.basic_auth", true))
		}
	}

	// Add the custom headers from the configuration
	if webhookConfig.Headers != nil {
		for key, value := range webhookConfig.Headers {
			// Skip the standard headers that may conflict
			if isReservedWebhookHeader(key) {
				continue
			}

			req.Header.Set(key, value)
		}
	}

	// Headers whose values are read from a Secret
	if len(webhookConfig.HeadersFromSecrets) > 0 {
		for key, ref := range webhookConfig.HeadersFromSecrets {
			if isReservedWebhookHeader(key) {
				continue
			}

			// 7. Header from a Secret
			value, err := r.webhookSecretKey(ctx, &ref)
			if err != nil {
				r.Tracing.RecordError(span, err, "failed to get webhook header from secret")
				attempt.Error = fmt.Sprintf("failed to get header %s from secret: %v", key, err)
				attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

				return attempt, contracts.WebhookDeliveryAuthSource
			}

			req.Header.Set(key, string(value))
		}

		r.Tracing.SetSpanAttributes(span, attribute.Bool("webhook.headers_from_secrets", true))
	}

	propagator := otel.GetTextMapPropagator()
	propagator.Inject(ctx, propagation.HeaderCarrier(req.Header))

	r.Tracing.SetSpanAttributes(span, semconv.HTTPRequestBodySize(len(payloadBytes)))

	// 8. Transport
	resp, err := httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			r.Tracing.SetSpanAttributes(span,
				attribute.Bool("webhook.timeout", true),
				attribute.String("webhook.timeout_value", timeout.String()))
		}
		r.Tracing.RecordErrorWithContext(reqCtx, span, err, "HTTP request failed")
		attempt.Error = fmt.Sprintf("HTTP request failed: %v", err)
		attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

		return attempt, classifyDeliveryTransportError(err)
	}
	defer resp.Body.Close()

	r.Tracing.SetSpanAttributes(span, semconv.HTTPResponseStatusCode(resp.StatusCode))

	attempt.StatusCode = int32(resp.StatusCode)
	attempt.Duration = actionv1.Duration{Duration: time.Since(startTime)}

	// Check the response status against the configured success codes
	isSuccess := false
	for _, successCode := range webhookConfig.SuccessStatuses {
		if resp.StatusCode == int(successCode) {
			isSuccess = true
			break
		}
	}

	if !isSuccess {
		result := deliveryResultForStatus(resp.StatusCode)

		// Read the response body for the error log
		limitedReader := io.LimitReader(resp.Body, 10*1024) // 10 KiB at most
		bodyBytes, err := io.ReadAll(limitedReader)
		if err != nil {
			r.Tracing.RecordError(span, err, "failed to read response body")
			attempt.Error = fmt.Sprintf("failed to read response body: %v", err)
			r.Tracing.SetSpanErrorStatus(span, "failed to read response body")

			return attempt, result
		}

		// Cap the body size inside the error
		bodyStr := string(bodyBytes)
		if len(bodyStr) > maxRejectionBodyBytes {
			bodyStr = bodyStr[:maxRejectionBodyBytes] + "... (truncated)"
		}
		errMsg := fmt.Sprintf("unexpected status code %d: %s", resp.StatusCode, bodyStr)
		attempt.Error = errMsg

		r.Tracing.SetSpanErrorStatus(span, errMsg)

		return attempt, result
	}
	r.Tracing.SetSpanStatus(span, codes.Ok, "webhook delivery successfully")

	return attempt, contracts.WebhookDeliveryOK
}

// getTimeout returns the HTTP request timeout from the configuration
func (r *Reconciler) getTimeout(action *actionv1.Action) time.Duration {
	if action.Spec.Params != nil && action.Spec.Params.Completion.Webhook.TimeoutSeconds > 0 {
		return time.Duration(action.Spec.Params.Completion.Webhook.TimeoutSeconds) * time.Second
	}

	return 30 * time.Second
}

// getDialTimeout returns the TCP connection timeout
func (r *Reconciler) getDialTimeout(webhook *actionv1.WebhookConfig) time.Duration {
	if webhook.DialTimeoutSeconds > 0 {
		return time.Duration(webhook.DialTimeoutSeconds) * time.Second
	}

	return 5 * time.Second
}

// updateAfterAttempt updates the status after a delivery attempt
func (r *Reconciler) updateAfterAttempt(ctx context.Context, action *actionv1.Action, actionExec *actionv1.ActionExecution, attempt actionv1.DeliveryAttempt, maxAttempts int32) (*ctrl.Result, error) {
	isSuccess := attempt.Error == "" && attempt.StatusCode >= 200 && attempt.StatusCode < 300

	var nextRetry time.Time

	becameFailed := false

	_, err := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
		Writer:  aestatus.WriterDeliveryAttempt,
		HasBase: true,
		Mutate: func(exec *actionv1.ActionExecution) {
			becameFailed = false

			delivery := exec.Status.Delivery
			if delivery == nil {
				return
			}

			delivery.Attempts = append(delivery.Attempts, attempt)
			delivery.LastAttemptAt = &metav1.Time{Time: time.Now()}

			if isSuccess {
				delivery.State = actionv1.DeliveryStateDelivered
				delivery.NextRetryTime = nil

				return
			}

			if deliveryAttemptsInRound(delivery.Attempts) >= maxAttempts {
				becameFailed = delivery.State != actionv1.DeliveryStateFailed
				delivery.State = actionv1.DeliveryStateFailed
				delivery.NextRetryTime = nil

				return
			}

			// Schedule the next attempt with exponential backoff
			delivery.State = actionv1.DeliveryStateRetrying

			nextRetry := r.calculateNextRetry(len(delivery.Attempts), action.Spec.Params.Completion.Webhook.RetryPolicy)
			delivery.NextRetryTime = &metav1.Time{Time: nextRetry}
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to update delivery status: %w", err)
	}

	if becameFailed {
		r.observeDeliveryFailed(action.Name)
	}

	switch {
	case isSuccess:
		r.logger.InfowCtx(ctx, "", "Webhook delivered succesfully", "execution", actionExec.Name, "attempt", attempt.AttemptNumber, "url", attempt.URL, "method", attempt.Method, "statusCode", attempt.StatusCode, "duration", attempt.Duration.String())

	case actionExec.Status.Delivery.State == actionv1.DeliveryStateFailed:
		r.logger.ErrorwCtx(ctx, "", "webhook delivery failed after all attempts", "execution", actionExec.Name, "attempt", len(actionExec.Status.Delivery.Attempts), "url", attempt.URL, "method", attempt.Method, "lastError", attempt.Error)

	default:
		r.logger.WarnwCtx(ctx, "", "Webhook delivery failed, scheduling retry", "execution", actionExec.Name, "attempt", attempt.AttemptNumber, "url", attempt.URL, "method", attempt.Method, "nextRetry", nextRetry, "error", attempt.Error)
	}

	// Schedule the next check when another attempt is needed
	if actionExec.Status.Delivery.State == actionv1.DeliveryStateRetrying {
		return retryResult(actionExec.Status.Delivery.NextRetryTime), nil
	}

	return nil, nil
}

// retryResult builds the reconcile result for the Retrying state. It always returns a
// non-empty result with a positive RequeueAfter: nil would mean "no more events for the
// object", which loses the scheduled retry
func retryResult(next *metav1.Time) *ctrl.Result {
	if next == nil {
		return &ctrl.Result{RequeueAfter: immediateRetryDelay}
	}

	delay := time.Until(next.Time)
	if delay <= 0 {
		delay = immediateRetryDelay
	}

	return &ctrl.Result{RequeueAfter: delay}
}

// calculateNextRetry computes the next attempt time with exponential backoff
func (r *Reconciler) calculateNextRetry(attemptCount int, policy *actionv1.WebhookRetryPolicy) time.Time {
	initialBackoff := 1 * time.Second
	maxBackoff := 5 * time.Minute
	multiplier := 2.0

	if policy != nil {
		if policy.InitialBackoff.Duration > 0 {
			initialBackoff = policy.InitialBackoff.Duration
		}

		if policy.MaxBackoff.Duration > 0 {
			maxBackoff = policy.MaxBackoff.Duration
		}

		if policy.BackoffMultiplier != "" {
			if parsed, err := strconv.ParseFloat(policy.BackoffMultiplier, 64); err == nil && parsed >= 1 {
				multiplier = parsed
			}
		}
	}

	// Delay: initialBackoff * (multiplier ^ (attemptCount-1)), in nanoseconds and without
	// rounding to whole seconds
	backoffDuration := time.Duration(float64(initialBackoff) * math.Pow(multiplier, float64(attemptCount-1)))
	if backoffDuration <= 0 {
		backoffDuration = initialBackoff
	}

	if backoffDuration > maxBackoff {
		backoffDuration = maxBackoff
	}

	return time.Now().Add(backoffDuration)
}

// createHTTPClient builds an HTTP client honoring the TLS configuration
func (r *Reconciler) createHTTPClient(ctx context.Context, webhook *actionv1.WebhookConfig, timeout time.Duration) (*http.Client, error) {
	dialer := &net.Dialer{
		Timeout: r.getDialTimeout(webhook),
	}

	transport := &http.Transport{
		DialContext:       dialer.DialContext,
		DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}

	// Configure the proxy
	if err := r.configureProxy(ctx, transport, webhook); err != nil {
		return nil, fmt.Errorf("failed to configure proxy: %w", err)
	}

	// TLS is configured for https only
	if strings.HasPrefix(webhook.URL, "https://") {
		tlsConfig, err := r.buildTLSConfig(webhook)
		if err != nil {
			return nil, fmt.Errorf("failed to build TLS config: %w", err)
		}
		transport.TLSClientConfig = tlsConfig
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// buildTLSConfig builds the TLS configuration for the HTTPS webhook
func (r *Reconciler) buildTLSConfig(webhook *actionv1.WebhookConfig) (*tls.Config, error) {
	opts := tlsconfig.Options{
		InsecureSkipVerify: webhook.TLS != nil && webhook.TLS.InsecureSkipVerify,
	}

	// TLS is off or no client pair is configured
	if webhook.TLS == nil || webhook.TLS.SecretName == "" {
		return tlsconfig.New(opts, tlsconfig.Material{}), nil
	}

	bundle, err := r.CertificateManager.GetTLSBundle(webhook.TLS.SecretName)
	if err != nil {
		return nil, fmt.Errorf("failed to get TLS bundle for secret %s: %w", webhook.TLS.SecretName, err)
	}

	return tlsconfig.New(opts, tlsconfig.Material{
		RootCAs:     bundle.RootCAs,
		Certificate: bundle.Certificate,
	}), nil
}

// getBasicAuth returns the basic authentication username and password from a Secret
func (r *Reconciler) getBasicAuth(ctx context.Context, basicAuth *actionv1.BasicAuthConfig) (username, password string, err error) {
	if basicAuth == nil {
		return "", "", nil
	}

	if basicAuth.Username == "" {
		return "", "", fmt.Errorf("username is required for basic auth")
	}

	if basicAuth.Password == nil {
		return "", "", fmt.Errorf("password secret reference is required for basic auth")
	}

	if basicAuth.Password.Name == "" {
		return "", "", fmt.Errorf("secret name is required for basic auth")
	}

	if basicAuth.Password.Key == "" {
		return "", "", fmt.Errorf("secret key is required for basic auth")
	}

	// Read the Secret holding the password
	passwordBytes, err := r.webhookSecretKey(ctx, basicAuth.Password)
	if err != nil {
		return "", "", err
	}

	if len(passwordBytes) == 0 {
		return "", "", fmt.Errorf("password in secret %s key %s is empty", basicAuth.Password.Name, basicAuth.Password.Key)
	}

	return basicAuth.Username, string(passwordBytes), nil
}

// webhookSecretKey reads the value of a Secret key
func (r *Reconciler) webhookSecretKey(ctx context.Context, ref *actionv1.SecretKeySelector) ([]byte, error) {
	if ref == nil {
		return nil, fmt.Errorf("secret reference is required")
	}

	if ref.Name == "" {
		return nil, fmt.Errorf("secret name is required")
	}

	if ref.Key == "" {
		return nil, fmt.Errorf("secret key is required")
	}

	if r.SecretRegistry == nil {
		return nil, fmt.Errorf("secret registry is not configured")
	}

	// The value comes from the registry snapshot only
	data, err := r.SecretRegistry.Get(ctx, ref.Name)
	if err != nil {
		return nil, fmt.Errorf("failed to get secret %s: %w", ref.Name, err)
	}

	value, ok := data.Key(ref.Key)
	if !ok {
		return nil, fmt.Errorf("secret %s does not contain key %s", ref.Name, ref.Key)
	}

	return value, nil
}

// getBearerToken returns the bearer token from a Secret
func (r *Reconciler) getBearerToken(ctx context.Context, bearerToken *actionv1.BearerTokenConfig) (string, error) {
	if bearerToken == nil {
		return "", nil
	}

	if bearerToken.TokenSecretRef == nil {
		return "", fmt.Errorf("token secret reference is required for bearer auth")
	}

	tokenBytes, err := r.webhookSecretKey(ctx, bearerToken.TokenSecretRef)
	if err != nil {
		return "", err
	}

	if len(tokenBytes) == 0 {
		return "", fmt.Errorf("token in secret %s key %s is empty", bearerToken.TokenSecretRef.Name, bearerToken.TokenSecretRef.Key)
	}

	return string(tokenBytes), nil
}

// configureProxy sets the proxy on the transport
func (r *Reconciler) configureProxy(ctx context.Context, transport *http.Transport, webhook *actionv1.WebhookConfig) error {
	if webhook.Proxy != nil && webhook.Proxy.URL != "" {
		proxyURL, err := url.Parse(webhook.Proxy.URL)
		if err != nil {
			return fmt.Errorf("failed to parse proxy URL: %w", err)
		}

		if webhook.Proxy.Auth != nil && webhook.Proxy.Auth.Username != "" {
			password := ""

			if webhook.Proxy.Auth.Password != nil {
				passwordBytes, err := r.webhookSecretKey(ctx, webhook.Proxy.Auth.Password)
				if err != nil {
					return fmt.Errorf("failed to get proxy auth secret: %w", err)
				}

				password = string(passwordBytes)
			}

			proxyURL.User = url.UserPassword(webhook.Proxy.Auth.Username, password)
		}

		transport.Proxy = http.ProxyURL(proxyURL)

		return nil
	}

	transport.Proxy = http.ProxyFromEnvironment

	return nil
}

// finalizeDeliveryWithoutOutcome closes a delivery initialized before the result appeared
func (r *Reconciler) finalizeDeliveryWithoutOutcome(ctx context.Context, actionExec *actionv1.ActionExecution) (*ctrl.Result, error) {
	delivery := actionExec.Status.Delivery
	if delivery == nil || delivery.State == actionv1.DeliveryStateDelivered || delivery.State == actionv1.DeliveryStateFailed {
		return nil, nil
	}

	becameFailed := false

	changed, err := aestatus.Apply(ctx, r.APIClient, r.Client, actionExec, aestatus.Intent{
		Writer:  aestatus.WriterDeliveryFinalize,
		HasBase: true,
		Mutate: func(exec *actionv1.ActionExecution) {
			becameFailed = false

			// The result appeared, or a concurrent pass already closed the delivery
			if exec.Status.Outcome != nil {
				return
			}

			current := exec.Status.Delivery
			if current == nil || current.State == actionv1.DeliveryStateDelivered || current.State == actionv1.DeliveryStateFailed {
				return
			}

			becameFailed = true

			current.State = actionv1.DeliveryStateFailed
			current.NextRetryTime = nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to finalize delivery without outcome: %w", err)
	}

	if becameFailed {
		r.observeDeliveryFailed(actionExec.Spec.ParentRef.Name)
	}

	if changed {
		r.logger.WarnwCtx(ctx, "", "Delivery finalized without outcome", "execution", actionExec.Name)
	}

	return nil, nil
}

// retryOrFinalizeStuckDelivery handles a delivery reconcile error: instead of dropping it, it
// schedules a retry and, once the wait window is exhausted, closes the delivery with a reason;
// otherwise the record stays in Pending/Retrying forever and blocks the TTL
func (r *Reconciler) retryOrFinalizeStuckDelivery(ctx context.Context, actionExec *actionv1.ActionExecution, handleErr error) (ctrl.Result, error) {
	persisted := &actionv1.ActionExecution{}
	if err := r.APIClient.Get(ctx, client.ObjectKeyFromObject(actionExec), persisted); err != nil {
		return ctrl.Result{RequeueAfter: deliveryRequeueInterval}, nil
	}

	delivery := persisted.Status.Delivery

	// Nothing to finalize: the delivery is not initialized or already finished
	if delivery == nil || delivery.State == actionv1.DeliveryStateDelivered || delivery.State == actionv1.DeliveryStateFailed {
		return ctrl.Result{RequeueAfter: deliveryRequeueInterval}, nil
	}

	// The next attempt is already scheduled: wait for it, this is not a stall
	if next := delivery.NextRetryTime; next != nil {
		if delay := time.Until(next.Time); delay > 0 {
			return ctrl.Result{RequeueAfter: delay}, nil
		}
	}

	// No progress for longer than the window: close the delivery with a reason
	if lastProgress, ok := deliveryLastProgress(delivery); ok && time.Since(lastProgress) > deliveryStuckWindow {
		r.logger.ErrorwCtx(ctx, "", "Delivery did not progress within the wait window, finalizing as failed", "execution", persisted.Name, "deliveryState", delivery.State, "lastProgressAt", lastProgress, "reconcileError", handleErr.Error())

		if _, err := r.markDeliveryFailed(ctx, persisted, fmt.Sprintf("delivery did not progress within the wait window: %v", handleErr)); err != nil {
			return ctrl.Result{}, err
		}

		return ctrl.Result{}, nil
	}

	return ctrl.Result{RequeueAfter: deliveryRequeueInterval}, nil
}

// finalizeDeliveryWithoutWebhook handles a webhook removed from the Action after delivery started
func (r *Reconciler) finalizeDeliveryWithoutWebhook(ctx context.Context, actionExec *actionv1.ActionExecution) (*ctrl.Result, error) {
	delivery := actionExec.Status.Delivery

	// The delivery never started (no webhook) or is finished: nothing to do
	if delivery == nil || delivery.State == actionv1.DeliveryStateDelivered || delivery.State == actionv1.DeliveryStateFailed {
		return nil, nil
	}

	if lastProgress, ok := deliveryLastProgress(delivery); ok && time.Since(lastProgress) > deliveryStuckWindow {
		r.logger.ErrorwCtx(ctx, "", "Webhook is not configured in Action, finalizing delivery as failed", "execution", actionExec.Name, "deliveryState", delivery.State, "lastProgressAt", lastProgress)

		return r.markDeliveryFailed(ctx, actionExec, "Webhook is not configured in parent Action")
	}

	if next := delivery.NextRetryTime; next != nil {
		if delay := time.Until(next.Time); delay > 0 {
			return &ctrl.Result{RequeueAfter: delay}, nil
		}
	}

	return &ctrl.Result{RequeueAfter: deliveryRequeueInterval}, nil
}

// finalizeDeliveryAfterParentDeleted closes a started delivery when the parent Action is gone
func (r *Reconciler) finalizeDeliveryAfterParentDeleted(ctx context.Context, actionExec *actionv1.ActionExecution) (*ctrl.Result, error) {
	delivery := actionExec.Status.Delivery

	if delivery == nil || delivery.State == actionv1.DeliveryStateDelivered || delivery.State == actionv1.DeliveryStateFailed {
		return nil, nil
	}

	r.logger.InfowCtx(ctx, "", "Parent Action not found; finalizing webhook delivery as failed", "execution", actionExec.Name, "deliveryState", delivery.State)

	return r.markDeliveryFailed(ctx, actionExec, "Parent Action not found")
}

// observeDeliveryAttempt records the attempt in the metrics
func (r *Reconciler) observeDeliveryAttempt(action string, attempt actionv1.DeliveryAttempt, result contracts.WebhookDeliveryResult) {
	if r.Metrics == nil {
		return
	}

	r.Metrics.ObserveWebhookDeliveryAttempt(action, string(result), attempt.Duration.Duration.Seconds())
}

// observeDeliveryFailed records the transition of a record's delivery to terminal Failed
func (r *Reconciler) observeDeliveryFailed(action string) {
	if r.Metrics == nil {
		return
	}

	r.Metrics.ObserveWebhookDeliveryFailed(action)
}

// deliveryLastProgress returns the time of the last recorded delivery activity
func deliveryLastProgress(delivery *actionv1.DeliveryStatus) (time.Time, bool) {
	progress := time.Time{}
	found := false

	consider := func(t time.Time) {
		if !found || t.After(progress) {
			progress, found = t, true
		}
	}

	if delivery.LastAttemptAt != nil {
		consider(delivery.LastAttemptAt.Time)
	}

	if len(delivery.Attempts) > 0 {
		consider(delivery.Attempts[len(delivery.Attempts)-1].TimeStamp.Time)
	}

	return progress, found
}

// redactURLQuery returns the URL without query and fragment
func redactURLQuery(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}

	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""

	return parsed.String()
}

// lastRecordedTarget returns the last non-empty address/method from the attempt history: the
// address is recorded as a delta, so an empty value means "same as the previous attempt"
func lastRecordedTarget(attempts []actionv1.DeliveryAttempt) (string, string) {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].URL != "" || attempts[i].Method != "" {
			return attempts[i].URL, attempts[i].Method
		}
	}

	return "", ""
}

// deliveryAttemptsInRound returns the attempt count in the current delivery round
func deliveryAttemptsInRound(attempts []actionv1.DeliveryAttempt) int32 {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempts[i].Replay {
			return int32(len(attempts) - i - 1)
		}
	}

	return int32(len(attempts))
}

// isReservedWebhookHeader reports a header owned by the delivery that the Action cannot override
func isReservedWebhookHeader(key string) bool {
	switch key {
	case "Content-Type", "User-Agent", "Authorization":
		return true
	}

	return false
}
