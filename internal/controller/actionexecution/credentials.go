package actionexecution

import (
	"context"

	"github.com/kretto-io/kretto/system/secrets"
)

// DeliveryCredentials resolves delivery credentials from a reference in the Action
type DeliveryCredentials interface {
	Get(ctx context.Context, name string) (*secrets.Data, error)
}
