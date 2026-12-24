package actionexecution

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// isFinalFailedJob reports that the Job failed for good (k8s retries no more)
func isFinalFailedJob(backoffLimit, failedCount int32) bool {
	return contracts.IsFinalJobResult(contracts.JobFailed, failedCount, backoffLimit)
}

// isResultState reports an outcome that fixes the execution result
func isResultState(state actionv1.ExecutionState) bool {
	switch state {
	case actionv1.ExecutionSucceeded, actionv1.ExecutionFailed, actionv1.ExecutionFailedDeadline, actionv1.ExecutionFailedInfra:
		return true
	}

	return false
}

// deliveryResultForStatus maps a non-success HTTP code to a machine-readable outcome
func deliveryResultForStatus(status int) contracts.WebhookDeliveryResult {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return contracts.WebhookDeliveryAuth

	case status >= 400 && status < 500:
		return contracts.WebhookDeliveryHTTP4xx

	case status >= 500 && status < 600:
		return contracts.WebhookDeliveryHTTP5xx

	case status >= 200 && status < 300:
		return contracts.WebhookDeliveryOK

	default:
		return contracts.WebhookDeliveryHTTPOther
	}
}

// classifyDeliveryTransportError maps a transport error to outcomes
func classifyDeliveryTransportError(err error) contracts.WebhookDeliveryResult {
	var certVerification *tls.CertificateVerificationError
	if errors.As(err, &certVerification) {
		return contracts.WebhookDeliveryTLS
	}

	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return contracts.WebhookDeliveryTLS
	}

	var hostnameError x509.HostnameError
	if errors.As(err, &hostnameError) {
		return contracts.WebhookDeliveryTLS
	}

	var certificateInvalid x509.CertificateInvalidError
	if errors.As(err, &certificateInvalid) {
		return contracts.WebhookDeliveryTLS
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return contracts.WebhookDeliveryTimeout
	}

	return contracts.WebhookDeliveryNetwork
}
