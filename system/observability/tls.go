package observability

import (
	"context"
	"crypto/tls"
	"fmt"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/tlsconfig"
	"github.com/kretto-io/kretto/system/tlsconfig/hotreload"
)

const otlpTLSComponentName = "otlp_tls"

// otlpTLSState is the TLS state of the OTLP exporter
type otlpTLSState struct {
	Config *tls.Config

	source *hotreload.Source
}

// newOTLPTLSState builds the TLS state of the OTLP exporter
func newOTLPTLSState(protocol TracingProtocol) (*otlpTLSState, error) {
	if protocol != ProtocolGRPC && protocol != ProtocolHTTP {
		return nil, nil
	}

	if conf.Config.Tracing.Insecure {
		return nil, nil
	}

	certFile := conf.Config.Tracing.ClientCertificateFile
	keyFile := string(conf.Config.Tracing.ClientKeyFile)

	material, err := tlsconfig.LoadFromFiles(conf.Config.Tracing.CertificateFile, certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to build OTLP TLS config: %w", err)
	}

	state := &otlpTLSState{Config: tlsconfig.New(tlsconfig.Options{}, material)}

	state.source = hotreload.NewSource(material, hotreload.Options{
		Name:      "OTLP TLS",
		Component: otlpTLSComponentName,
		CAFile:    conf.Config.Tracing.CertificateFile,
		CertFile:  certFile,
		KeyFile:   keyFile,
		Interval:  conf.Config.TLSReloadInterval,
	})

	if state.source == nil {
		return state, nil
	}

	state.Config = state.source.TLSConfig(tlsconfig.Options{})

	return state, nil
}

// runReloader re-reads the client certificate when the files change
func (s *otlpTLSState) runReloader(ctx context.Context, logger log.Logger) {
	if s == nil || s.source == nil {
		return
	}

	s.source.Run(ctx, logger)
}
