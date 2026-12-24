package conf

import "flag"

// extension is the set of configuration extension points
type extension interface {
	// RegisterFlags registers the extension flags
	RegisterFlags(*flag.FlagSet, *Configuration)

	// LoadEnv reads the extension settings from the environment (an explicit flag wins)
	LoadEnv(*Configuration) error

	// Validate checks the extension settings
	Validate(*Configuration) error

	// RedisEndpointConfigured reports that the extension sets the Redis address
	RedisEndpointConfigured(*Configuration) bool

	// QueueRequiresHashTag reports that the topology needs a hash tag in the queue name:
	// otherwise the list keys land in different slots and the multi-key commands break
	QueueRequiresHashTag() bool

	// AuthConfigured reports that the extension sets the API credential source
	AuthConfigured(webServerConfiguration) bool
}

// noopExtension is the empty set of extension points
type noopExtension struct{}

var (
	_ extension = noopExtension{}

	// configExtension is the wired extension points
	configExtension = newExtension()
)

func (noopExtension) RegisterFlags(*flag.FlagSet, *Configuration) {}

func (noopExtension) LoadEnv(*Configuration) error {
	return nil
}

func (noopExtension) Validate(*Configuration) error {
	return nil
}

func (noopExtension) RedisEndpointConfigured(*Configuration) bool {
	return false
}

func (noopExtension) QueueRequiresHashTag() bool {
	return false
}

func (noopExtension) AuthConfigured(webServerConfiguration) bool {
	return false
}
