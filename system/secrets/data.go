package secrets

import (
	"bytes"

	corev1 "k8s.io/api/core/v1"
)

// Data is an immutable snapshot of the Secret payload (a copy of data). It is used when the
// consumer needs individual Secret keys without typing (the BasicAuth password, a bearer token,
// the proxy password of the delivery, for example)
type Data struct {
	Name string
	Data map[string][]byte
}

// DecodeData is a ready Decoder[*Data]: it copies the Secret data so the snapshot does not
// depend on later changes of the object
func DecodeData(secret *corev1.Secret) (*Data, error) {
	data := make(map[string][]byte, len(secret.Data))
	for key, value := range secret.Data {
		data[key] = bytes.Clone(value)
	}

	return &Data{
		Name: secret.Name,
		Data: data,
	}, nil
}

// Key returns the value of a key
func (d *Data) Key(key string) ([]byte, bool) {
	if d == nil {
		return nil, false
	}

	value, ok := d.Data[key]

	return value, ok
}
