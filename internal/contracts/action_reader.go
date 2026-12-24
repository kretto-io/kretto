package contracts

import "context"

// ActionReader reads an Action for the k8s controllers and the admission webhook
type ActionReader interface {
	GetAction(ctx context.Context, name string) (ActionResponse, error)
}
