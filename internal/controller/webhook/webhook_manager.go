package webhookcontroller

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"

	conf "github.com/kretto-io/kretto/config"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/lifecycle"
)

const webhookComponentName = "k8s_controller_webhook"

// ConfigManager manages the WebhookConfiguration of every webhook
type ConfigManager struct {
	clientset kubernetes.Interface

	mutatingInformer cache.SharedIndexInformer
	mutatingQueue    workqueue.TypedRateLimitingInterface[string]

	validatingInformer cache.SharedIndexInformer
	validatingQueue    workqueue.TypedRateLimitingInterface[string]

	certificateManager *certificates.Manager

	WebhookRegistry *WebhookRegistry

	logger log.Logger
	ready  bool
}

// NewWebhookConfigManager creates a new webhook manager
func NewWebhookConfigManager(clientset kubernetes.Interface, certificateManager *certificates.Manager, logger log.Logger) *ConfigManager {
	mutatingQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	validatingQueue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	mutatingListWatcher := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			options.LabelSelector = kube.OwnerLabelSelector

			return clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, options)
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			options.LabelSelector = kube.OwnerLabelSelector

			return clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Watch(ctx, options)
		},
	}

	validatingListWatcher := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			options.LabelSelector = kube.OwnerLabelSelector

			return clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().List(ctx, options)
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			options.LabelSelector = kube.OwnerLabelSelector

			return clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Watch(ctx, options)
		},
	}

	mutatingInformer := cache.NewSharedIndexInformer(mutatingListWatcher, &admissionregistrationv1.MutatingWebhookConfiguration{}, 0, cache.Indexers{})
	if err := mutatingInformer.SetWatchErrorHandlerWithContext(webhookWatchErrorHandler(logger)); err != nil {
		logger.WarnwCtx(context.Background(), webhookComponentName, "Failed to set watch error handler for mutating informer", "error", err)
	}

	mutatingInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldWebhook := oldObj.(*admissionregistrationv1.MutatingWebhookConfiguration)
			newWebhook := newObj.(*admissionregistrationv1.MutatingWebhookConfiguration)

			if oldWebhook.ResourceVersion == newWebhook.ResourceVersion {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				mutatingQueue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				mutatingQueue.Add(key)
			}
		},
	})

	validatingInformer := cache.NewSharedIndexInformer(validatingListWatcher, &admissionregistrationv1.ValidatingWebhookConfiguration{}, 0, cache.Indexers{})
	if err := validatingInformer.SetWatchErrorHandlerWithContext(webhookWatchErrorHandler(logger)); err != nil {
		logger.WarnwCtx(context.Background(), webhookComponentName, "Failed to set watch error handler for validating informer", "error", err)
	}

	validatingInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldWebhook := oldObj.(*admissionregistrationv1.ValidatingWebhookConfiguration)
			newWebhook := newObj.(*admissionregistrationv1.ValidatingWebhookConfiguration)

			if oldWebhook.ResourceVersion == newWebhook.ResourceVersion {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				validatingQueue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				validatingQueue.Add(key)
			}
		},
	})

	return &ConfigManager{
		clientset:          clientset,
		certificateManager: certificateManager,
		mutatingInformer:   mutatingInformer,
		mutatingQueue:      mutatingQueue,
		validatingInformer: validatingInformer,
		validatingQueue:    validatingQueue,
		WebhookRegistry:    NewWebhookRegistry(),
		logger:             logger.WithComponent(webhookComponentName),
	}
}

// Run starts the WebhookConfiguration controller
func (wcm *ConfigManager) Run(ctx context.Context, readyCh chan<- error) {
	system.GetWaitGroup().Add(1)
	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(wcm)

	defer func() {
		system.GetWaitGroup().Done()
		wcm.mutatingQueue.ShutDown()
		wcm.validatingQueue.ShutDown()
		wcm.ready = false
		healthManager.SetUnhealthy(wcm.Name())
	}()

	// Initial creation or update of every webhook
	if err := wcm.ensureAllWebhookConfigurations(ctx); err != nil {
		lifecycle.Notify(readyCh, fmt.Errorf("failed to ensure webhook configurations: %w", err))

		return
	}

	// Start the informers
	go wcm.mutatingInformer.RunWithContext(ctx)
	go wcm.validatingInformer.RunWithContext(ctx)

	// Wait for the cache sync so the controller works with up-to-date data
	if !cache.WaitForCacheSync(ctx.Done(), wcm.mutatingInformer.HasSynced, wcm.validatingInformer.HasSynced) {
		lifecycle.Notify(readyCh, fmt.Errorf("timed out waiting for webhooks cache sync"))
		return
	}

	// Start the queue workers that drain once per second
	go wait.UntilWithContext(ctx, wcm.runMutatingWorker, time.Second)
	go wait.UntilWithContext(ctx, wcm.runValidatingWorker, time.Second)

	// Mark the component ready
	wcm.ready = true
	healthManager.SetReady(wcm.Name())
	lifecycle.Notify(readyCh, nil)

	wcm.logger.InfowCtx(ctx, "", "WebhookConfigManager initialized and ready")

	<-ctx.Done()
	wcm.logger.DebugwCtx(ctx, "", "Shutting down WebhookConfigManager")
}

// runMutatingWorker processes the queue events
func (wcm *ConfigManager) runMutatingWorker(ctx context.Context) {
	for wcm.processMutatingItem(ctx) {

	}
}

// processMutatingItem handles the next queue item
func (wcm *ConfigManager) processMutatingItem(ctx context.Context) bool {
	key, quit := wcm.mutatingQueue.Get()
	if quit {
		return false
	}
	defer wcm.mutatingQueue.Done(key)

	err := wcm.ensureMutatingWebhookConfigurations(ctx)
	if err != nil {
		wcm.logger.ErrorwCtx(ctx, "", "Failed to reconcile mutating webhook configuration", "error", err)
		wcm.mutatingQueue.AddRateLimited(key)
	} else {
		wcm.mutatingQueue.Forget(key)
	}

	return true
}

// runValidatingWorker processes the queue events
func (wcm *ConfigManager) runValidatingWorker(ctx context.Context) {
	for wcm.processValidatingItem(ctx) {

	}
}

// processValidatingItem handles the next queue item
func (wcm *ConfigManager) processValidatingItem(ctx context.Context) bool {
	key, quit := wcm.validatingQueue.Get()
	if quit {
		return false
	}
	defer wcm.validatingQueue.Done(key)

	err := wcm.ensureValidatingWebhookConfigurations(ctx)
	if err != nil {
		wcm.logger.ErrorwCtx(ctx, "", "Failed to reconcile validating webhook configuration", "error", err)
		wcm.validatingQueue.AddRateLimited(key)
	} else {
		wcm.validatingQueue.Forget(key)
	}

	return true
}

// ensureAllWebhookConfigurations creates or updates every configuration
func (wcm *ConfigManager) ensureAllWebhookConfigurations(ctx context.Context) error {
	if err := wcm.ensureMutatingWebhookConfigurations(ctx); err != nil {
		return err
	}

	return wcm.ensureValidatingWebhookConfigurations(ctx)
}

// ensureMutatingWebhookConfigurations manages every MutatingWebhookConfiguration
func (wcm *ConfigManager) ensureMutatingWebhookConfigurations(ctx context.Context) error {
	configsByName := wcm.WebhookRegistry.GetWebhooksByConfigName(MutatingWebhookType)

	for configName, webhooks := range configsByName {
		// Keep the mutating ones only
		var mutatingWebhooks []*WebhookConfig
		for _, wh := range webhooks {
			mutatingWebhooks = append(mutatingWebhooks, wh)
		}

		if len(mutatingWebhooks) == 0 {
			continue
		}

		if err := wcm.ensureSingleMutatingWebhookConfig(ctx, configName, mutatingWebhooks); err != nil {
			return err
		}
	}

	return nil
}

// ensureValidatingWebhookConfigurations manages every ValidatingWebhookConfiguration
func (wcm *ConfigManager) ensureValidatingWebhookConfigurations(ctx context.Context) error {
	configsByName := wcm.WebhookRegistry.GetWebhooksByConfigName(ValidatingWebhookType)

	for configName, webhooks := range configsByName {
		// Keep the validating ones only
		var validatingWebhooks []*WebhookConfig
		for _, wh := range webhooks {
			validatingWebhooks = append(validatingWebhooks, wh)
		}

		if len(validatingWebhooks) == 0 {
			continue
		}

		if err := wcm.ensureSingleValidatingWebhookConfig(ctx, configName, validatingWebhooks); err != nil {
			return err
		}
	}

	return nil
}

// ensureSingleMutatingWebhookConfig creates or updates one MutatingWebhookConfiguration
func (wcm *ConfigManager) ensureSingleMutatingWebhookConfig(ctx context.Context, configName string, webhooks []*WebhookConfig) error {
	var caBundle []byte

	// With cert-manager the CA bundle is left empty: its CA Injector fills it in
	if !conf.Config.Kubernetes.WebhookUseCertManager {
		caBundle = wcm.certificateManager.GetCABundle()
	}

	webhookPort, err := strconv.Atoi(conf.Config.Kubernetes.WebhookPort)
	if err != nil {
		return fmt.Errorf("invalid webhook port: %w", err)
	}

	// Build the mutating webhooks from the configuration
	var desiredWebhooks []admissionregistrationv1.MutatingWebhook
	for _, wh := range webhooks {
		failurePolicy := admissionregistrationv1.Fail
		if wh.FailurePolicy != nil {
			failurePolicy = *wh.FailurePolicy
		}

		sideEffects := admissionregistrationv1.SideEffectClassNone
		matchPolicy := admissionregistrationv1.Equivalent
		reinvocationPolicy := admissionregistrationv1.NeverReinvocationPolicy

		webhook := admissionregistrationv1.MutatingWebhook{
			Name: wh.Name,
			ClientConfig: admissionregistrationv1.WebhookClientConfig{
				Service:  webhookServiceReference(wh.Path, int32(webhookPort)),
				CABundle: caBundle,
			},
			Rules:                   wh.Rules,
			FailurePolicy:           &failurePolicy,
			SideEffects:             &sideEffects,
			MatchPolicy:             &matchPolicy,
			ReinvocationPolicy:      &reinvocationPolicy,
			ObjectSelector:          wh.ObjectSelector,
			NamespaceSelector:       wh.NamespaceSelector,
			AdmissionReviewVersions: []string{"v1"},
			TimeoutSeconds:          wh.TimeoutSeconds,
		}

		desiredWebhooks = append(desiredWebhooks, webhook)
	}

	// Read the current configuration
	existing, err := wcm.clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, configName, metav1.GetOptions{})

	// Create a new configuration when none exists
	if err != nil {
		if !k8s_errors.IsNotFound(err) {
			return fmt.Errorf("failed to get mutating webhook configuration %s: %w", configName, err)
		}

		webhookConfig := &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: configName,
				Labels: map[string]string{
					kube.OwnerLabelKey: kube.OwnerLabelValue,
				},
				Annotations: map[string]string{},
			},
			Webhooks: desiredWebhooks,
		}

		if conf.Config.Kubernetes.WebhookUseCertManager {
			webhookConfig.Annotations["cert-manager.io/inject-ca-from"] = certManagerCAInjectionTarget(conf.Config.Kubernetes.Namespace, conf.Config.Kubernetes.WebhookCertManagerCertName)
		}

		// Create the new configuration
		_, err := wcm.clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Create(ctx, webhookConfig, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("failed to create mutating webhook configuration %s: %w", configName, err)
		}

		wcm.logger.InfowCtx(ctx, "", "Created MutatingWebhookConfiguration", "name", configName)
		return nil
	}

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err = wcm.clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, configName, metav1.GetOptions{})
		if err != nil {
			return err
		}

		needsUpdate, updatedWebhooks := wcm.mergeMutatingWebhooks(existing.Webhooks, desiredWebhooks)

		if ensureOwnerLabel(&existing.ObjectMeta) {
			needsUpdate = true
		}

		if wcm.ensureCertManagerAnnotation(&existing.ObjectMeta) {
			needsUpdate = true
		}

		// The configuration exists: update the webhook of our namespace
		if needsUpdate {
			existing.Webhooks = updatedWebhooks

			_, err = wcm.clientset.AdmissionregistrationV1().MutatingWebhookConfigurations().Update(ctx, existing, metav1.UpdateOptions{})
			if err != nil {
				return fmt.Errorf("failed to update mutating webhook configuration %s: %w", configName, err)
			}

			wcm.logger.InfowCtx(ctx, "", "Updated MutatingWebhookConfiguration", "name", configName)
		}

		return nil
	})
}

// mergeMutatingWebhooks adds or updates a webhook in the list, keeping other namespaces
func (wcm *ConfigManager) mergeMutatingWebhooks(existing, desired []admissionregistrationv1.MutatingWebhook) (bool, []admissionregistrationv1.MutatingWebhook) {
	needsUpdate := false
	webhookMap := make(map[string]admissionregistrationv1.MutatingWebhook)

	// Keep the existing webhooks
	for _, wh := range existing {
		webhookMap[wh.Name] = wh
	}

	// Add or update our webhooks
	for _, desiredWh := range desired {
		if existingWh, found := webhookMap[desiredWh.Name]; found {
			if mutatingWebhookNeedsUpdate(&existingWh, &desiredWh) {
				needsUpdate = true
			}
		} else {
			needsUpdate = true
		}
		webhookMap[desiredWh.Name] = desiredWh
	}

	// Turn the map back into a slice
	result := make([]admissionregistrationv1.MutatingWebhook, 0, len(webhookMap))
	for _, wh := range webhookMap {
		result = append(result, wh)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })

	return needsUpdate, result
}

// mutatingWebhookNeedsUpdate reports whether the existing mutating webhook needs an update
func mutatingWebhookNeedsUpdate(existing, desired *admissionregistrationv1.MutatingWebhook) bool {
	if existing == nil || desired == nil {
		return existing == nil || desired == nil
	}

	caChanged := false
	if !conf.Config.Kubernetes.WebhookUseCertManager {
		caChanged = !bytes.Equal(existing.ClientConfig.CABundle, desired.ClientConfig.CABundle)
	}

	existingCopy := existing.DeepCopy()
	desiredCopy := desired.DeepCopy()

	existingCopy.ClientConfig.CABundle = nil
	desiredCopy.ClientConfig.CABundle = nil

	existingCopy.ObjectSelector = normalizeLabelSelector(existing.ObjectSelector)
	desiredCopy.ObjectSelector = normalizeLabelSelector(desired.ObjectSelector)
	existingCopy.NamespaceSelector = normalizeLabelSelector(existing.NamespaceSelector)
	desiredCopy.NamespaceSelector = normalizeLabelSelector(desired.NamespaceSelector)

	return caChanged || !equality.Semantic.DeepEqual(existingCopy, desiredCopy)
}

// ensureSingleValidatingWebhookConfig creates or updates a ValidatingWebhookConfiguration
func (wcm *ConfigManager) ensureSingleValidatingWebhookConfig(ctx context.Context, configName string, webhooks []*WebhookConfig) error {
	var caBundle []byte

	if !conf.Config.Kubernetes.WebhookUseCertManager {
		caBundle = wcm.certificateManager.GetCABundle()
	}

	webhookPort, err := strconv.Atoi(conf.Config.Kubernetes.WebhookPort)
	if err != nil {
		return fmt.Errorf("invalid webhook port: %w", err)
	}

	var desiredWebhooks []admissionregistrationv1.ValidatingWebhook
	for _, wh := range webhooks {
		failurePolicy := admissionregistrationv1.Fail
		if wh.FailurePolicy != nil {
			failurePolicy = *wh.FailurePolicy
		}

		sideEffects := admissionregistrationv1.SideEffectClassNone
		matchPolicy := admissionregistrationv1.Equivalent

		// Build the webhook of this instance
		webhook := admissionregistrationv1.ValidatingWebhook{
			Name: wh.Name,
			ClientConfig: admissionregistrationv1.WebhookClientConfig{
				Service:  webhookServiceReference(wh.Path, int32(webhookPort)),
				CABundle: caBundle,
			},
			Rules:                   wh.Rules,
			FailurePolicy:           &failurePolicy,
			SideEffects:             &sideEffects,
			MatchPolicy:             &matchPolicy,
			ObjectSelector:          wh.ObjectSelector,
			NamespaceSelector:       wh.NamespaceSelector,
			AdmissionReviewVersions: []string{"v1"},
			TimeoutSeconds:          wh.TimeoutSeconds,
		}

		desiredWebhooks = append(desiredWebhooks, webhook)
	}

	// Read the current validatingwebhook configuration when it exists
	existing, err := wcm.clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, configName, metav1.GetOptions{})

	// When none exists, create one holding a single webhook
	if err != nil {
		if !k8s_errors.IsNotFound(err) {
			return fmt.Errorf("failed to get validating webhook configuration %s: %w", configName, err)
		}

		webhookConfig := &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: configName,
				Labels: map[string]string{
					kube.OwnerLabelKey: kube.OwnerLabelValue,
				},
				Annotations: map[string]string{},
			},
			Webhooks: desiredWebhooks,
		}

		if conf.Config.Kubernetes.WebhookUseCertManager {
			webhookConfig.Annotations["cert-manager.io/inject-ca-from"] = certManagerCAInjectionTarget(conf.Config.Kubernetes.Namespace, conf.Config.Kubernetes.WebhookCertManagerCertName)
		}

		// Create the new configuration
		_, err := wcm.clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(ctx, webhookConfig, metav1.CreateOptions{})
		if err != nil {
			return fmt.Errorf("failed to create validating webhook configuration %s: %w", configName, err)
		}

		wcm.logger.InfowCtx(ctx, "", "Created ValidatingWebhookConfiguration", "name", configName)
		return nil
	}

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err = wcm.clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Get(ctx, configName, metav1.GetOptions{})
		if err != nil {
			return err
		}

		needsUpdate, updatedWebhooks := wcm.mergeValidatingWebhooks(existing.Webhooks, desiredWebhooks)

		if ensureOwnerLabel(&existing.ObjectMeta) {
			needsUpdate = true
		}

		if wcm.ensureCertManagerAnnotation(&existing.ObjectMeta) {
			needsUpdate = true
		}

		// The configuration exists: update the webhook of our namespace
		if needsUpdate {
			existing.Webhooks = updatedWebhooks

			_, err = wcm.clientset.AdmissionregistrationV1().ValidatingWebhookConfigurations().Update(ctx, existing, metav1.UpdateOptions{})
			if err != nil {
				return fmt.Errorf("failed to update validating webhook configuration %s: %w", configName, err)
			}

			wcm.logger.InfowCtx(ctx, "", "Updated ValidatingWebhookConfiguration", "name", configName)
		}

		return nil
	})
}

// mergeValidatingWebhooks adds or updates a webhook in the list, keeping other namespaces
func (wcm *ConfigManager) mergeValidatingWebhooks(existing, desired []admissionregistrationv1.ValidatingWebhook) (bool, []admissionregistrationv1.ValidatingWebhook) {
	needsUpdate := false
	webhookMap := make(map[string]admissionregistrationv1.ValidatingWebhook)

	// Keep the existing webhooks
	for _, wh := range existing {
		webhookMap[wh.Name] = wh
	}

	// Add or update our webhooks
	for _, desiredWh := range desired {
		if existingWh, found := webhookMap[desiredWh.Name]; found {
			if validatingWebhookNeedsUpdate(&existingWh, &desiredWh) {
				needsUpdate = true
			}
		} else {
			needsUpdate = true
		}
		webhookMap[desiredWh.Name] = desiredWh
	}

	// Turn the map back into a slice
	result := make([]admissionregistrationv1.ValidatingWebhook, 0, len(webhookMap))
	for _, wh := range webhookMap {
		result = append(result, wh)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })

	return needsUpdate, result
}

// validatingWebhookNeedsUpdate reports whether the existing validating webhook needs an update
func validatingWebhookNeedsUpdate(existing, desired *admissionregistrationv1.ValidatingWebhook) bool {
	if existing == nil || desired == nil {
		return existing == nil || desired == nil
	}

	caChanged := false
	if !conf.Config.Kubernetes.WebhookUseCertManager {
		caChanged = !bytes.Equal(existing.ClientConfig.CABundle, desired.ClientConfig.CABundle)
	}

	existingCopy := existing.DeepCopy()
	desiredCopy := desired.DeepCopy()

	existingCopy.ClientConfig.CABundle = nil
	desiredCopy.ClientConfig.CABundle = nil

	existingCopy.ObjectSelector = normalizeLabelSelector(existing.ObjectSelector)
	desiredCopy.ObjectSelector = normalizeLabelSelector(desired.ObjectSelector)
	existingCopy.NamespaceSelector = normalizeLabelSelector(existing.NamespaceSelector)
	desiredCopy.NamespaceSelector = normalizeLabelSelector(desired.NamespaceSelector)

	return caChanged || !equality.Semantic.DeepEqual(existingCopy, desiredCopy)
}

// HandleCertificateEvent refreshes the webhook configurations after the admission certificate changes
func (wcm *ConfigManager) HandleCertificateEvent() {
	wcm.logger.DebugwCtx(context.Background(), "", "Received certificate changed event, try updating validating and mutating webhooks configuration")

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	if err := wcm.ensureAllWebhookConfigurations(ctx); err != nil {
		wcm.logger.ErrorwCtx(context.Background(), "", "Failed to update webhooks configuration after certificate change", "error", err)

		return
	}

	wcm.logger.InfowCtx(context.Background(), "", "Webhook configurations update successfully after certificate change")
}

// Name returns the component name used by the health checks
func (wcm *ConfigManager) Name() string {
	return webhookComponentName
}

// CheckHealth checks the component health
func (wcm *ConfigManager) CheckHealth(ctx context.Context) health.Status {
	if !wcm.ready {
		return health.StatusUnhealthy
	}

	if !conf.Config.Kubernetes.WebhookUseCertManager {
		expiryTime := wcm.certificateManager.GetCertExpiryTime()

		if time.Now().After(expiryTime) {
			return health.StatusUnhealthy
		}
	}

	return health.StatusHealthy
}

// WaitForWebhookServerReady waits until the webhook server becomes reachable
func (wcm *ConfigManager) WaitForWebhookServerReady(ctx context.Context) error {
	timer := time.NewTimer(conf.Config.Kubernetes.WebhookStartTimeout)
	defer timer.Stop()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	logTicker := time.NewTicker(5 * time.Second)
	defer logTicker.Stop()

	dialer := &net.Dialer{Timeout: 5 * time.Second}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-timer.C:
			return fmt.Errorf("webhook server not ready after %s", conf.Config.Kubernetes.WebhookStartTimeout)

		case <-logTicker.C:
			if !wcm.webhookCertFilesReady() {
				wcm.logger.InfowCtx(ctx, "", "Webhook server is still not ready: TLS certificates are missing", "cert_dir", conf.Config.Kubernetes.WebhookCertDir)
			} else {
				wcm.logger.InfowCtx(ctx, "", "Webhook server is still not ready: TLS handshake not established", "port", conf.Config.Kubernetes.WebhookPort)
			}

		case <-ticker.C:
			// First make sure the TLS files are ready
			if !wcm.webhookCertFilesReady() {
				wcm.logger.DebugwCtx(ctx, "", "Webhook certificates not ready yet")
				continue
			}

			conn, err := tls.DialWithDialer(dialer, "tcp", fmt.Sprintf("localhost:%s", conf.Config.Kubernetes.WebhookPort), &tls.Config{InsecureSkipVerify: true})
			if err != nil {
				wcm.logger.WarnwCtx(ctx, "", "Webhook server not ready yet", "reason", err)
				continue
			}

			conn.Close()
			wcm.logger.InfowCtx(ctx, "", "Webhook server is ready")

			return nil
		}
	}
}

// webhookWatchErrorHandler ignores the expected context.Canceled error raised when the
// informers stop during a graceful shutdown, and passes every other error to the
// standard handler
func webhookWatchErrorHandler(logger log.Logger) cache.WatchErrorHandlerWithContext {
	return func(ctx context.Context, r *cache.Reflector, err error) {
		if err != nil && errors.Is(err, context.Canceled) {
			logger.DebugwCtx(ctx, webhookComponentName, "Watch stopped due to context cancellation", "reflector", r.Name(), "type", r.TypeDescription())

			return
		}

		cache.DefaultWatchErrorHandler(ctx, r, err)
	}
}

// webhookCertFilesReady checks that the webhook server certificates are available
func (wcm *ConfigManager) webhookCertFilesReady() bool {
	files := []string{
		filepath.Join(conf.Config.Kubernetes.WebhookCertDir, "tls.crt"),
		filepath.Join(conf.Config.Kubernetes.WebhookCertDir, "tls.key"),
	}

	if !conf.Config.Kubernetes.WebhookUseCertManager {
		files = append(files, filepath.Join(conf.Config.Kubernetes.WebhookCertDir, "ca.crt"))
	}

	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil || info.Size() == 0 {
			return false
		}
	}

	return true
}

// normalizeLabelSelector turns an empty selector into nil
func normalizeLabelSelector(sel *metav1.LabelSelector) *metav1.LabelSelector {
	if sel == nil {
		return nil
	}

	if len(sel.MatchLabels) == 0 && len(sel.MatchExpressions) == 0 {
		return nil
	}

	return sel
}

// webhookServiceReference builds clientConfig.service of the admission webhook. The Service
// name comes from the config (--instance-name / INSTANCE_NAME): the product may be rolled out
// under any release name, and a hardcoded name would point the webhooks at a Service that
// does not exist (Job validation and mutation would silently stop working).
func webhookServiceReference(path string, port int32) *admissionregistrationv1.ServiceReference {
	return &admissionregistrationv1.ServiceReference{
		Namespace: conf.Config.Kubernetes.Namespace,
		Name:      conf.Config.Kubernetes.InstanceNameOrDefault(),
		Path:      &path,
		Port:      kube.Int32Ptr(port),
	}
}

// ensureOwnerLabel makes sure the owner label is present
func ensureOwnerLabel(meta *metav1.ObjectMeta) bool {
	if meta.Labels == nil {
		meta.Labels = make(map[string]string)
	}

	if meta.Labels[kube.OwnerLabelKey] != kube.OwnerLabelValue {
		meta.Labels[kube.OwnerLabelKey] = kube.OwnerLabelValue

		return true
	}

	return false
}

func (wcm *ConfigManager) ensureCertManagerAnnotation(meta *metav1.ObjectMeta) bool {
	if !conf.Config.Kubernetes.WebhookUseCertManager {
		return false
	}

	if meta.Annotations == nil {
		meta.Annotations = make(map[string]string)
	}

	desired := certManagerCAInjectionTarget(conf.Config.Kubernetes.Namespace, conf.Config.Kubernetes.WebhookCertManagerCertName)
	if meta.Annotations["cert-manager.io/inject-ca-from"] != desired {
		meta.Annotations["cert-manager.io/inject-ca-from"] = desired

		return true
	}

	return false
}

// certManagerCAInjectionTarget returns the cert-manager.io/inject-ca-from value
func certManagerCAInjectionTarget(namespace, certificateName string) string {
	if certificateName == "" {
		certificateName = "kretto-webhook-cert"
	}

	return fmt.Sprintf("%s/%s", namespace, certificateName)
}
