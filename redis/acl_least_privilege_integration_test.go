//go:build integration

package redisclient_test

// ACL contract: the minimal permissions of the Redis service user.
// Here the contract is checked "in battle": Redis is started
// with a user that has nothing extra (-@all), and the test runs the full
// queue work cycle. If the contract is incomplete — the test fails with NOPERM/NOPASS.
//
// Reverse check: a user without access to the processing key cannot run
// Dequeue — BLMOVE is a multi-key command, it needs permissions on both keys.
//
// DLQ hints (`dlq:hint:<id>`) are checked not only by the permissions in the fixture but also by a live
// SET → GET → DEL cycle: the poll API reads the hint through the same service user, so an error
// in the key pattern or a forgotten `+get` shows up here, not in production as a silent 404.

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
	"github.com/kretto-io/kretto/internal/testutil"
	testutilredis "github.com/kretto-io/kretto/internal/testutil/redis"
	redisclient "github.com/kretto-io/kretto/redis"
	"github.com/kretto-io/kretto/system/observability"
)

const (
	// svcUser is the service user with minimal permissions from the contract.
	svcUser     = "svcuser"
	svcPassword = "svcpass"

	// narrowUser — the same command list, but without access to the processing key:
	// proves that "~jobs:queued" in ACL is not enough.
	narrowUser     = "narrowuser"
	narrowPassword = "narrowpass"

	aclRedisImage = "redis:8.2.9-alpine"
)

var (
	// aclCommonCommands — connection, type inspection, dedup bookkeeping keys, transactions.
	// client|setname is required: go-redis performs CLIENT SETNAME when initializing each pool
	// connection (Options.ClientName = version.ProductName in redis/client_factory.go),
	// otherwise connect/Ping already fails.
	// client|setinfo is not required: go-redis sends CLIENT SETINFO LIB-NAME/LIB-VER in the connect
	// pipeline and ignores a Redis error there, so it is not part of the minimal set.
	// get — reading the DLQ hint (dlq:hint:<id>) in the poll API.
	aclCommonCommands = []string{
		"ping", "info", "type", "exists", "del", "set", "get",
		"multi", "exec", "watch", "unwatch", "discard",
		"client|setname",
	}

	// aclListCommands — commands for the list queue (processing list + attempts hash + stale-claim).
	// hset — the processing entry timestamp (<queue>:processing:since).
	aclListCommands = append([]string{
		"lpush", "blmove", "lmove", "lrem", "llen", "lrange", "lset",
		"hget", "hincrby", "hdel", "hset", // attempts counters and the processing mark
		// setnx — a safety net: the stale-claim lock is taken via `SetNX`, and go-redis sends it as
		// `SET … NX` (covered by `+set`), so in practice the permission is not required — see the comment on
		// TestACLLeastPrivilege_ListStaleClaim.
		"setnx",
	}, aclCommonCommands...)

	// aclStreamCommands — commands for the stream queue.
	// hset/hdel/hget — the "id → entry id" index for mutations by id: the stream contract
	// did not contain these commands before (the DLQ trace is written through SET/GET/DEL).
	aclStreamCommands = append([]string{
		"xadd", "xgroup", "xreadgroup", "xack", "xdel", "xclaim", "xpending", "xlen", "xrange", "setnx",
		"hset", "hdel", "hget",
	}, aclCommonCommands...)

	// aclListKeys — the main queue, processing list, delayed/deadletter + business dedup keys
	// and DLQ hints for the poll API (dlq:hint:<id>).
	aclListKeys = []string{"jobs:*", "business:processed:*", "dlq:hint:*"}

	// aclStreamKeys — namespace streams + stream adapter bookkeeping keys, dedup and DLQ hints.
	aclStreamKeys = []string{"*:streams:*", "business:processed:*", "queue:transfer:*", "dlq:hint:*"}
)

// leastPrivilegeEnv — an environment with Redis where the default user is disabled and named users
// have exactly the permissions listed in the contract.
type leastPrivilegeEnv struct {
	Host string
	Port string
}

// aclUserRule builds the user ACL rules: no extra permissions (-@all),
// only the explicit list of keys and commands.
func aclUserRule(username, password string, keyPatterns, commands []string) []string {
	args := []string{"--user", username, "on", ">" + password, "resetkeys", "resetchannels", "-@all"}

	for _, pattern := range keyPatterns {
		args = append(args, "~"+pattern)
	}

	for _, command := range commands {
		args = append(args, "+"+command)
	}

	return args
}

// newLeastPrivilegeEnv starts Redis with two named users:
// svcUser (the contract) and narrowUser (without the processing key).
func newLeastPrivilegeEnv(t *testing.T, keyPatterns, commands []string) *leastPrivilegeEnv {
	t.Helper()

	ctx := context.Background()

	cmd := []string{"redis-server", "--user", "default", "off"}
	cmd = append(cmd, aclUserRule(svcUser, svcPassword, keyPatterns, commands)...)
	cmd = append(cmd, aclUserRule(narrowUser, narrowPassword, []string{"jobs:queued", "jobs:deadletter", "business:processed:*"}, commands)...)

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        aclRedisImage,
			ExposedPorts: []string{"6379/tcp"},
			Cmd:          cmd,
			WaitingFor:   wait.ForLog("Ready to accept connections"),
		},
		Started: true,
	})
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = container.Terminate(context.Background())
	})

	host, err := container.Host(ctx)
	require.NoError(t, err)

	port, err := container.MappedPort(ctx, "6379")
	require.NoError(t, err)

	return &leastPrivilegeEnv{Host: host, Port: port.Port()}
}

// newClientWithACL creates a RedisClient with the given credentials (as in production:
// REDIS_USERNAME/REDIS_PASSWORD) and runs the normal start path: Init + Bootstrap
// (PING, version, requeueProcessing).
func newClientWithACL(t *testing.T, env *leastPrivilegeEnv, username, password, queueType string) *redisclient.RedisClient {
	t.Helper()

	ctx := context.Background()

	config := testutil.NewTestConfig(t)
	config.Setup()
	config.WithQueueType(queueType)
	config.WithActions([]v1alpha1.Action{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "test-action"},
			Spec: v1alpha1.ActionSpec{
				Params: &v1alpha1.ParamsConfig{Enabled: true, Limit: 5},
			},
		},
	})

	redisCfg := testutil.DefaultRedisConfig()
	redisCfg.Host = env.Host
	redisCfg.Port = env.Port
	redisCfg.Username = username
	redisCfg.Password = conf.Secret(password)
	config.WithRedis(redisCfg)

	obsManager := observability.NewObservabilityManager(testutil.NewTestLogger(t))

	client, err := redisclient.NewRedisClient(ctx, obsManager.GetTracingService(), observability.NewMetricsManager(), testutil.NewTestLogManager(t))
	require.NoError(t, err)

	client.Init(testutil.NewTestActionProvider(config, nil))
	require.NoError(t, client.Bootstrap(ctx))

	t.Cleanup(func() {
		_ = client.Close()
	})

	return client
}

// newRawACLClient creates a "raw" go-redis client with the same credentials as the service
// (needed where data is prepared bypassing the adapter, e.g. XADD to the stream).
func newRawACLClient(t *testing.T, env *leastPrivilegeEnv, username, password string) *redis.Client {
	t.Helper()

	raw := redis.NewClient(&redis.Options{
		Addr:     net.JoinHostPort(env.Host, env.Port),
		Username: username,
		Password: password,
	})

	t.Cleanup(func() {
		_ = raw.Close()
	})

	return raw
}

// TestACLLeastPrivilege_List checks that the minimal permissions suffice for the full
// list queue work cycle: start (CheckAllQueues + requeueProcessing), enqueue/dequeue,
// Ack/Nack, returning stuck messages after a crash, business dedup, DLQ.
func TestACLLeastPrivilege_List(t *testing.T) {
	ctx := context.Background()

	env := newLeastPrivilegeEnv(t, aclListKeys, aclListCommands)
	client := newClientWithACL(t, env, svcUser, svcPassword, "list")

	testutilredis.WaitForPing(t, client, 30*time.Second)

	// Connect — the production start path (`dispatcher.go`): PING + INFO (Redis version).
	require.NoError(t, client.Connect(ctx))

	// Service start: CheckAllQueues (TYPE/EXISTS) and requeueProcessing (LMOVE).
	require.NoError(t, client.CheckAllQueues())

	// Returning stuck messages after a crash (on a clean queue the order is deterministic):
	// BLMOVE leaves the task in the processing list, a normal start of a new process
	// (new client + Bootstrap) returns it to the queue via LMOVE.
	taskJSON := []byte(integrationTaskJSON)
	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", taskJSON))

	hungMsg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, hungMsg)
	require.Equal(t, taskJSON, hungMsg.Data)

	restarted := newClientWithACL(t, env, svcUser, svcPassword, "list")

	requeuedMsg, err := restarted.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, requeuedMsg, "a stuck task must return to the queue after restart")
	assert.Equal(t, taskJSON, requeuedMsg.Data)

	require.NoError(t, requeuedMsg.AckFunc())

	// Enqueue -> Dequeue -> Ack: LPUSH, BLMOVE (to the processing list), LREM.
	testutilredis.AssertQueueRoundTrip(t, ctx, client, []byte(integrationTaskJSON))

	// Nack: LMOVE from the processing list back to the queue tail.
	assertNack(t, client, false)

	// Business dedup: EXISTS/SET on business:processed:*.
	assertBusinessDedup(t, client)

	// DLQ: LPUSH to deadletter + WATCH/MULTI/EXEC (DLQ processing).
	assertDLQ(t, client)

	// Full DLQ pass: any new command must be in the contract
	assertDLQProcessing(t, ctx, client)

	// DLQ hints: SET/GET/DEL dlq:hint:<id> — the channel the poll API uses to return the failure reason.
	assertDLQHint(t, ctx, client)

	// Delay -> main: LPUSH/LMove/LRange/LLen on jobs:delayed:<action>.
	// Own (not shared) scenario: the shared helper requires an empty main queue,
	// while here only the permission contract is checked, so the asserts tolerate any state.
	for i := 0; i < 2; i++ {
		require.NoError(t, client.Enqueue(ctx, redisclient.DelayJobs, "test-action", []byte(integrationTaskJSON)))
	}

	movedAll, err := client.MoveAllMessagesTransactional(ctx, redisclient.DelayJobs, redisclient.QueueJobs, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int64(2), movedAll)

	delayLen, err := client.GetQueueLength(ctx, redisclient.DelayJobs, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)

	// LRANGE over the main queue (viewing messages in the UI/API).
	messages, err := client.GetQueueMessages(ctx, redisclient.QueueJobs, "", contracts.QueueMessagesLimitDefault, "")
	require.NoError(t, err)
	assert.NotEmpty(t, messages.Messages)
}

// TestACLLeastPrivilege_ListStaleClaim checks stale-claim in list under the least-privilege credential.
//
// The contract must contain HSET (the processing entry timestamp `<queue>:processing:since`),
// HINCRBY/HDEL (attempts and mark cleanup), DEL (lock release) and `~jobs:*` for the bookkeeping keys
// `<queue>:processing:since` / `<queue>:processing:lock:<id>`. A separate `+setnx` is not needed: the lock
// is taken via `SetNX`, which go-redis sends as `SET … NX` (covered by `+set`).
//
// Without `+hset` the service silently loses the timestamp (the error is only logged), so the "stuck"
// state is prepared by the same least-privilege user: if the permission fails, the seed fails first.
func TestACLLeastPrivilege_ListStaleClaim(t *testing.T) {
	ctx := context.Background()

	env := newLeastPrivilegeEnv(t, aclListKeys, aclListCommands)
	client := newClientWithACL(t, env, svcUser, svcPassword, "list")
	raw := newRawACLClient(t, env, svcUser, svcPassword)

	testutilredis.WaitForPing(t, client, 30*time.Second)
	require.NoError(t, client.Connect(ctx))

	// The bookkeeping key names are as in `redis/queue_list.go` (queue = `jobs:queued`).
	processingKey := "jobs:queued:processing"
	sinceKey := processingKey + ":since"

	taskJSON := []byte(integrationTaskJSON)

	// The "stuck" state is prepared by the same least-privilege user: if `+hset` is missing
	// or `~jobs:*` does not cover the bookkeeping key, the failure happens right here.
	require.NoError(t, raw.LPush(ctx, processingKey, string(taskJSON)).Err())
	require.NoError(t, raw.HSet(ctx, sinceKey, string(taskJSON), time.Now().Add(-time.Hour).UnixMilli()).Err())

	t.Cleanup(func() {
		_ = raw.Del(context.Background(), processingKey, sinceKey).Err()
	})

	// The record age exceeds the idle timeout; long-polling is short so the test does not wait 20 s.
	oldTTL, oldPolling := conf.Config.Redis.StaleIdleTimeout, conf.Config.Redis.LongPolling

	conf.Config.Redis.StaleIdleTimeout = time.Minute
	conf.Config.Redis.LongPolling = 200 * time.Millisecond

	t.Cleanup(func() {
		conf.Config.Redis.StaleIdleTimeout, conf.Config.Redis.LongPolling = oldTTL, oldPolling
	})

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.NoError(t, err)
	require.NotNil(t, msg, "a stuck message must return to the worker (HSET mark, SET NX lock, HINCRBY)")
	require.NotNil(t, msg.Metadata)
	assert.Equal(t, 1, msg.Metadata.Attempts, "the attempt is incremented on claim (HINCRBY)")

	// The lock is released after delivery (DEL), the attempts counter is written (HINCRBY) — both keys are under `~jobs:*`.
	lockExists, err := raw.Exists(ctx, processingKey+":lock:"+msg.ID).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), lockExists, "the stale-claim lock must be released after delivery")

	attempts, err := raw.HGet(ctx, "jobs:queued:attempts", msg.ID).Int()
	require.NoError(t, err)
	assert.Equal(t, 1, attempts)

	// Full acknowledgement cycle: Ack cleans the processing list (LREM) and the timestamp (HDEL).
	require.NoError(t, msg.AckFunc())

	remaining, err := raw.LLen(ctx, processingKey).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(0), remaining)

	_, err = raw.HGet(ctx, sinceKey, string(taskJSON)).Result()
	assert.ErrorIs(t, err, redis.Nil, "Ack must clean the processing timestamp")
}

// TestACLLeastPrivilege_ListNarrowKeys checks the reverse side of the contract: without access
// to the processing key ("~jobs:queued" instead of "~jobs:*") Dequeue fails with NOPERM.
func TestACLLeastPrivilege_ListNarrowKeys(t *testing.T) {
	ctx := context.Background()

	env := newLeastPrivilegeEnv(t, aclListKeys, aclListCommands)
	client := newClientWithACL(t, env, narrowUser, narrowPassword, "list")

	testutilredis.WaitForPing(t, client, 30*time.Second)

	require.NoError(t, client.Enqueue(ctx, redisclient.QueueJobs, "", []byte(integrationTaskJSON)))

	msg, err := client.Dequeue(ctx, redisclient.QueueJobs)
	require.Error(t, err, "Dequeue must not succeed without permissions on the processing key")
	assert.Nil(t, msg)
	assert.Contains(t, strings.ToUpper(err.Error()), "NOPERM")
}

// TestACLLeastPrivilege_Stream checks the contract for the stream queue: start (Connect: PING+INFO,
// CheckAllQueues), XADD/XGROUP/XREADGROUP, Ack (XACK/XDEL), Nack (re-delivery with _attempts+1),
// attempts→DLQ (SETNX lock queue:transfer:*), business dedup, delay→main, DLQ hints.
func TestACLLeastPrivilege_Stream(t *testing.T) {
	ctx := context.Background()

	env := newLeastPrivilegeEnv(t, aclStreamKeys, aclStreamCommands)
	client := newClientWithACL(t, env, svcUser, svcPassword, "stream")

	testutilredis.WaitForPing(t, client, 30*time.Second)

	// Connect — the production start path (`dispatcher.go`): PING + INFO (Redis version).
	require.NoError(t, client.Connect(ctx))

	require.NoError(t, client.CheckAllQueues())

	// attempts -> DLQ (on a clean stream): XADD, XREADGROUP, SETNX lock queue:transfer:*, XDEL.
	assertAttemptsToDLQ(t, client, newRawACLClient(t, env, svcUser, svcPassword))

	// Enqueue -> Dequeue -> Ack: XADD/XGROUP/XREADGROUP, XACK/XDEL.
	testutilredis.AssertQueueRoundTrip(t, ctx, client, []byte(integrationTaskJSON))

	// stream: Nack re-delivers the message with _attempts + 1.
	assertNack(t, client, true)

	// Business dedup: EXISTS/SET on business:processed:*.
	assertBusinessDedup(t, client)

	// Delay -> main for stream (namespace:streams:delayed:<action>): XADD/XGROUP/XREADGROUP,
	// XDEL, XLEN, XRANGE. Own scenario — no assumptions about the main queue size.
	for i := 0; i < 2; i++ {
		require.NoError(t, client.Enqueue(ctx, redisclient.DelayJobs, "test-action", []byte(integrationTaskJSON)))
	}

	movedAll, err := client.MoveAllMessagesTransactional(ctx, redisclient.DelayJobs, redisclient.QueueJobs, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int64(2), movedAll)

	delayLen, err := client.GetQueueLength(ctx, redisclient.DelayJobs, "test-action")
	require.NoError(t, err)
	assert.Equal(t, int64(0), delayLen)

	// XRANGE over the main queue.
	messages, err := client.GetQueueMessages(ctx, redisclient.QueueJobs, "", contracts.QueueMessagesLimitDefault, "")
	require.NoError(t, err)
	assert.NotEmpty(t, messages.Messages)

	// Full DLQ pass: any new command must be in the contract
	assertDLQProcessing(t, ctx, client)

	// DLQ hints in stream mode: the same fixed prefix, the same command set.
	assertDLQHint(t, ctx, client)
}

// TestACLLeastPrivilege_HintsDeniedWithoutPattern checks the reverse side of the hints contract:
// without the ~dlq:hint:* pattern writing a hint fails with NOPERM, and reading degrades to "no hint" —
// exactly the degradation visible in production only via kretto_dlq_hint_errors_total{op}.
func TestACLLeastPrivilege_HintsDeniedWithoutPattern(t *testing.T) {
	ctx := context.Background()

	env := newLeastPrivilegeEnv(t, aclListKeys, aclListCommands)
	client := newClientWithACL(t, env, narrowUser, narrowPassword, "list")

	testutilredis.WaitForPing(t, client, 30*time.Second)

	err := client.SetDLQHint(ctx, aclProbeHint())
	require.Error(t, err, "writing a hint without ~dlq:hint:* must fail")
	assert.Contains(t, strings.ToUpper(err.Error()), "NOPERM")

	_, ok := client.GetDLQHint(ctx, aclProbeID)
	assert.False(t, ok, "reading without permissions degrades to \"no hint\", not to an error")
}

// aclProbeID — the task id for checking DLQ hint permissions (a valid DNS-1123 label).
const aclProbeID = "acl-hint-probe"

// aclProbeHint — the DLQ hint for checking permissions.
func aclProbeHint() contracts.DLQHint {
	return contracts.DLQHint{
		ID:     aclProbeID,
		Action: "test-action",
		Reason: contracts.DeadLetterReasonActionDisabled,
	}
}

// assertDLQProcessing checks the full DLQ pass under minimal permissions: a record with a valid
// task returns to the main queue, and a record with a stale reason is rewritten in place.
// The contract commands must cover the whole pass.
//
// This is a contract guard: any new Redis command in the DLQ pass must appear in
// aclListCommands/aclStreamCommands, otherwise it shows up as NOPERM in production
// (XREVRANGE prevented the stream pod from becoming Ready; LSET is needed by the list pass to rewrite the reason).
func assertDLQProcessing(t *testing.T, ctx context.Context, client *redisclient.RedisClient) {
	t.Helper()

	// A valid task: the "DLQ → main" path (LRANGE/LREM/LPUSH, for stream — XRANGE/XDEL)
	_, err := client.EnqueueToDeadLetter(ctx, integrationTaskJSON, contracts.ErrUndefinedTypeTask)
	require.NoError(t, err, "putting into the DLQ requires queue permissions")

	// Repeat of the same id: the DLQ dedup path (by-id + SET NX PX lock + GET/DEL — also in ACL)
	added, err := client.EnqueueToDeadLetter(ctx, integrationTaskJSON, contracts.ErrUndefinedTypeTask)
	require.NoError(t, err, "DLQ dedup must fit the minimal ACL contract")
	assert.False(t, added, "repeating the same task.id does not add a second DLQ record")

	// An invalid task with a STALE reason (the record says cronjob_concurrency_blocked, while validation
	// gives undefined_type_task): the rewrite path — LSET for list, XADD for stream
	staleTask := `{"id":"acl-stale-1","type":"no-such-action","user_id":"svcuser"}`
	_, err = client.EnqueueToDeadLetter(ctx, staleTask, contracts.ErrCronJobConcurrencyBlocked)
	require.NoError(t, err)

	processed, moved, err := client.ProcessDeadLetterQueueTransactional(ctx)
	require.NoError(t, err, "the DLQ pass must fit into the minimal ACL contract")
	assert.GreaterOrEqual(t, processed, 1)
	assert.GreaterOrEqual(t, moved, 1, "a valid record must return to the main queue")
}

// assertDLQHint checks the live SET → GET → DEL cycle on the dlq:hint:<id> key: the poll API
// returns the failure reason through it instead of 404, and it also requires +set, +get, +del and the ~dlq:hint:* pattern.
func assertDLQHint(t *testing.T, ctx context.Context, client *redisclient.RedisClient) {
	t.Helper()

	require.NoError(t, client.SetDLQHint(ctx, aclProbeHint()), "writing a hint requires +set and ~dlq:hint:*")

	hint, ok := client.GetDLQHint(ctx, aclProbeID)
	require.True(t, ok, "reading a hint requires +get and ~dlq:hint:*")
	assert.Equal(t, contracts.DeadLetterReasonActionDisabled, hint.Reason)

	require.NoError(t, client.ClearDLQHint(ctx, aclProbeID), "dropping a hint requires +del")

	_, ok = client.GetDLQHint(ctx, aclProbeID)
	assert.False(t, ok, "after dropping the hint the poll API must not find it")
}
