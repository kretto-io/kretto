package web

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/health"
)

func setupWebServerTest(t *testing.T, secret *corev1.Secret) (*WebServer, *httptest.Server, context.CancelFunc) {
	t.Helper()

	return setupWebServerTestWith(t, secret, nil)
}

// setupWebServerTestWith builds WebServer like setupWebServerTest, but lets the test
// adjust conf.Config before the server is created (for example, the rate limiter mode):
// NewWebServer reads the config at call time.
func setupWebServerTestWith(t *testing.T, secret *corev1.Secret, mutate func()) (*WebServer, *httptest.Server, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		},
	})

	if mutate != nil {
		mutate()
	}

	clientset := fake.NewClientset()
	actionProvider := testutil.NewTestActionProvider(config, clientset)

	var authManager *auth.Manager

	if secret != nil {
		config.WithWebAuthSecret(secret.Name)
		secret.Namespace = conf.Config.Kubernetes.Namespace

		_, err := clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Create(ctx, secret, metav1.CreateOptions{})
		require.NoError(t, err)

		authManager = auth.NewAuthManager(ctx, clientset, testutil.NewTestLogger(t), nil)
		err = authManager.Init(ctx, secret.Name)
		require.NoError(t, err)
	}

	ws := NewWebServer(ctx, nil, testutil_observability.NewTestMetrics(t), actionProvider, authManager, testutil.NewTestLogger(t))
	ws.setupRoutes()

	ts := httptest.NewServer(ws.server.Handler)

	health.InitHealthManager()

	t.Cleanup(func() {
		ts.Close()
		cancel()
		config.Cleanup()
	})

	return ws, ts, cancel
}

func setupWebServerOnlyRoutes(t *testing.T) (*WebServer, *mux.Router, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
		},
	})

	clientset := fake.NewClientset()
	actionProvider := testutil.NewTestActionProvider(config, clientset)

	ws := NewWebServer(ctx, nil, testutil_observability.NewTestMetrics(t), actionProvider, nil, testutil.NewTestLogger(t))
	ws.setupRoutes()

	health.InitHealthManager()

	t.Cleanup(func() {
		cancel()
		config.Cleanup()
	})

	return ws, ws.router, cancel
}
