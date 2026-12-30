package controller

import (
	"kretto/system/secrets"
)

// SecretSubscriber: whoever wants to watch Secrets
type SecretSubscriber = secrets.Subscriber
