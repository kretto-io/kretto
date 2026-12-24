package secrets

import (
	"context"

	corev1 "k8s.io/api/core/v1"
)

// Subscriber is a component that needs changes of specific Secrets
type Subscriber interface {
	// InterestedIn reports whether the subscriber needs the named Secret
	InterestedIn(name string) bool

	// OnSecretChanged is called when the Secret is created or changed
	OnSecretChanged(ctx context.Context, secret *corev1.Secret)

	// OnSecretDeleted is called when the Secret is deleted
	OnSecretDeleted(ctx context.Context, name string)

	// GetWatchedSecretNames returns the Secret names to watch
	GetWatchedSecretNames() []string
}
