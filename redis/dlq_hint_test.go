package redisclient

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
)

// withHintTTL enables DLQ hints for the test duration (in the test config the TTL defaults to 0)
func withHintTTL(t *testing.T, ttl time.Duration) {
	t.Helper()

	original := conf.Config.Redis.DLQHintTTL
	conf.Config.Redis.DLQHintTTL = ttl
	t.Cleanup(func() { conf.Config.Redis.DLQHintTTL = original })
}

// TestDLQHint_SetGetClear checks the basic cycle of the DLQ hit hint:
// write → read → delete (this is what the poll API relies on instead of 404).
func TestDLQHint_SetGetClear(t *testing.T) {
	client, _ := setupTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	at := time.Now().UTC().Truncate(time.Second)
	hint := contracts.DLQHint{ID: "task-1", Action: "report", Reason: contracts.DeadLetterReasonActionDisabled, At: at}

	require.NoError(t, client.SetDLQHint(ctx, hint))

	got, ok := client.GetDLQHint(ctx, "task-1")
	require.True(t, ok)
	assert.Equal(t, "task-1", got.ID)
	assert.Equal(t, "report", got.Action)
	assert.Equal(t, contracts.DeadLetterReasonActionDisabled, got.Reason)

	// The TTL comes from the config
	ttl, err := client.client.TTL(ctx, hintKey("task-1")).Result()
	require.NoError(t, err)
	assert.Greater(t, ttl, time.Duration(0))

	require.NoError(t, client.ClearDLQHint(ctx, "task-1"))

	_, ok = client.GetDLQHint(ctx, "task-1")
	assert.False(t, ok, "after clearing, the hint is not readable")
}

// TestDLQHint_DisabledByConfig checks that DLQHintTTL=0 disables the hints
// (the poll API behavior stays the same — 404).
func TestDLQHint_DisabledByConfig(t *testing.T) {
	client, _ := setupTest(t)
	withHintTTL(t, 0)
	ctx := context.Background()

	require.NoError(t, client.SetDLQHint(ctx, contracts.DLQHint{ID: "task-2", Reason: contracts.DeadLetterReasonUnknown}))

	_, ok := client.GetDLQHint(ctx, "task-2")
	assert.False(t, ok)
}

// TestDLQHint_InvalidID checks that an invalid id (not DNS-1123) creates no key:
// otherwise arbitrary characters would end up in the key name.
func TestDLQHint_InvalidID(t *testing.T) {
	client, _ := setupTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	require.NoError(t, client.SetDLQHint(ctx, contracts.DLQHint{ID: "ORDER_123", Reason: contracts.DeadLetterReasonUnknown}))

	keys, err := client.client.Keys(ctx, dlqHintKeyPrefix+"*").Result()
	require.NoError(t, err)
	assert.Empty(t, keys)

	_, ok := client.GetDLQHint(ctx, "ORDER_123")
	assert.False(t, ok)
}

// TestSetDLQHintForTask checks that the hint is built from the original job JSON
func TestSetDLQHintForTask(t *testing.T) {
	client, _ := setupTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	require.NoError(t, client.SetDLQHintForTask(ctx, []byte(`{"id":"task-3","type":"report"}`), contracts.DeadLetterReasonValidationFailed))

	hint, ok := client.GetDLQHint(ctx, "task-3")
	require.True(t, ok)
	assert.Equal(t, "report", hint.Action)
	assert.Equal(t, contracts.DeadLetterReasonValidationFailed, hint.Reason)

	// garbage instead of payload — no panic and no key
	require.NoError(t, client.SetDLQHintForTask(ctx, []byte("not-json"), contracts.DeadLetterReasonPayloadError))
}

// TestEnqueueToDeadLetter_WritesHint checks the main path: any job entering the DLQ
// leaves a hint, and the poll API returns the reason from it instead of 404.
func TestEnqueueToDeadLetter_WritesHint(t *testing.T) {
	client, _ := setupTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	data := `{"id":"task-4","type":"report"}`

	_, err := client.EnqueueToDeadLetter(ctx, data, contracts.ErrActionDisabled)
	require.NoError(t, err)

	hint, ok := client.GetDLQHint(ctx, "task-4")
	require.True(t, ok)
	assert.Equal(t, contracts.DeadLetterReasonActionDisabled, hint.Reason)

	// invalid_json (the payload does not parse as a job) leaves no hint
	_, err = client.EnqueueToDeadLetter(ctx, "broken-json", contracts.ErrUnrecognizedFormatJSON)
	require.NoError(t, err)

	_, ok = client.GetDLQHint(ctx, "broken-json")
	assert.False(t, ok)
}

// TestHintStore_DelForTask: dropping the hint by the original payload is exactly what queue
// adapters do when a job returns from the DLQ to work. A foreign hint is untouched, garbage and a store without
// a connection do not panic (the hint is a clue, it must not break the main flow).
//
// Route: hintStore.delForTask(taskData) -> DEL dlq:hint:<id>
func TestHintStore_DelForTask(t *testing.T) {
	client, _ := setupTest(t)
	withHintTTL(t, 48*time.Hour)
	ctx := context.Background()

	require.NoError(t, client.SetDLQHintForTask(ctx, []byte(`{"id":"task-5","type":"report"}`), contracts.DeadLetterReasonActionDisabled))
	require.NoError(t, client.SetDLQHintForTask(ctx, []byte(`{"id":"task-6","type":"report"}`), contracts.DeadLetterReasonActionDisabled))

	require.NoError(t, client.hints().delForTask(ctx, []byte(`{"id":"task-5","type":"report"}`)))

	_, ok := client.GetDLQHint(ctx, "task-5")
	assert.False(t, ok, "the hint of the returned job is dropped")

	_, ok = client.GetDLQHint(ctx, "task-6")
	assert.True(t, ok, "the hint of a foreign job is untouched")

	// garbage and an unusable id silently do nothing
	require.NoError(t, client.hints().delForTask(ctx, []byte("not-json")))
	require.NoError(t, client.hints().delForTask(ctx, []byte(`{"id":"ORDER_1"}`)))

	// a store without a connection — no panic and no error
	require.NoError(t, newHintStore(nil, nil, nil).delForTask(ctx, []byte(`{"id":"task-6"}`)))

	_, ok = client.GetDLQHint(ctx, "task-6")
	assert.True(t, ok, "clearing without a connection breaks nothing")
}
