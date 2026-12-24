package secrets

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/internal/testutil"
)

// TestLive_FileProviderIsRunner — the file source watches for changes itself,
// so the consumer runs it through secrets.Runner
func TestLive_FileProviderIsRunner(t *testing.T) {
	provider := NewFileProvider[*testCreds](t.TempDir(), decodeTestCreds, testutil.NewTestLogger(t), time.Minute)

	runner, ok := any(provider).(Runner)
	require.True(t, ok)
	assert.NotNil(t, runner)
}

// TestLive_ProviderIsNotRunner — the Secret source does not poll files: updates come
// from the controller via Subscriber, it does not need a background Run
func TestLive_ProviderIsNotRunner(t *testing.T) {
	provider := NewProvider[*testCreds](fake.NewClientset(), "namespace", "creds", decodeTestCreds, testutil.NewTestLogger(t))

	_, ok := any(provider).(Runner)
	assert.False(t, ok)
}

// TestLive_FileProviderServesThroughInterface — the snapshot and subscription are available via Live,
// so the consumer does not need the concrete source type
func TestLive_FileProviderServesThroughInterface(t *testing.T) {
	dir := writeCredsDir(t, map[string]string{"username": "admin", "password": "s3cret"})

	var source Live[*testCreds] = NewFileProvider[*testCreds](dir, decodeTestCreds, testutil.NewTestLogger(t), time.Minute)

	require.NoError(t, source.Init(context.Background()))

	creds, loaded := source.Get()
	require.True(t, loaded)
	assert.Equal(t, "admin", creds.Username)

	var notified []string

	source.OnChange(func(current *testCreds) { notified = append(notified, current.Username) })

	assert.Equal(t, []string{"admin"}, notified, "a subscription to a loaded snapshot calls the listener immediately")
}
