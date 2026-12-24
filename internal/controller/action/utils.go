package action

import (
	"sort"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/system/certificates"
)

// getTLSSecretRefFromAction extracts the TLS Secret reference of the Action
func getTLSSecretRefFromAction(action *actionv1.Action) *certificates.TLSSecretRef {
	if action == nil || action.Spec.Params == nil {
		return nil
	}

	if action.Spec.Params.Completion.Webhook == nil || action.Spec.Params.Completion.Webhook.TLS == nil {
		return nil
	}

	tls := action.Spec.Params.Completion.Webhook.TLS
	if tls.SecretName == "" {
		return nil
	}

	return &certificates.TLSSecretRef{
		Name: tls.SecretName,
	}
}

// tlsSecretRefsEqual compares the TLS Secrets
func tlsSecretRefsEqual(a, b *certificates.TLSSecretRef) bool {
	if a == nil && b == nil {
		return true
	}

	if a == nil || b == nil {
		return false
	}

	return a.Name == b.Name
}

// getWebhookCredentialRefsFromAction collects the Secret names the delivery takes credentials from
func getWebhookCredentialRefsFromAction(action *actionv1.Action) []string {
	if action == nil || action.Spec.Params == nil {
		return nil
	}

	webhook := action.Spec.Params.Completion.Webhook
	if webhook == nil {
		return nil
	}

	seen := make(map[string]struct{}, 3)
	names := make([]string, 0, 3)

	add := func(name string) {
		if name == "" {
			return
		}

		if _, ok := seen[name]; ok {
			return
		}

		seen[name] = struct{}{}
		names = append(names, name)
	}

	if webhook.Auth != nil {
		if webhook.Auth.BasicAuth != nil && webhook.Auth.BasicAuth.Password != nil {
			add(webhook.Auth.BasicAuth.Password.Name)
		}

		if webhook.Auth.BearerToken != nil && webhook.Auth.BearerToken.TokenSecretRef != nil {
			add(webhook.Auth.BearerToken.TokenSecretRef.Name)
		}
	}

	if webhook.Proxy != nil && webhook.Proxy.Auth != nil && webhook.Proxy.Auth.Password != nil {
		add(webhook.Proxy.Auth.Password.Name)
	}

	// Headers whose values come from a Secret
	for _, ref := range webhook.HeadersFromSecrets {
		add(ref.Name)
	}

	if len(names) == 0 {
		return nil
	}

	// The order is deterministic: some names come from maps (headersFromSecrets)
	sort.Strings(names)

	return names
}
