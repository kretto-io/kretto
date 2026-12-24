package action

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_k8s "github.com/kretto-io/kretto/internal/testutil/k8s"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/secrets"
)

// actionWithWebhook builds an Action with the given webhook configuration
func actionWithWebhook(name string, webhook *actionv1.WebhookConfig) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: conf.Config.Kubernetes.Namespace},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{Webhook: webhook},
			},
		},
	}
}

// basicAuthWebhook — a webhook with BasicAuth referencing the Secret secretName
func basicAuthWebhook(secretName string) *actionv1.WebhookConfig {
	return &actionv1.WebhookConfig{
		Auth: &actionv1.AuthConfig{
			BasicAuth: &actionv1.BasicAuthConfig{
				Username: "user",
				Password: &actionv1.SecretKeySelector{Name: secretName, Key: "password"},
			},
		},
	}
}

// bearerWebhook — a webhook with BearerToken
func bearerWebhook(secretName string) *actionv1.WebhookConfig {
	return &actionv1.WebhookConfig{
		Auth: &actionv1.AuthConfig{
			BearerToken: &actionv1.BearerTokenConfig{
				TokenSecretRef: &actionv1.SecretKeySelector{Name: secretName, Key: "token"},
			},
		},
	}
}

// proxyAuthWebhook — a webhook with a proxy requiring BasicAuth
func proxyAuthWebhook(secretName string) *actionv1.WebhookConfig {
	return &actionv1.WebhookConfig{
		Proxy: &actionv1.ProxyConfig{
			URL: "http://proxy:3128",
			Auth: &actionv1.BasicAuthConfig{
				Username: "user",
				Password: &actionv1.SecretKeySelector{Name: secretName, Key: "password"},
			},
		},
	}
}

// TestGetWebhookCredentialRefsFromAction checks collecting delivery credential Secret names.
func TestGetWebhookCredentialRefsFromAction(t *testing.T) {
	tests := []struct {
		name   string
		action *actionv1.Action
		want   []string
	}{
		{name: "nil action", action: nil, want: nil},
		{name: "no params", action: &actionv1.Action{}, want: nil},
		{name: "no webhook", action: actionWithWebhook("a", nil), want: nil},
		{name: "basic auth", action: actionWithWebhook("a", basicAuthWebhook("ba-secret")), want: []string{"ba-secret"}},
		{name: "bearer token", action: actionWithWebhook("a", bearerWebhook("bt-secret")), want: []string{"bt-secret"}},
		{name: "proxy auth", action: actionWithWebhook("a", proxyAuthWebhook("proxy-secret")), want: []string{"proxy-secret"}},
		{
			name: "deduplicate names",
			action: actionWithWebhook("a", &actionv1.WebhookConfig{
				Auth: &actionv1.AuthConfig{
					BasicAuth:   &actionv1.BasicAuthConfig{Username: "u", Password: &actionv1.SecretKeySelector{Name: "shared", Key: "password"}},
					BearerToken: &actionv1.BearerTokenConfig{TokenSecretRef: &actionv1.SecretKeySelector{Name: "shared", Key: "token"}},
				},
				Proxy: &actionv1.ProxyConfig{
					URL:  "http://proxy:3128",
					Auth: &actionv1.BasicAuthConfig{Username: "u", Password: &actionv1.SecretKeySelector{Name: "proxy", Key: "password"}},
				},
			}),
			want: []string{"proxy", "shared"},
		},
		{
			name: "headers from secrets",
			action: actionWithWebhook("a", &actionv1.WebhookConfig{
				HeadersFromSecrets: map[string]actionv1.SecretKeySelector{
					"X-Signature": {Name: "sig-secret", Key: "sig"},
					"X-Api-Token": {Name: "hdr-secret", Key: "token"},
				},
			}),
			want: []string{"hdr-secret", "sig-secret"},
		},
		{
			name: "headers from secrets deduplicated with auth",
			action: actionWithWebhook("a", &actionv1.WebhookConfig{
				Auth: &actionv1.AuthConfig{
					BasicAuth: &actionv1.BasicAuthConfig{Username: "u", Password: &actionv1.SecretKeySelector{Name: "shared", Key: "password"}},
				},
				HeadersFromSecrets: map[string]actionv1.SecretKeySelector{
					"X-Api-Token": {Name: "shared", Key: "token"},
				},
			}),
			want: []string{"shared"},
		},
		{name: "empty names skipped", action: actionWithWebhook("a", basicAuthWebhook("")), want: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, getWebhookCredentialRefsFromAction(tt.action))
		})
	}
}

// TestSyncWebhookCredentialSecrets_RefCount checks reconciling the set of tracked delivery
// secrets with the Action references (create/update/delete), taking references into account.
func TestSyncWebhookCredentialSecrets_RefCount(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()

	registry := secrets.NewRegistry[*secrets.Data](
		testutil_k8s.NewTestK8s(t).Client,
		conf.Config.Kubernetes.Namespace,
		secrets.DecodeData,
		testutil.NewTestLogger(t),
	)

	reconciler := &Reconciler{SecretRegistry: registry}

	// create: the Action credentials are registered
	reconciler.syncWebhookCredentialSecrets(nil, actionWithWebhook("a1", basicAuthWebhook("s1")))
	assert.True(t, registry.IsRegistered("s1"))

	// update: the old reference is removed, the new one is added
	reconciler.syncWebhookCredentialSecrets(
		actionWithWebhook("a1", basicAuthWebhook("s1")),
		actionWithWebhook("a1", basicAuthWebhook("s2")),
	)
	assert.False(t, registry.IsRegistered("s1"))
	assert.True(t, registry.IsRegistered("s2"))

	// delete: all references are removed
	reconciler.syncWebhookCredentialSecrets(actionWithWebhook("a1", basicAuthWebhook("s2")), nil)
	assert.False(t, registry.IsRegistered("s2"))
}

// TestSyncWebhookCredentialSecrets_NilRegistry checks that a call without a registry is safe.
func TestSyncWebhookCredentialSecrets_NilRegistry(t *testing.T) {
	reconciler := &Reconciler{}

	assert.NotPanics(t, func() {
		reconciler.syncWebhookCredentialSecrets(nil, actionWithWebhook("a1", basicAuthWebhook("s1")))
	})
}

// TestGetActiveWebhookSecrets checks the startup collection of delivery secrets together with owners:
// the registry accounts for references by owner, so re-registering the same Action is idempotent,
// and a shared Secret shows everyone referencing it.
func TestGetActiveWebhookSecrets(t *testing.T) {
	reconciler, _, ctx := setupTest(t)

	require.NoError(t, reconciler.Create(ctx, actionWithWebhook("a1", basicAuthWebhook("shared"))))
	require.NoError(t, reconciler.Create(ctx, actionWithWebhook("a2", basicAuthWebhook("shared"))))
	require.NoError(t, reconciler.Create(ctx, actionWithWebhook("a3", bearerWebhook("token-secret"))))

	logMgr, err := log.NewLoggerManager(&conf.Config.Log, files.NewFileManager())
	require.NoError(t, err)

	owners, err := GetActiveWebhookSecrets(ctx, reconciler.Client, logMgr)
	require.NoError(t, err)

	require.Len(t, owners, 2)
	assert.ElementsMatch(t, []string{"a1", "a2"}, owners["shared"], "shared Secret: two owners")
	assert.ElementsMatch(t, []string{"a3"}, owners["token-secret"])
}
