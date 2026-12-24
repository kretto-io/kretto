package redisclient

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

const (
	queueTypeList   = "list"
	queueTypeStream = "stream"
)

// requeueTestActions is the Action set for checking requeue skip reasons:
// an enabled Action and a cron Action with manual run disabled.
func requeueTestActions() []v1alpha1.Action {
	return []v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "enabled-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "cron-no-manual-run"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5, ManualRun: false},
				Cron:   &v1alpha1.CronConfig{Schedule: "* * * * *"},
			},
		},
	}
}

// setupDLQRequeueTest brings up the adapter of the chosen type with a DLQ fixture.
func setupDLQRequeueTest(t *testing.T, queueType string) (contracts.QueueClient, *redis.Client) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType(queueType)
	config.WithActions(requeueTestActions())

	env := testutil.NewMiniredisEnv(t)
	validator := NewJobValidator(testutil.NewTestActionProvider(config, nil))
	tr := testutil_observability.NewTestTracing(t)

	t.Cleanup(config.Cleanup)

	if queueType == queueTypeStream {
		adapter := NewStreamQueueAdapter(env.RawClient, "test-consumer", 50*time.Millisecond, validator, tr.SpanHelper, env.Logger, nil)

		stream, err := getQueueOrStreamName(adapter.GetTypeClient(), QueueJobs, "")
		require.NoError(t, err)

		err = env.RawClient.XGroupCreateMkStream(context.Background(), stream, adapter.consumerName+"-group", "0").Err()
		if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
			require.NoError(t, err)
		}

		return adapter, env.RawClient
	}

	return NewListQueueAdapter(env.RawClient, tr.SpanHelper, validator, env.Logger, nil), env.RawClient
}

// deadLetterPayload builds a DLQ message with a job of the given type and returns
// the payload and its DLQ id (requeue works by it).
func deadLetterPayload(t *testing.T, taskType string) ([]byte, string) {
	t.Helper()

	task, err := json.Marshal(contracts.JobTask{
		ID:     "task-" + taskType,
		Type:   taskType,
		UserID: "user1",
	})
	require.NoError(t, err)

	payload, err := contracts.DataToDeadLetterTask(
		string(task),
		contracts.DeadLetterReasonPayloadError,
		errors.New("previous failure"),
	)
	require.NoError(t, err)

	var deadLetter contracts.JobDeadLetterTask
	require.NoError(t, json.Unmarshal(payload, &deadLetter))

	return payload, deadLetter.ID
}

func pushDeadLetter(t *testing.T, queueType string, rdb *redis.Client, queue string, payloads ...[]byte) {
	t.Helper()

	for _, payload := range payloads {
		if queueType == queueTypeStream {
			err := rdb.XAdd(context.Background(), &redis.XAddArgs{
				Stream: queue,
				Values: map[string]interface{}{
					"data":        string(payload),
					"_queue_type": DeadLetterJobs,
					"_attempts":   0,
				},
			}).Err()
			require.NoError(t, err)

			continue
		}

		require.NoError(t, rdb.LPush(context.Background(), queue, string(payload)).Err())
	}
}

func queueLength(t *testing.T, queueType string, rdb *redis.Client, queue string) int64 {
	t.Helper()

	if queueType == queueTypeStream {
		length, err := rdb.XLen(context.Background(), queue).Result()
		require.NoError(t, err)

		return length
	}

	length, err := rdb.LLen(context.Background(), queue).Result()
	require.NoError(t, err)

	return length
}

// TestMoveDLQMessagesByID_ReportsMachineReadableSkips checks the requeue contract:
// messages that cannot be returned and missing IDs are not an error
// but come back in skipped with a machine reason; a valid message is moved.
//
// Route: DLQ[valid, unknown-type, cron-no-manual] + request [3 ids + absent] ->
// moved=1, skipped=[undefined_type_task, manual_run_disabled, not_found]
func TestMoveDLQMessagesByID_ReportsMachineReadableSkips(t *testing.T) {
	for _, queueType := range []string{queueTypeList, queueTypeStream} {
		t.Run(queueType, func(t *testing.T) {
			ctx := context.Background()

			client, rdb := setupDLQRequeueTest(t, queueType)

			dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
			require.NoError(t, err)

			main, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
			require.NoError(t, err)

			validPayload, validID := deadLetterPayload(t, "enabled-action")
			unknownTypePayload, unknownTypeID := deadLetterPayload(t, "missing-action")
			cronPayload, cronID := deadLetterPayload(t, "cron-no-manual-run")

			pushDeadLetter(t, queueType, rdb, dlq, validPayload, unknownTypePayload, cronPayload)

			requested := []string{validID, unknownTypeID, cronID, "absent-id"}

			moved, skipped, err := client.MoveDLQMessagesByID(ctx, dlq, main, requested)
			require.NoError(t, err)

			assert.Equal(t, int64(1), moved, "only the valid message is returned")
			assert.ElementsMatch(t, []contracts.RequeueSkip{
				{ID: unknownTypeID, Reason: contracts.DeadLetterReasonUndefinedType},
				{ID: cronID, Reason: contracts.DeadLetterReasonManualRunDisabled},
				{ID: "absent-id", Reason: contracts.DeadLetterReasonNotFound},
			}, skipped, "every skip must have a machine reason")

			assert.Equal(t, int64(2), queueLength(t, queueType, rdb, dlq), "invalid messages stay in the DLQ")
			assert.Equal(t, int64(1), queueLength(t, queueType, rdb, main), "the valid message moved to the main queue")
		})
	}
}

// TestMoveDLQMessagesByID_AllValid_NoSkips checks that a successful requeue
// returns no false skips.
//
// Route: DLQ[valid] + request [id] -> moved=1, skipped empty
func TestMoveDLQMessagesByID_AllValid_NoSkips(t *testing.T) {
	for _, queueType := range []string{queueTypeList, queueTypeStream} {
		t.Run(queueType, func(t *testing.T) {
			ctx := context.Background()

			client, rdb := setupDLQRequeueTest(t, queueType)

			dlq, err := getQueueOrStreamName(client.GetTypeClient(), DeadLetterJobs, "")
			require.NoError(t, err)

			main, err := getQueueOrStreamName(client.GetTypeClient(), QueueJobs, "")
			require.NoError(t, err)

			payload, id := deadLetterPayload(t, "enabled-action")
			pushDeadLetter(t, queueType, rdb, dlq, payload)

			moved, skipped, err := client.MoveDLQMessagesByID(ctx, dlq, main, []string{id})
			require.NoError(t, err)

			assert.Equal(t, int64(1), moved)
			assert.Empty(t, skipped)
			assert.Equal(t, int64(0), queueLength(t, queueType, rdb, dlq))
		})
	}
}
