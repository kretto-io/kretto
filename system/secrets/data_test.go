package secrets

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestDecodeData_CopiesSource checks that the snapshot does not depend on further Secret changes.
func TestDecodeData_CopiesSource(t *testing.T) {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds"},
		Data:       map[string][]byte{"password": []byte("s3cret")},
	}

	data, err := DecodeData(secret)
	require.NoError(t, err)
	assert.Equal(t, "creds", data.Name)

	// Mutate the source Secret after decoding
	secret.Data["password"][0] = 'X'

	password, ok := data.Key("password")
	require.True(t, ok)
	assert.Equal(t, "s3cret", string(password), "snapshot must not share memory with the source secret")
}

// TestData_Key checks access to the snapshot keys.
func TestData_Key(t *testing.T) {
	data, err := DecodeData(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds"},
		Data:       map[string][]byte{"token": []byte("sk-1")},
	})
	require.NoError(t, err)

	value, ok := data.Key("token")
	require.True(t, ok)
	assert.Equal(t, "sk-1", string(value))

	_, ok = data.Key("absent")
	assert.False(t, ok)
}

// TestData_Key_NilReceiver checks that calling on a nil snapshot is safe.
func TestData_Key_NilReceiver(t *testing.T) {
	var data *Data

	value, ok := data.Key("token")
	assert.False(t, ok)
	assert.Nil(t, value)
}
