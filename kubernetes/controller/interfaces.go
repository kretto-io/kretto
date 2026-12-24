package controller

import (
	"github.com/kretto-io/kretto/system/secrets"
)

// SecretSubscriber: whoever wants to watch Secrets
type SecretSubscriber = secrets.Subscriber
