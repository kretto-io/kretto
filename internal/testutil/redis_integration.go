//go:build integration

package testutil

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// RedisContainerEnv is an environment with one real Redis (testcontainers).
type RedisContainerEnv struct {
	Host string
	Port string
}

// NewRedisContainerEnv starts a single Redis container and returns host/port. The test itself
// configures Redis (through TestConfig.WithRedis).
func NewRedisContainerEnv(t *testing.T) *RedisContainerEnv {
	t.Helper()

	ctx := context.Background()

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:8.2.9-alpine",
			ExposedPorts: []string{"6379/tcp"},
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

	return &RedisContainerEnv{Host: host, Port: port.Port()}
}

// Addr returns the Redis address as host:port.
func (e *RedisContainerEnv) Addr() string {
	return net.JoinHostPort(e.Host, e.Port)
}

// RedisTLSContainerEnv is an environment with a single TLS-enabled Redis.
type RedisTLSContainerEnv struct {
	Host   string
	Port   string
	CAFile string // path to ca.crt on the host
}

// NewRedisTLSContainerEnv starts a TLS-enabled Redis (tls-port 6379, tls-auth-clients no) and
// returns host/port plus the CA file path on the host. The server certificate is signed by a
// generated CA and carries the IP SAN 127.0.0.1.
func NewRedisTLSContainerEnv(t *testing.T) *RedisTLSContainerEnv {
	t.Helper()

	ctx := context.Background()

	certDir := t.TempDir()

	caCertPEM, caKeyPEM := GenerateCACertificate()
	serverCertPEM, serverKeyPEM := GenerateServerCertificateWithCA(caCertPEM, caKeyPEM, "localhost")

	caFile := filepath.Join(certDir, "ca.crt")
	serverCertFile := filepath.Join(certDir, "redis.crt")
	serverKeyFile := filepath.Join(certDir, "redis.key")

	require.NoError(t, os.WriteFile(caFile, caCertPEM, 0o600))
	require.NoError(t, os.WriteFile(serverCertFile, serverCertPEM, 0o600))
	require.NoError(t, os.WriteFile(serverKeyFile, serverKeyPEM, 0o600))

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:8.2.9-alpine",
			ExposedPorts: []string{"6379/tcp"},
			Cmd: []string{
				"redis-server",
				"--port", "0",
				"--tls-port", "6379",
				"--tls-cert-file", "/certs/redis.crt",
				"--tls-key-file", "/certs/redis.key",
				"--tls-ca-cert-file", "/certs/ca.crt",
				"--tls-auth-clients", "no",
			},
			Files: []testcontainers.ContainerFile{
				{HostFilePath: caFile, ContainerFilePath: "/certs/ca.crt", FileMode: 0o644},
				{HostFilePath: serverCertFile, ContainerFilePath: "/certs/redis.crt", FileMode: 0o644},
				{HostFilePath: serverKeyFile, ContainerFilePath: "/certs/redis.key", FileMode: 0o644},
			},
			WaitingFor: wait.ForLog("Ready to accept connections"),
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

	return &RedisTLSContainerEnv{Host: host, Port: port.Port(), CAFile: caFile}
}

// Addr returns the Redis address (tls-port) as host:port.
func (e *RedisTLSContainerEnv) Addr() string {
	return net.JoinHostPort(e.Host, e.Port)
}

// RedisACLContainerEnv is an environment with a single Redis requiring data-plane ACLs: the
// default user is disabled and a named user is created (username + password).
type RedisACLContainerEnv struct {
	Host     string
	Port     string
	Username string
	Password string
}

// The named ACL user credentials (the same as in the container start commands).
const (
	redisACLUser     = "appuser"
	redisACLPassword = "apppass"
)

// NewRedisACLContainerEnv starts Redis with ACLs (user default off plus a named user) and
// returns host/port and the credentials for data-plane authentication. Since the default user is
// disabled, only the right username+password pair connects: that is what checks the Username
// passthrough into the client.
func NewRedisACLContainerEnv(t *testing.T) *RedisACLContainerEnv {
	t.Helper()

	ctx := context.Background()

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "redis:8.2.9-alpine",
			ExposedPorts: []string{"6379/tcp"},
			Cmd: []string{
				"redis-server",
				"--user", "default", "off",
				"--user", redisACLUser, "on", ">" + redisACLPassword, "~*", "+@all",
			},
			WaitingFor: wait.ForLog("Ready to accept connections"),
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

	return &RedisACLContainerEnv{
		Host:     host,
		Port:     port.Port(),
		Username: redisACLUser,
		Password: redisACLPassword,
	}
}

// Addr returns the Redis address as host:port.
func (e *RedisACLContainerEnv) Addr() string {
	return net.JoinHostPort(e.Host, e.Port)
}
