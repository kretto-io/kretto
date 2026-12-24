package webhookcontroller

import (
	"sync"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WebhookType is the webhook kind: Mutating or Validating
type WebhookType string

// WebhookConfig describes one webhook under management
type WebhookConfig struct {
	Name              string
	Type              WebhookType
	Path              string
	Rules             []admissionregistrationv1.RuleWithOperations
	ObjectSelector    *metav1.LabelSelector
	NamespaceSelector *metav1.LabelSelector
	TimeoutSeconds    *int32
	FailurePolicy     *admissionregistrationv1.FailurePolicyType
}

const (
	// MutatingWebhookType marks the webhook as Mutating in the registry
	MutatingWebhookType WebhookType = "Mutating"

	// ValidatingWebhookType marks the webhook as Validating in the registry
	ValidatingWebhookType WebhookType = "Validating"

	MutatingWebhookConfigurationName   = "kretto-mutating-webhooks"
	ValidatingWebhookConfigurationName = "kretto-validating-webhooks"
)

// WebhookRegistry holds every webhook under management
type WebhookRegistry struct {
	sync.RWMutex

	webhooks map[string]*WebhookConfig
}

// NewWebhookRegistry creates the webhookRegistry
func NewWebhookRegistry() *WebhookRegistry {
	return &WebhookRegistry{
		webhooks: make(map[string]*WebhookConfig),
	}
}

// Register adds a webhook to the registry
func (wr *WebhookRegistry) Register(cfg *WebhookConfig) {
	wr.Lock()
	defer wr.Unlock()

	wr.webhooks[cfg.Name] = cfg
}

// GetWebhooksByConfigName groups the webhooks by configuration name
func (wr *WebhookRegistry) GetWebhooksByConfigName(webhookType WebhookType) map[string][]*WebhookConfig {
	wr.RLock()
	defer wr.RUnlock()

	result := make(map[string][]*WebhookConfig)
	for _, webhook := range wr.webhooks {
		if webhook.Type == webhookType {
			configName := webhook.getConfigurationName()
			result[configName] = append(result[configName], webhook)
		}
	}

	return result
}

// getConfigurationName resolves the WebhookConfiguration name of a webhook
func (wc *WebhookConfig) getConfigurationName() string {
	if wc.Type == MutatingWebhookType {
		return MutatingWebhookConfigurationName
	}

	return ValidatingWebhookConfigurationName
}
