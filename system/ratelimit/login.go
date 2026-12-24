package ratelimit

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

const (
	// ModeEnforce answers 429 once the guard trips
	ModeEnforce = "enforce"
	// ModeLog counts, logs and measures the guard but lets the request through
	ModeLog = "log"
	// ModeOff disables the guard (no limiter is created)
	ModeOff = "off"

	// defaultIdleTTL is how long an idle key stays in memory
	defaultIdleTTL = 30 * time.Minute
	// storeCapacity is the emergency cap on the number of keys in the limiter stores
	storeCapacity = 65536

	// DefaultAttempts is how many failures in the window reject a pair (IP + username)
	DefaultAttempts = 5
	// DefaultIPAttempts is the per-IP window threshold
	DefaultIPAttempts = 20
	DefaultWindow     = 5 * time.Minute
	DefaultBurst      = 3

	// ReasonBucket means the client IP token bucket tripped
	ReasonBucket = "bucket"
	// ReasonPair means the failure window of the IP + username pair is exhausted
	ReasonPair = "pair"
	// ReasonIP means the failure window of the client IP is exhausted
	ReasonIP = "ip"

	maxUserKeyLen = 256
)

// Config is the login guard configuration
type Config struct {
	// Mode — enforce | log | off
	Mode string
	// LoginRPS and LoginBurst set the client IP token bucket (only with TrustProxy)
	LoginRPS   float64
	LoginBurst int
	// Attempts is the pair window threshold (IP + username), IPAttempts the per-IP one
	Attempts   int
	IPAttempts int
	// Window is the sliding window of failures (shared by both levels)
	Window time.Duration
	// DisableUsernameProtection and DisableIPProtection switch the matching level off
	DisablePairProtection bool
	DisableIPProtection   bool
	// TrustedProxyCIDRs lists the networks whose headers are trusted
	TrustedProxyCIDRs []string
}

// Decision is the outcome of a limit check
type Decision struct {
	// Blocked means the limiter wants the attempt rejected
	Blocked bool
	// Enforced means the enforce mode (in log mode the refusal is only logged and counted)
	Enforced bool
	// Reason is what tripped (ReasonBucket | ReasonPair | ReasonIP)
	Reason string
	// RetryAfter is how long to wait before the next attempt (the Retry-After header value)
	RetryAfter time.Duration
}

// LoginLimiter guards the login: a per-IP token bucket plus failure windows per username and IP
type LoginLimiter struct {
	cfg     Config
	bucket  *bucketStore
	pairs   *windowStore
	ips     *windowStore
	trusted []netip.Prefix
}

// NewLoginLimiter creates the limiter; with Mode == off it returns nil
func NewLoginLimiter(cfg Config) *LoginLimiter {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" {
		mode = ModeEnforce
	}

	if mode == ModeOff {
		return nil
	}

	cfg.Mode = mode

	if cfg.Attempts < 1 {
		cfg.Attempts = DefaultAttempts
	}

	if cfg.IPAttempts < 1 {
		cfg.IPAttempts = DefaultIPAttempts
	}

	// The per-IP window must not be stricter than the pair window
	if cfg.IPAttempts < cfg.Attempts {
		cfg.IPAttempts = cfg.Attempts
	}

	if cfg.Window <= 0 {
		cfg.Window = DefaultWindow
	}

	limiter := &LoginLimiter{cfg: cfg}

	if len(cfg.TrustedProxyCIDRs) > 0 {
		if !cfg.DisablePairProtection {
			limiter.pairs = newWindowStore(cfg.Attempts, cfg.Window, defaultIdleTTL)
		}

		if !cfg.DisableIPProtection {
			limiter.ips = newWindowStore(cfg.IPAttempts, cfg.Window, defaultIdleTTL)
		}

		if cfg.LoginRPS > 0 {
			limiter.bucket = newBucketStore(cfg.LoginRPS, cfg.LoginBurst, defaultIdleTTL)
		}
	}

	limiter.trusted = parseCIDRs(cfg.TrustedProxyCIDRs)

	return limiter
}

// Enabled reports that the guard has at least one mechanism
func (l *LoginLimiter) Enabled() bool {
	return l != nil && (l.bucket != nil || l.pairs != nil || l.ips != nil)
}

// LogOnly reports the log mode: counted and logged, never blocking
func (l *LoginLimiter) LogOnly() bool {
	return l != nil && l.cfg.Mode == ModeLog
}

// ClientIP returns the client IP: X-Forwarded-For/X-Real-IP with TrustProxy, else the peer address
func (l *LoginLimiter) ClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}

	peer := remoteIP(r.RemoteAddr)

	// The network list is the only trust switch: an empty list means the headers are ignored
	if l == nil || len(l.trusted) == 0 {
		return peer
	}

	if !l.trustedContains(peer) {
		return peer
	}

	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		if ip := l.forwardedIP(forwarded); ip != "" {
			return ip
		}
	}

	if ip := parseIP(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}

	return peer
}

func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}

	return host
}

// parseIP returns the canonical IP from a header value
func parseIP(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}

	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}

	value = strings.Trim(value, "[]")

	parsed := net.ParseIP(value)
	if parsed == nil {
		return ""
	}

	return parsed.String()
}

// forwardedIP picks the client address from X-Forwarded-For
func (l *LoginLimiter) forwardedIP(forwarded string) string {
	parts := strings.Split(forwarded, ",")

	for i := len(parts) - 1; i >= 0; i-- {
		ip := parseIP(parts[i])
		if ip == "" || l.trustedContains(ip) {
			continue
		}

		return ip
	}

	return ""
}

// AllowIP checks the per-IP token bucket
func (l *LoginLimiter) AllowIP(ip string) Decision {
	if l == nil || l.bucket == nil {
		return Decision{Enforced: l.enforce()}
	}

	allowed, retryAfter := l.bucket.allow("ip:" + ip)
	if allowed {
		return Decision{Enforced: l.enforce()}
	}

	return Decision{
		Blocked:    true,
		Enforced:   l.enforce(),
		Reason:     ReasonBucket,
		RetryAfter: retryAfter,
	}
}

// Blocked checks whether the user is blocked
func (l *LoginLimiter) Blocked(ip, username string) Decision {
	if l == nil {
		return Decision{}
	}

	if blocked, retryAfter := l.pairs.blocked(pairKey(ip, username)); blocked {
		return Decision{
			Blocked:    true,
			Enforced:   l.enforce(),
			Reason:     ReasonPair,
			RetryAfter: retryAfter,
		}
	}

	if ip == "" {
		return Decision{Enforced: l.enforce()}
	}

	if blocked, retryAfter := l.ips.blocked(ipKey(ip)); blocked {
		return Decision{
			Blocked:    true,
			Enforced:   l.enforce(),
			Reason:     ReasonIP,
			RetryAfter: retryAfter,
		}
	}

	return Decision{Enforced: l.enforce()}
}

// Report records the attempt outcome: success resets the pair window (the per-IP window is not
// reset), failure increments both the pair and the per-IP windows
func (l *LoginLimiter) Report(ip, username string, success bool) Decision {
	if l == nil {
		return Decision{}
	}

	if success {
		l.pairs.reset(pairKey(ip, username))

		return Decision{Enforced: l.enforce()}
	}

	if blocked, retryAfter := l.pairs.failed(pairKey(ip, username)); blocked {
		return Decision{
			Blocked:    true,
			Enforced:   l.enforce(),
			Reason:     ReasonPair,
			RetryAfter: retryAfter,
		}
	}

	if ip == "" {
		return Decision{Enforced: l.enforce()}
	}

	if blocked, retryAfter := l.ips.failed(ipKey(ip)); blocked {
		return Decision{
			Blocked:    true,
			Enforced:   l.enforce(),
			Reason:     ReasonIP,
			RetryAfter: retryAfter,
		}
	}

	return Decision{Enforced: l.enforce()}
}

func (l *LoginLimiter) enforce() bool {
	return l != nil && l.cfg.Mode == ModeEnforce
}

// trustedContains reports whether the address belongs to the trusted networks
func (l *LoginLimiter) trustedContains(ip string) bool {
	if l == nil || len(l.trusted) == 0 {
		return false
	}

	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}

	for _, prefix := range l.trusted {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}

func userKey(username string) string {
	username = strings.ToLower(strings.TrimSpace(username))
	if len(username) > maxUserKeyLen {
		username = username[:maxUserKeyLen]
	}

	return "user:" + username
}

func ipKey(ip string) string {
	return "ip:" + ip
}

// pairKey is the "address + account" key: a pair refusal does not lock out other addresses
func pairKey(ip, username string) string {
	return ipKey(ip) + "|" + userKey(username)
}

// parseCIDRs parses the network list; invalid entries are skipped
func parseCIDRs(values []string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(values))

	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			continue
		}

		prefixes = append(prefixes, prefix.Masked())
	}

	return prefixes
}
