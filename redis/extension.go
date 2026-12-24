package redisclient

import (
	"github.com/redis/go-redis/v9"

	conf "github.com/kretto-io/kretto/config"
)

// extension is the set of Redis seam extension points
type extension interface {
	// Build assembles a client of a non-standard topology
	Build(conf.RedisConfiguration, clientSettings, ...ClientOption) (redis.UniversalClient, bool, error)

	// Describe renders the address/topology for the log
	Describe(conf.RedisConfiguration) (string, bool)
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

var _ extension = noopExtension{}

func (noopExtension) Build(conf.RedisConfiguration, clientSettings, ...ClientOption) (redis.UniversalClient, bool, error) {
	return nil, false, nil
}

func (noopExtension) Describe(conf.RedisConfiguration) (string, bool) {
	return "", false
}
