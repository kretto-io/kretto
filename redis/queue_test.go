package redisclient

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/testutil"
	testutil_observability "github.com/kretto-io/kretto/internal/testutil/observability"
)

func setupTest(t *testing.T) (*RedisClient, *testutil.TestConfig) {
	t.Helper()

	config := testutil.NewTestConfig(t)
	config.Setup()
	// These fixtures push straight to list keys (LPush/LMOVE): pin the list queue explicitly.
	config.WithQueueType("list")

	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name: "test-action",
			},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{
					Enabled: true,
					Limit:   5,
				},
			},
		},
	})

	// Bring up miniredis and configure it
	testutil.NewMiniredisEnv(t)

	// Create the actionProvider
	actionProvider := testutil.NewTestActionProvider(config, nil)

	ctx, cancel := context.WithCancel(context.Background())
	tr := testutil_observability.NewTestTracing(t)

	testRedis, err := NewRedisClient(ctx, tr.Manager.GetTracingService(), testutil_observability.NewTestMetrics(t), testutil.NewTestLogManager(t))
	require.NoError(t, err)
	testRedis.Init(actionProvider)

	t.Cleanup(func() {
		cancel()
		config.Cleanup()
	})

	return testRedis, config
}

// TestRedisClient_CheckAllQueues checks that queues of the required type exist based on the config.
// After the minimal required list is determined from the config, a message is added to each queue
// (so the queue exists). Then the function under test is called.
//
// Route: Add action -> Prepare list queues -> Add message to every queues -> Check list queues
func TestRedisClient_CheckAllQueues(t *testing.T) {
	q, config := setupTest(t)

	// Add another action
	config.AddAction(v1alpha1.Action{
		ObjectMeta: metav1.ObjectMeta{
			Name: "another-action",
		},
		Spec: v1alpha1.ActionSpec{
			Params: &v1alpha1.ParamsConfig{
				Enabled: true,
				Limit:   2,
			},
		},
	})

	queueName, _ := getQueueOrStreamName(q.adapter.GetTypeClient(), QueueJobs, "")
	dlqName, _ := getQueueOrStreamName(q.adapter.GetTypeClient(), DeadLetterJobs, "")
	delayName1, _ := getQueueOrStreamName(q.adapter.GetTypeClient(), DelayJobs, "test-action")
	delayName2, _ := getQueueOrStreamName(q.adapter.GetTypeClient(), DelayJobs, "another-action")

	queues := []string{queueName, dlqName, delayName1, delayName2}

	for _, queue := range queues {
		err := q.client.LPush(q.ctx, queue, "test").Err()
		require.NoError(t, err)
	}

	err := q.CheckAllQueues()
	require.NoError(t, err)
}
