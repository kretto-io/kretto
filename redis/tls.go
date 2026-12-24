package redisclient

import (
	"context"
	"crypto/tls"
	"fmt"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/tlsconfig"
	"github.com/kretto-io/kretto/system/tlsconfig/hotreload"
)

// redisTLSState is the Redis TLS state: the connection config and the hot rotation source
type redisTLSState struct {
	Config *tls.Config

	source *hotreload.Source
}

// redisTLSConfigured reports whether any Redis TLS parameter is set
func redisTLSConfigured(cfg conf.RedisConfiguration) bool {
	return cfg.TLSCAFile != "" || cfg.TLSCertFile != "" || cfg.TLSKeyFile != "" || cfg.TLSInsecureSkipVerify
}

// newRedisTLSState builds the Redis TLS config and, for mTLS, the source that rotates the
// client certificate without a restart
func newRedisTLSState(cfg conf.RedisConfiguration) (*redisTLSState, error) {
	if !redisTLSConfigured(cfg) {
		return nil, nil
	}

	material, err := tlsconfig.LoadFromFiles(cfg.TLSCAFile, cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to build Redis TLS config: %w", err)
	}

	opts := tlsconfig.Options{
		ServerName:         cfg.TLSServerName,
		InsecureSkipVerify: cfg.TLSInsecureSkipVerify,
	}

	state := &redisTLSState{Config: tlsconfig.New(opts, material)}

	if cfg.TLSInsecureSkipVerify && material.Certificate == nil {
		return state, nil
	}

	state.source = hotreload.NewSource(material, hotreload.Options{
		Name:      "Redis TLS",
		Component: redisComponentName,
		CAFile:    cfg.TLSCAFile,
		CertFile:  cfg.TLSCertFile,
		KeyFile:   cfg.TLSKeyFile,
		Interval:  conf.Config.TLSReloadInterval,
	})

	if state.source == nil {
		return state, nil
	}

	state.Config = state.source.TLSConfig(opts)

	return state, nil
}

// runReloader re-reads the material (CA and client certificate) when the files change
func (s *redisTLSState) runReloader(ctx context.Context, logger log.Logger) {
	if s == nil || s.source == nil {
		return
	}

	s.source.Run(ctx, logger)
}

// WithTLSConfig hands a ready TLS config to the factory
func WithTLSConfig(tlsConfig *tls.Config) ClientOption {
	return func(s *clientSettings) {
		if tlsConfig != nil {
			s.tlsConfig = tlsConfig
		}
	}
}
