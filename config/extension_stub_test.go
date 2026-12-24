//go:build !enterprise

package conf

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewExtension_IsNoop checks that the OSS build wires empty extension
// points: an extension file accidentally landing in the OSS tree would otherwise silently
// register enterprise flags and enable its validation.
//
// Route: newExtension() -> noopExtension
func TestNewExtension_IsNoop(t *testing.T) {
	impl := newExtension()

	_, ok := impl.(noopExtension)
	assert.True(t, ok, "the OSS build wired a non-empty extension: %T", impl)
}

// TestNoopExtension_DoesNotChangeConfiguration checks that the seam in OSS does nothing:
// registers no flags, reads no env, does not replace validation and does not
// declare the Redis/auth address configured by the extension.
//
// Route: configExtension.{RegisterFlags,LoadEnv,Validate,*Configured}(...) -> no effect
func TestNoopExtension_DoesNotChangeConfiguration(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	cfg := &Configuration{flagsSet: map[string]bool{}}

	configExtension.RegisterFlags(fs, cfg)
	require.NoError(t, configExtension.LoadEnv(cfg))
	require.NoError(t, configExtension.Validate(cfg))

	assert.Nil(t, fs.Lookup("redis-mode"), "the OSS build registered an extension flag")
	assert.False(t, configExtension.RedisEndpointConfigured(cfg), "the Redis address is declared configured without the extension")
	assert.False(t, configExtension.QueueRequiresHashTag(), "the topology required a hash tag without the extension")
	assert.False(t, configExtension.AuthConfigured(webServerConfiguration{}), "auth is declared configured without the extension")
}
