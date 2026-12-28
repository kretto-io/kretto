package conf

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// maxBasePathLen is the base path length limit
	maxBasePathLen = 255

	// allowedBasePathRunes are the characters allowed in the base path segments
	allowedBasePathRunes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"
)

// getEnvBool returns boolean from env or default with error handling
func getEnvBool(key string, defaultValue bool) (bool, error) {
	if value, exists := os.LookupEnv(key); exists {
		boolValue, err := strconv.ParseBool(value)
		if err != nil {
			return defaultValue, fmt.Errorf("invalid boolean value for %s: %s", key, value)
		}

		return boolValue, nil
	}

	return defaultValue, nil
}

// getEnvString returns string from env or default with error handling
func getEnvString(key, defaultValue string) (string, error) {
	if value, exists := os.LookupEnv(key); exists {
		return strings.TrimSpace(value), nil
	}

	return defaultValue, nil
}

// getEnvInt returns int from env or default with error handling
func getEnvInt(key string, defaultValue int) (int, error) {
	if value, exists := os.LookupEnv(key); exists {
		intValue, err := strconv.Atoi(value)
		if err != nil {
			return defaultValue, fmt.Errorf("invalid integer value for %s: %s", key, value)
		}

		return intValue, nil
	}

	return defaultValue, nil
}

// getEnvInt32 returns int32 from env or default with error handling
func getEnvInt32(key string, defaultValue int32) (int32, error) {
	if value, exists := os.LookupEnv(key); exists {
		intValue, err := strconv.ParseInt(value, 10, 32)
		if err != nil {
			return defaultValue, fmt.Errorf("invalid integer value for %s: %s", key, value)
		}

		return int32(intValue), nil
	}

	return defaultValue, nil
}

// getEnvDuration returns duration from env or default with error handling
func getEnvDuration(key string, defaultValue time.Duration) (time.Duration, error) {
	if value, exists := os.LookupEnv(key); exists {
		durationValue, err := time.ParseDuration(value)
		if err != nil {
			return defaultValue, fmt.Errorf("invalid duration value for %s: %s", key, value)
		}

		return durationValue, nil
	}

	return defaultValue, nil
}

// getEnvFloat64 returns float64 from env or default with error handling
func getEnvFloat64(key string, defaultValue float64) (float64, error) {
	if value, exists := os.LookupEnv(key); exists {
		floatValue, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return defaultValue, fmt.Errorf("invalid float value for %s: %s", key, value)
		}

		return floatValue, nil
	}

	return defaultValue, nil
}

// getEnvSecretMapWithError returns SecretsMap from env or default with error handling
func getEnvSecretMap(key string, defaultValue SecretsMap) (SecretsMap, error) {
	if value, exists := os.LookupEnv(key); exists && value != "" {
		headers := newSecretMap()
		if err := headers.ParseHeaders(value); err != nil {
			return defaultValue, fmt.Errorf("invalid secret map value for %s: %w", key, err)
		}

		return headers, nil
	}

	return defaultValue, nil
}

// IsDirectory checks if the given path is a directory
func IsDirectory(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}

	return info.IsDir()
}

// MarshalYAML implements custom YAML marshaling for Secret to mask sensitive data
func (s Secret) MarshalYAML() (interface{}, error) {
	if s == "" {
		return "", nil
	}

	return "***MASKED***", nil
}

// MarshalJSON implements custom JSON marshaling for Secret to mask sensitive data
func (s Secret) MarshalJSON() ([]byte, error) {
	if s == "" {
		return []byte(`""`), nil
	}

	return []byte(`"***MASKED***"`), nil
}

func (s secretValue) Set(value string) error {
	*s.secret = Secret(value)

	return nil
}

func (s secretValue) String() string {
	if s.secret == nil || *s.secret == "" {
		return ""
	}

	return "***MASKED***"
}

func newSecretMap() SecretsMap {
	return make(SecretsMap)
}

// MarshalYAML implements custom YAML marshaling for SecretsMap to mask sensitive data
func (s SecretsMap) MarshalYAML() (interface{}, error) {
	result := make(map[string]string)
	for k := range s {
		result[k] = "***MASKED***"
	}

	return result, nil
}

// MarshalJSON implements custom JSON marshaling for SecretsMap to mask sensitive data
func (s SecretsMap) MarshalJSON() ([]byte, error) {
	result := make(map[string]string, len(s))
	for k := range s {
		result[k] = "***MASKED***"
	}

	return json.Marshal(result)
}

// String returns a masked representation of the secrets map
func (s SecretsMap) String() string {
	if len(s) == 0 {
		return ""
	}

	return "***MASKED***"
}

// ParseHeaders parses a string in format "key1=value1,key2=value2" into the SecretsMap.
func (s *SecretsMap) ParseHeaders(headersStr string) error {
	if headersStr == "" {
		return nil
	}

	if *s == nil {
		*s = make(SecretsMap)
	}

	parts := strings.Split(headersStr, ",")
	for _, part := range parts {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			return fmt.Errorf("invalid header format: %s", part)
		}

		key := strings.TrimSpace(kv[0])
		value := strings.TrimSpace(kv[1])

		if key != "" {
			(*s)[key] = Secret(value)
		}
	}

	return nil
}

// ToMap converts SecretsMap to a regular map[string]string for use in SDKs.
func (s SecretsMap) ToMap() map[string]string {
	result := make(map[string]string, len(s))
	for k, v := range s {
		result[k] = string(v)
	}

	return result
}

// Set implements the flag.Value interface for int32Value.
// It parses a string into an int32 and sets the value.
func (i *Int32Value) Set(s string) error {
	v, err := strconv.ParseInt(s, 0, 32)
	if err != nil {
		return err
	}

	*i = Int32Value(v)
	return nil
}

// String implements the flag.Value interface for int32Value.
// It returns the string representation of the int32 value.
func (i *Int32Value) String() string {
	return strconv.FormatInt(int64(*i), 10)
}

// Int32ToInt32Value converts an int32 to int32Value.
// This is useful when you need to create an int32Value from an int32 literal or variable.
func Int32ToInt32Value(v int32) Int32Value {
	return Int32Value(v)
}

// validHashTag checks that the queue prefix is a valid Redis hash tag "{tag}" (a non-empty tag
// without nested braces)
func validHashTag(prefix string) bool {
	if len(prefix) < 3 {
		return false
	}

	if prefix[0] != '{' || prefix[len(prefix)-1] != '}' {
		return false
	}

	tag := prefix[1 : len(prefix)-1]

	return tag != "" && !strings.ContainsAny(tag, "{}")
}

// validateRedisPoolConfig checks the Redis pool/timeouts/retry and fills in the defaults
func validateRedisPoolConfig(cfg *RedisConfiguration) error {
	for _, v := range []struct {
		name string
		val  int
	}{
		{"redis-pool-size", cfg.PoolSize},
		{"redis-min-idle-conns", cfg.MinIdleConns},
		{"redis-max-idle-conns", cfg.MaxIdleConns},
		{"redis-max-retries", cfg.MaxRetries},
	} {
		if v.val < 0 {
			return fmt.Errorf("%s must not be negative, got %d", v.name, v.val)
		}
	}

	for _, v := range []struct {
		name string
		val  time.Duration
	}{
		{"redis-pool-timeout", cfg.PoolTimeout},
		{"redis-dial-timeout", cfg.DialTimeout},
		{"redis-read-timeout", cfg.ReadTimeout},
		{"redis-write-timeout", cfg.WriteTimeout},
	} {
		if v.val < 0 {
			return fmt.Errorf("%s must not be negative, got %s", v.name, v.val)
		}
	}

	if cfg.MinIdleConns <= 0 {
		cfg.MinIdleConns = defaultRedisMinIdleConns
	}

	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = defaultRedisDialTimeout
	}

	if cfg.MaxIdleConns > 0 && cfg.MinIdleConns > cfg.MaxIdleConns {
		return fmt.Errorf("redis-min-idle-conns (%d) must not exceed redis-max-idle-conns (%d)", cfg.MinIdleConns, cfg.MaxIdleConns)
	}

	if cfg.PoolSize > 0 && cfg.MinIdleConns > cfg.PoolSize {
		return fmt.Errorf("redis-min-idle-conns (%d) must not exceed redis-pool-size (%d)", cfg.MinIdleConns, cfg.PoolSize)
	}

	return nil
}

// ValidBasePath checks that the base path can be safely embedded into HTML and JavaScript. Used
// to validate WEB_BASE_PATH and to check an untrusted header
// X-Forwarded-Prefix.
func ValidBasePath(p string) bool {
	if p == "" || len(p) > maxBasePathLen {
		return false
	}

	if p == "/" {
		return true
	}

	if !strings.HasPrefix(p, "/") {
		return false
	}

	for _, segment := range strings.Split(strings.Trim(p, "/"), "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}

		for _, r := range segment {
			if !strings.ContainsRune(allowedBasePathRunes, r) {
				return false
			}
		}
	}

	return true
}

// readSecretValues reads a file of key=value pairs
func readSecretValues(path string) (SecretsMap, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	parts := make([]string, 0, len(lines))

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		parts = append(parts, line)
	}

	if len(parts) == 0 {
		return nil, fmt.Errorf("no values found")
	}

	values := newSecretMap()
	if err := values.ParseHeaders(strings.Join(parts, ",")); err != nil {
		return nil, err
	}

	if len(values) == 0 {
		return nil, fmt.Errorf("no values found")
	}

	return values, nil
}
