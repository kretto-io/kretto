package ratelimit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testConfig — a minimal configuration with a trusted network: only then the
// per-IP mechanics work (bucket, pair and IP windows), see TestNewLoginLimiterDefaults
func testConfig() Config {
	return Config{
		Mode:              ModeEnforce,
		LoginRPS:          1,
		LoginBurst:        2,
		Attempts:          3,
		IPAttempts:        20,
		Window:            5 * time.Minute,
		TrustedProxyCIDRs: []string{"10.244.0.0/16"},
	}
}

// TestNewLoginLimiterModes checks the modes: off disables protection (nil), log enables
// counters without blocking, an empty mode is treated as enforce.
func TestNewLoginLimiterModes(t *testing.T) {
	tests := []struct {
		name     string
		mode     string
		wantNil  bool
		wantLog  bool
		wantEnab bool
	}{
		{name: "off disables limiter", mode: ModeOff, wantNil: true},
		{name: "log counts only", mode: ModeLog, wantLog: true, wantEnab: true},
		{name: "enforce blocks", mode: ModeEnforce, wantEnab: true},
		{name: "empty mode is enforce", mode: "", wantEnab: true},
		{name: "mode is case insensitive", mode: "ENFORCE", wantEnab: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Mode = tt.mode

			limiter := NewLoginLimiter(cfg)
			if tt.wantNil {
				require.Nil(t, limiter)
				assert.False(t, limiter.Enabled())

				return
			}

			require.NotNil(t, limiter)
			assert.Equal(t, tt.wantEnab, limiter.Enabled())
			assert.Equal(t, tt.wantLog, limiter.LogOnly())
		})
	}
}

// TestNewLoginLimiterDefaults checks the defaults and that per-IP mechanics are enabled
// only with a non-empty trusted networks list (the only trust switch).
func TestNewLoginLimiterDefaults(t *testing.T) {
	t.Run("no trusted networks means no mechanisms", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce})
		require.NotNil(t, limiter)

		assert.Nil(t, limiter.pairs, "the pair window is enabled only with a trusted networks list")
		assert.Nil(t, limiter.ips, "the IP window is enabled only with a trusted networks list")
		assert.Nil(t, limiter.bucket, "the bucket is enabled only with a trusted networks list")
		assert.False(t, limiter.Enabled(), "without a networks list the application login is not protected")
	})

	t.Run("defaults are applied", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce, TrustedProxyCIDRs: []string{"10.244.0.0/16"}})
		require.NotNil(t, limiter.pairs)
		require.NotNil(t, limiter.ips)

		assert.Equal(t, DefaultAttempts, limiter.pairs.attempts)
		assert.Equal(t, DefaultIPAttempts, limiter.ips.attempts)
		assert.Equal(t, DefaultWindow, limiter.pairs.window)
	})

	t.Run("negative values fall back to defaults", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce, Attempts: -5, IPAttempts: -1, Window: -time.Minute, TrustedProxyCIDRs: []string{"10.244.0.0/16"}})
		require.NotNil(t, limiter.pairs)

		assert.Equal(t, DefaultAttempts, limiter.pairs.attempts)
		assert.Equal(t, DefaultIPAttempts, limiter.ips.attempts)
		assert.Equal(t, DefaultWindow, limiter.pairs.window)
	})

	t.Run("ip threshold is never below pair threshold", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce, Attempts: 10, IPAttempts: 3, TrustedProxyCIDRs: []string{"10.244.0.0/16"}})
		require.NotNil(t, limiter.ips)

		assert.Equal(t, 10, limiter.ips.attempts, "the IP window cannot be stricter than the pair window")
	})

	t.Run("burst defaults for the ip bucket", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce, LoginRPS: 1, TrustedProxyCIDRs: []string{"10.244.0.0/16"}})
		require.NotNil(t, limiter.bucket)

		assert.Equal(t, DefaultBurst, limiter.bucket.burst)
	})

	t.Run("levels can be disabled", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce, TrustedProxyCIDRs: []string{"10.244.0.0/16"}, DisablePairProtection: true, DisableIPProtection: true, LoginRPS: 0})

		assert.Nil(t, limiter.pairs)
		assert.Nil(t, limiter.ips)
		assert.Nil(t, limiter.bucket)
		assert.False(t, limiter.Enabled())
	})

	t.Run("ip level can be disabled separately", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce, TrustedProxyCIDRs: []string{"10.244.0.0/16"}, DisableIPProtection: true})

		assert.NotNil(t, limiter.pairs)
		assert.Nil(t, limiter.ips)
	})
}

// TestLoginLimiterClientIP checks client IP selection: without a trusted networks list the headers
// are ignored (the list is the only trust switch); with a non-empty list the rightmost address
// outside the list is taken from X-Forwarded-For, and values are normalized.
func TestLoginLimiterClientIP(t *testing.T) {
	tests := []struct {
		name        string
		trustedCIDR []string
		xff         string
		xRealIP     string
		remoteAddr  string
		want        string
	}{
		{name: "no trusted list: xff ignored", xff: "203.0.113.9, 10.0.0.1", remoteAddr: "10.1.2.3:4567", want: "10.1.2.3"},
		{name: "no trusted list: x real ip ignored", xRealIP: "203.0.113.10", remoteAddr: "10.1.2.3:4567", want: "10.1.2.3"},
		{name: "no trusted list: garbage ignored", xff: "not-an-ip", xRealIP: "also-garbage", remoteAddr: "10.1.2.3:4567", want: "10.1.2.3"},
		{name: "no trusted list: no port", remoteAddr: "10.1.2.3", want: "10.1.2.3"},

		{name: "trusted list: rightmost address outside the list", trustedCIDR: []string{"10.244.0.0/16"}, xff: "1.2.3.4, 203.0.113.9, 10.244.1.5", remoteAddr: "10.244.1.7:5000", want: "203.0.113.9"},
		{name: "trusted list: only client hop in xff", trustedCIDR: []string{"10.244.0.0/16"}, xff: "1.2.3.4, 10.244.1.5", remoteAddr: "10.244.1.7:5000", want: "1.2.3.4"},
		{name: "trusted list: garbage hops are skipped", trustedCIDR: []string{"10.244.0.0/16"}, xff: "spoof, 203.0.113.9, 10.244.1.5", remoteAddr: "10.244.1.7:5000", want: "203.0.113.9"},
		{name: "trusted list: all hops trusted falls back to peer", trustedCIDR: []string{"10.244.0.0/16"}, xff: "10.244.1.5", remoteAddr: "10.244.1.7:5000", want: "10.244.1.7"},
		{name: "trusted list: untrusted peer means headers ignored", trustedCIDR: []string{"10.244.0.0/16"}, xff: "1.2.3.4", remoteAddr: "172.16.0.9:5000", want: "172.16.0.9"},
		{name: "trusted list: x real ip only", trustedCIDR: []string{"10.244.0.0/16"}, xRealIP: "203.0.113.10", remoteAddr: "10.244.1.7:5000", want: "203.0.113.10"},
		{name: "trusted list: empty xff falls back to peer", trustedCIDR: []string{"10.244.0.0/16"}, xff: "   ", remoteAddr: "10.244.1.7:5000", want: "10.244.1.7"},
		{name: "trusted list: hostname is skipped", trustedCIDR: []string{"10.244.0.0/16"}, xff: "evil.example.com, 203.0.113.9, 10.244.1.5", remoteAddr: "10.244.1.7:5000", want: "203.0.113.9"},
		{name: "trusted list: xff with port is normalized", trustedCIDR: []string{"10.244.0.0/16"}, xff: "203.0.113.9:1234", remoteAddr: "10.244.1.7:5000", want: "203.0.113.9"},
		{name: "trusted list: bracketed ipv6 with port", trustedCIDR: []string{"10.244.0.0/16"}, xff: "[2001:db8::1]:8080", remoteAddr: "10.244.1.7:5000", want: "2001:db8::1"},
		{name: "trusted list: ipv6 xff is canonicalized", trustedCIDR: []string{"10.244.0.0/16"}, xff: "2001:0DB8::0001", remoteAddr: "10.244.1.7:5000", want: "2001:db8::1"},
		{name: "trusted list: ipv4 mapped ipv6 is canonicalized", trustedCIDR: []string{"10.244.0.0/16"}, xff: "::ffff:203.0.113.9", remoteAddr: "10.244.1.7:5000", want: "203.0.113.9"},
		{name: "trusted list: ipv6 trusted network", trustedCIDR: []string{"2001:db8::/32"}, xff: "203.0.113.9", remoteAddr: "[2001:db8::5]:5000", want: "203.0.113.9"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.TrustedProxyCIDRs = tt.trustedCIDR

			limiter := NewLoginLimiter(cfg)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			req.RemoteAddr = tt.remoteAddr

			if tt.xff != "" {
				req.Header.Set("X-Forwarded-For", tt.xff)
			}

			if tt.xRealIP != "" {
				req.Header.Set("X-Real-IP", tt.xRealIP)
			}

			assert.Equal(t, tt.want, limiter.ClientIP(req))
		})
	}
}

// TestLoginLimiterClientIPIgnoresSpoofedKeys checks a protective property: without a trusted
// networks list the headers are ignored entirely, and with a non-empty list the client "addition" on the left
// does not affect the key and does not create new bucket keys.
func TestLoginLimiterClientIPIgnoresSpoofedKeys(t *testing.T) {
	t.Run("without trusted list headers are ignored", func(t *testing.T) {
		cfg := testConfig()
		cfg.TrustedProxyCIDRs = nil

		limiter := NewLoginLimiter(cfg)
		require.Nil(t, limiter.bucket)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "10.1.2.3:4567"
		req.Header.Set("X-Forwarded-For", "203.0.113.9")

		assert.Equal(t, "10.1.2.3", limiter.ClientIP(req), "without a trusted networks list the header is not read")
	})

	t.Run("with trusted list spoofed prefix does not create keys", func(t *testing.T) {
		cfg := testConfig()

		limiter := NewLoginLimiter(cfg)
		require.NotNil(t, limiter.bucket)

		for i := 0; i < 10; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			req.RemoteAddr = "10.244.1.7:5000"
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("spoofed-%d, 203.0.113.9, 10.244.1.5", i))

			ip := limiter.ClientIP(req)
			require.Equal(t, "203.0.113.9", ip, "we take the address appended by our proxy, not client garbage")

			limiter.AllowIP(ip)
		}

		assert.Equal(t, 1, limiter.bucket.size(), "spoofing on the left does not create new keys")
	})
}

// TestLoginLimiterPairWindow checks the pair level (IP + username): window exhaustion
// rejects only that pair — the same user from another address logs in (protection from
// "locking out the admin"), and another user from the same address is not affected either.
func TestLoginLimiterPairWindow(t *testing.T) {
	cfg := testConfig()

	limiter := NewLoginLimiter(cfg)
	require.NotNil(t, limiter)

	now := time.Now()
	limiter.pairs.now = func() time.Time { return now }
	limiter.ips.now = func() time.Time { return now }

	for i := 1; i < cfg.Attempts; i++ {
		decision := limiter.Report("10.244.1.7", "Ivanov", false)
		assert.False(t, decision.Blocked, "attempt %d must not be rejected", i)
		assert.Zero(t, decision.RetryAfter)
	}

	decision := limiter.Report("10.244.1.7", "Ivanov", false)
	assert.True(t, decision.Blocked, "after %d failures the pair window is exhausted", cfg.Attempts)
	assert.Equal(t, ReasonPair, decision.Reason)
	assert.True(t, decision.Enforced)
	assert.LessOrEqual(t, decision.RetryAfter, cfg.Window)

	blocked := limiter.Blocked("10.244.1.7", "ivanov")
	assert.True(t, blocked.Blocked, "the pair key is case-insensitive on username")
	assert.Equal(t, ReasonPair, blocked.Reason)

	assert.False(t, limiter.Blocked("10.244.1.8", "Ivanov").Blocked, "the same user from another address logs in")
	assert.False(t, limiter.Blocked("10.244.1.7", "Petrov").Blocked, "another user from the same address is not affected")

	now = now.Add(cfg.Window + time.Second)
	assert.False(t, limiter.Blocked("10.244.1.7", "Ivanov").Blocked, "the window must shift")
}

// TestLoginLimiterIPLevelSpray checks the IP level: a spray (different usernames from one
// address) hits it, while without a trusted networks list the level does not exist at all.
func TestLoginLimiterIPLevelSpray(t *testing.T) {
	cfg := testConfig()
	cfg.IPAttempts = cfg.Attempts

	limiter := NewLoginLimiter(cfg)
	require.NotNil(t, limiter.ips)

	var last Decision
	for i := 1; i <= cfg.IPAttempts; i++ {
		last = limiter.Report("203.0.113.9", fmt.Sprintf("user-%d", i), false)
	}

	assert.True(t, last.Blocked, "a spray from one address must hit the IP level")
	assert.Equal(t, ReasonIP, last.Reason)
	assert.Equal(t, ReasonIP, limiter.Blocked("203.0.113.9", "any-user").Reason)

	t.Run("without trusted networks the ip level is off", func(t *testing.T) {
		cfg := testConfig()
		cfg.TrustedProxyCIDRs = nil

		limiter := NewLoginLimiter(cfg)
		require.Nil(t, limiter.ips)

		for i := 0; i < 25; i++ {
			decision := limiter.Report("203.0.113.9", fmt.Sprintf("user-%d", i), false)
			assert.False(t, decision.Blocked)
		}
	})
}

// TestLoginLimiterSuccessResetsOnlyPair checks that a successful login resets the pair window
// and does NOT reset the IP window (otherwise a success would zero the "spray" limit).
func TestLoginLimiterSuccessResetsOnlyPair(t *testing.T) {
	cfg := testConfig()

	limiter := NewLoginLimiter(cfg)
	require.NotNil(t, limiter.pairs)
	require.NotNil(t, limiter.ips)

	limiter.Report("203.0.113.9", "Ivanov", false)
	limiter.Report("203.0.113.9", "Ivanov", false)
	limiter.Report("203.0.113.9", "Ivanov", true)

	assert.Zero(t, limiter.pairs.size(), "a success resets the pair window")
	assert.Equal(t, 1, limiter.ips.size(), "the IP window is not reset by a success")
}

// TestLoginLimiterBucketRequiresTrustedNetworks checks that the per-IP token bucket works
// only with a non-empty trusted networks list (otherwise behind an ingress everyone has one RemoteAddr).
func TestLoginLimiterBucketRequiresTrustedNetworks(t *testing.T) {
	cfg := testConfig()
	cfg.TrustedProxyCIDRs = nil

	limiter := NewLoginLimiter(cfg)
	assert.Nil(t, limiter.bucket)

	for i := 0; i < cfg.LoginBurst+3; i++ {
		assert.False(t, limiter.AllowIP("203.0.113.9").Blocked)
	}

	cfg.TrustedProxyCIDRs = []string{"10.244.0.0/16"}

	limiter = NewLoginLimiter(cfg)
	require.NotNil(t, limiter.bucket)

	for i := 0; i < cfg.LoginBurst; i++ {
		require.False(t, limiter.AllowIP("203.0.113.9").Blocked)
	}

	decision := limiter.AllowIP("203.0.113.9")
	assert.True(t, decision.Blocked)
	assert.Equal(t, ReasonBucket, decision.Reason)
	assert.GreaterOrEqual(t, decision.RetryAfter, time.Second)
	assert.True(t, decision.Enforced)
}

// TestLoginLimiterLogModeDoesNotEnforce checks the dry-run mode: the counters work,
// but no rejection is returned to the client (Enforced = false).
func TestLoginLimiterLogModeDoesNotEnforce(t *testing.T) {
	cfg := testConfig()
	cfg.Mode = ModeLog

	limiter := NewLoginLimiter(cfg)
	require.NotNil(t, limiter)
	require.True(t, limiter.LogOnly())

	var last Decision
	for i := 0; i < cfg.Attempts; i++ {
		last = limiter.Report("203.0.113.9", "Ivanov", false)
	}

	assert.True(t, last.Blocked, "in log mode the counters are still counted")

	decision := limiter.Blocked("203.0.113.9", "Ivanov")
	assert.True(t, decision.Blocked)
	assert.False(t, decision.Enforced, "in log mode the request must pass through")
}

// TestLoginLimiterNilSafety checks that disabled protection requires no checks
// from the calling code.
func TestLoginLimiterNilSafety(t *testing.T) {
	var limiter *LoginLimiter

	assert.False(t, limiter.Enabled())
	assert.False(t, limiter.LogOnly())
	assert.False(t, limiter.AllowIP("203.0.113.9").Blocked)
	assert.False(t, limiter.Blocked("203.0.113.9", "Ivanov").Blocked)
	assert.False(t, limiter.Report("203.0.113.9", "Ivanov", false).Blocked)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "10.1.2.3:4567"

	assert.Equal(t, "10.1.2.3", limiter.ClientIP(req))
	assert.Empty(t, limiter.ClientIP(nil))

	assert.Nil(t, NewLoginLimiter(Config{Mode: ModeOff}), "off mode must return nil")
}

// TestLoginLimiterEnabled checks the Enabled() contract: only a limiter with at least
// one mechanism is active, and the mechanisms are enabled by the trusted networks list.
func TestLoginLimiterEnabled(t *testing.T) {
	tests := []struct {
		name string
		mode string
		want bool
	}{
		{name: "enforce is enabled", mode: ModeEnforce, want: true},
		{name: "log is enabled too", mode: ModeLog, want: true},
		{name: "empty mode is enforce", mode: "", want: true},
		{name: "off is disabled", mode: ModeOff, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Mode = tt.mode

			limiter := NewLoginLimiter(cfg)
			assert.Equal(t, tt.want, limiter.Enabled())
		})
	}

	t.Run("no trusted networks means disabled", func(t *testing.T) {
		limiter := NewLoginLimiter(Config{Mode: ModeEnforce})
		assert.False(t, limiter.Enabled())
	})

	var nilLimiter *LoginLimiter

	assert.False(t, nilLimiter.Enabled())
}

// TestLoginLimiterStoresExpireIdleKeys checks that idle keys disappear in all
// stores: expiry is handled by ttlmap, there is no separate gc() anymore — moving the clock is enough.
func TestLoginLimiterStoresExpireIdleKeys(t *testing.T) {
	cfg := testConfig()

	limiter := NewLoginLimiter(cfg)
	require.NotNil(t, limiter.bucket)

	now := time.Now()
	clock := func() time.Time { return now }

	limiter.pairs.now = clock
	limiter.ips.now = clock
	limiter.bucket.now = clock

	limiter.Report("203.0.113.9", "Ivanov", false)
	limiter.AllowIP("203.0.113.9")

	require.Equal(t, 1, limiter.pairs.size())
	require.Equal(t, 1, limiter.ips.size())
	require.Equal(t, 1, limiter.bucket.size())

	now = now.Add(defaultIdleTTL + time.Minute)

	assert.Zero(t, limiter.pairs.size())
	assert.Zero(t, limiter.ips.size())
	assert.Zero(t, limiter.bucket.size())
}

// TestLoginLimiterConcurrent checks the absence of races (run with -race).
func TestLoginLimiterConcurrent(t *testing.T) {
	cfg := testConfig()
	cfg.Attempts = 1000000
	cfg.IPAttempts = 1000000

	limiter := NewLoginLimiter(cfg)
	require.NotNil(t, limiter)

	var wg sync.WaitGroup

	for i := 0; i < 20; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < 50; j++ {
				limiter.AllowIP("203.0.113.9")
				limiter.Blocked("203.0.113.9", "Ivanov")
				limiter.Report("203.0.113.9", "Ivanov", false)
			}
		}()
	}

	wg.Wait()

	assert.NotZero(t, limiter.pairs.size())
}

// TestUserKeyIsBounded checks the username key length limit: the request body is limited
// to 1 MB, so without a limit a string of almost a megabyte could become a key, and the map
// would grow on a stream of unique "garbage" usernames. The limit is 256 bytes.
func TestUserKeyIsBounded(t *testing.T) {
	const maxKeyLen = 256

	key := userKey(strings.Repeat("a", 4096))

	assert.Equal(t, "user:"+strings.Repeat("a", maxKeyLen), key)
	assert.LessOrEqual(t, len(key), len("user:")+maxKeyLen)

	t.Run("case and spaces are still normalized", func(t *testing.T) {
		assert.Equal(t, "user:ivanov", userKey("  IvanOV "))
	})
}
