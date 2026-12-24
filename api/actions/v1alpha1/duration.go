package v1alpha1

import (
	"encoding/json"
	"time"

	"github.com/kretto-io/kretto/system/durationfmt"
)

// Duration is a time span in a CRD: it is written to JSON/YAML as a string in
// the compact canonical Go duration form ("168h", "1m40s", "500ms").
//
// It differs from metav1.Duration only in serialization: the value comes from
// durationfmt.Format and carries no zero components, so the live object
// matches the manifest in git (the mutating webhook no longer rewrites
// "168h" into "168h0m0s"). Values and arithmetic are plain time.Duration; the CRD schema stays a string.
//
// +kubebuilder:validation:Type=string
// +kubebuilder:object:generate=true
type Duration struct {
	time.Duration
}

// MarshalJSON emits the compact canonical form
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(durationfmt.Format(d.Duration))
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return err
	}

	parsed, err := time.ParseDuration(str)
	if err != nil {
		return err
	}

	d.Duration = parsed

	return nil
}

// String returns the compact canonical form (for logs and text output)
func (d Duration) String() string {
	return durationfmt.Format(d.Duration)
}

// DeepCopyInto copies the value
func (in *Duration) DeepCopyInto(out *Duration) {
	*out = *in
}

// DeepCopy creates an independent copy
func (in *Duration) DeepCopy() *Duration {
	if in == nil {
		return nil
	}

	out := new(Duration)
	in.DeepCopyInto(out)

	return out
}
