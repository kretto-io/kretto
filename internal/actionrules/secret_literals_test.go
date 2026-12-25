package actionrules

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestSecretLiteralWarnings checks the lint that reports credentials kept as literals in an Action
// definition instead of Secret references: secret-like env literals, credential arguments, webhook
// header values and URL credentials are reported; Secret references and neutral config values are
// not; the warning text never includes the value itself.
func TestSecretLiteralWarnings(t *testing.T) {
	cases := []struct {
		name         string
		action       *actionv1.Action
		wantContains string
		forbidden    string
		wantEmpty    bool
	}{
		{
			name:         "secret-like env literal",
			action:       actionWithEnv("DB_PASSWORD", "s3cr3t-value"),
			wantContains: "spec.containers.env[0] (DB_PASSWORD) has a literal value",
			forbidden:    "s3cr3t-value",
		},
		{
			name:      "neutral env literal is config, not a warning",
			action:    actionWithEnv("TARGET_URL", "https://wrong-host"),
			wantEmpty: true,
		},
		{
			name: "env from a Secret reference is not a warning",
			action: withContainer(&actionv1.Container{
				Name:  "main",
				Image: "nginx",
				Env: []corev1.EnvVar{{
					Name: "DB_PASSWORD",
					ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "app-db"},
						Key:                  "password",
					}},
				}},
			}),
			wantEmpty: true,
		},
		{
			name: "init container env literal",
			action: &actionv1.Action{Spec: actionv1.ActionSpec{Spec: &actionv1.SpecConfig{
				Container:      &actionv1.Container{Name: "main", Image: "nginx"},
				InitContainers: []actionv1.Container{{Name: "init", Image: "busybox", Env: []corev1.EnvVar{{Name: "API_TOKEN", Value: "tok"}}}},
			}}},
			wantContains: "spec.initContainers[0].env[0] (API_TOKEN) has a literal value",
			forbidden:    "tok",
		},
		{
			name: "credential argument",
			action: withContainer(&actionv1.Container{
				Name:  "main",
				Image: "nginx",
				Args:  []string{"--token=abc123"},
			}),
			wantContains: "spec.containers.args[0] looks like a credential literal",
			forbidden:    "abc123",
		},
		{
			name: "neutral flag argument",
			action: withContainer(&actionv1.Container{
				Name:  "main",
				Image: "nginx",
				Args:  []string{"--token-ttl=5"},
			}),
			wantEmpty: true,
		},
		{
			name: "credentials in the URL of an argument",
			action: withContainer(&actionv1.Container{
				Name:    "main",
				Image:   "nginx",
				Command: []string{"psql", "postgres://user:pa55word@db:5432/app"},
			}),
			wantContains: "spec.containers.command[1] looks like a credential literal",
			forbidden:    "pa55word",
		},
		{
			name: "webhook header literal",
			action: withWebhook(&actionv1.WebhookConfig{
				URL:     "https://example.com/hook",
				Headers: map[string]string{"Authorization": "Bearer abc", "X-Source": "kretto"},
			}),
			wantContains: `params.completion.webhook.headers["Authorization"] has a literal value`,
			forbidden:    "Bearer abc",
		},
		{
			name:         "webhook url with a token query parameter",
			action:       withWebhook(&actionv1.WebhookConfig{URL: "https://example.com/hook?token=abc"}),
			wantContains: `params.completion.webhook.url has a secret-like query parameter "token"`,
			forbidden:    "abc",
		},
		{
			name:         "webhook url with credentials in the authority",
			action:       withWebhook(&actionv1.WebhookConfig{URL: "https://user:pass@example.com/hook"}),
			wantContains: "params.completion.webhook.url contains credentials in the URL authority",
			forbidden:    "user:pass",
		},
		{
			name:      "webhook url with a neutral query parameter",
			action:    withWebhook(&actionv1.WebhookConfig{URL: "https://example.com/hook?page=1"}),
			wantEmpty: true,
		},
		{
			name: "webhook proxy url with credentials",
			action: withWebhook(&actionv1.WebhookConfig{
				URL:   "https://example.com/hook",
				Proxy: &actionv1.ProxyConfig{URL: "http://user:pass@proxy:3128"},
			}),
			wantContains: "params.completion.webhook.proxy.url contains credentials in the URL authority",
			forbidden:    "user:pass",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			warnings := SecretLiteralWarnings(tc.action)

			if tc.wantEmpty {
				assert.Empty(t, warnings)

				return
			}

			require.NotEmpty(t, warnings)
			assert.Contains(t, strings.Join(warnings, "\n"), tc.wantContains)

			for _, warning := range warnings {
				assert.NotContains(t, warning, tc.forbidden, "the warning leaked the value")
			}
		})
	}

	t.Run("nil action gives no warnings", func(t *testing.T) {
		assert.Nil(t, SecretLiteralWarnings(nil))
	})
}

// actionWithEnv builds an Action whose main container has one literal env variable
func actionWithEnv(name, value string) *actionv1.Action {
	return withContainer(&actionv1.Container{
		Name:  "main",
		Image: "nginx",
		Env:   []corev1.EnvVar{{Name: name, Value: value}},
	})
}

// withContainer builds an Action with the given main container
func withContainer(container *actionv1.Container) *actionv1.Action {
	return &actionv1.Action{Spec: actionv1.ActionSpec{Spec: &actionv1.SpecConfig{Container: container}}}
}

// withWebhook builds an Action whose completion webhook is the given config
func withWebhook(webhook *actionv1.WebhookConfig) *actionv1.Action {
	return &actionv1.Action{Spec: actionv1.ActionSpec{
		Params: &actionv1.ParamsConfig{Completion: actionv1.CompletionConfig{Webhook: webhook}},
		Spec:   &actionv1.SpecConfig{Container: &actionv1.Container{Name: "main", Image: "nginx"}},
	}}
}
