package actiondiff

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// newActionWithSidecars creates an Action with spec.spec, optional sidecars
// and terminationGracePeriodSeconds.
func newActionWithSidecars(name string, sidecars []actionv1.Container, grace *int64) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{
					UID:   "main-uid",
					Name:  "main",
					Image: "example/main:latest",
				},
				Sidecars:                      sidecars,
				TerminationGracePeriodSeconds: grace,
			},
		},
	}
}

// TestCompareActions_SidecarAdded checks that an added sidecar gets into SidecarChanges with the added action.
func TestCompareActions_SidecarAdded(t *testing.T) {
	oldAction := newActionWithSidecars("a", nil, nil)
	newAction := newActionWithSidecars("a", []actionv1.Container{
		{UID: "sc-1", Name: "watcher", Image: "example/watcher:latest"},
	}, nil)

	diff := CompareActions(oldAction, newAction)

	require.NotNil(t, diff.ChangedAction)
	require.NotNil(t, diff.ChangedAction.SpecChanges)
	require.Len(t, diff.ChangedAction.SpecChanges.SidecarChanges, 1)
	assert.Equal(t, "added", diff.ChangedAction.SpecChanges.SidecarChanges[0].Action)
	assert.Equal(t, "watcher", diff.ChangedAction.SpecChanges.SidecarChanges[0].ContainerName)
}

// TestCompareActions_SidecarModified checks that a sidecar image change is recorded as modified.
func TestCompareActions_SidecarModified(t *testing.T) {
	oldAction := newActionWithSidecars("a", []actionv1.Container{
		{UID: "sc-1", Name: "watcher", Image: "example/watcher:1.0"},
	}, nil)
	newAction := newActionWithSidecars("a", []actionv1.Container{
		{UID: "sc-1", Name: "watcher", Image: "example/watcher:2.0"},
	}, nil)

	diff := CompareActions(oldAction, newAction)

	require.NotNil(t, diff.ChangedAction)
	require.NotNil(t, diff.ChangedAction.SpecChanges)
	require.Len(t, diff.ChangedAction.SpecChanges.SidecarChanges, 1)
	assert.Equal(t, "modified", diff.ChangedAction.SpecChanges.SidecarChanges[0].Action)
}

// TestCompareActions_TerminationGracePeriodSeconds checks comparison of terminationGracePeriodSeconds,
// including the nil → nil case (no panic).
func TestCompareActions_TerminationGracePeriodSeconds(t *testing.T) {
	tests := []struct {
		name       string
		oldGrace   *int64
		newGrace   *int64
		wantChange bool
	}{
		{name: "nil to nil no change", oldGrace: nil, newGrace: nil, wantChange: false},
		{name: "nil to set is added", oldGrace: nil, newGrace: ptr.To(int64(10)), wantChange: true},
		{name: "set to nil is removed", oldGrace: ptr.To(int64(10)), newGrace: nil, wantChange: true},
		{name: "changed value", oldGrace: ptr.To(int64(10)), newGrace: ptr.To(int64(20)), wantChange: true},
		{name: "same value no change", oldGrace: ptr.To(int64(10)), newGrace: ptr.To(int64(10)), wantChange: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithSidecars("a", nil, tt.oldGrace)
			newAction := newActionWithSidecars("a", nil, tt.newGrace)

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.SpecChanges)

			var found bool
			for _, fc := range diff.ChangedAction.SpecChanges.FieldChanges {
				if fc.Field == "terminationGracePeriodSeconds" {
					found = true
					break
				}
			}
			assert.True(t, found, "expected field change for terminationGracePeriodSeconds")
		})
	}
}

// TestCompareActions_ServiceAccountName checks comparison of serviceAccountName:
// empty → value is recorded as a change, while equal values produce no change.
func TestCompareActions_ServiceAccountName(t *testing.T) {
	tests := []struct {
		name       string
		oldSA      string
		newSA      string
		wantChange bool
	}{
		{name: "empty to empty no change", oldSA: "", newSA: "", wantChange: false},
		{name: "empty to set is change", oldSA: "", newSA: "report-sa", wantChange: true},
		{name: "set to empty is change", oldSA: "report-sa", newSA: "", wantChange: true},
		{name: "changed value", oldSA: "report-sa", newSA: "report-sa-2", wantChange: true},
		{name: "same value no change", oldSA: "report-sa", newSA: "report-sa", wantChange: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithSidecars("a", nil, nil)
			newAction := newActionWithSidecars("a", nil, nil)
			oldAction.Spec.Spec.ServiceAccountName = tt.oldSA
			newAction.Spec.Spec.ServiceAccountName = tt.newSA

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.SpecChanges)

			var found bool
			for _, fc := range diff.ChangedAction.SpecChanges.FieldChanges {
				if fc.Field == "serviceAccountName" {
					found = true
					break
				}
			}
			assert.True(t, found, "expected field change for serviceAccountName")
		})
	}
}

// TestCompareActions_DNSConfig checks that dnsConfig changes get into
// SpecChanges.FieldChanges with the correct action.
func TestCompareActions_DNSConfig(t *testing.T) {
	tests := []struct {
		name       string
		oldDNS     *corev1.PodDNSConfig
		newDNS     *corev1.PodDNSConfig
		wantChange bool
		wantAction string
	}{
		{name: "nil to nil no change", oldDNS: nil, newDNS: nil, wantChange: false},
		{name: "nil to set is added", oldDNS: nil, newDNS: &corev1.PodDNSConfig{Nameservers: []string{"8.8.8.8"}}, wantChange: true, wantAction: "added"},
		{name: "set to nil is removed", oldDNS: &corev1.PodDNSConfig{Nameservers: []string{"8.8.8.8"}}, newDNS: nil, wantChange: true, wantAction: "removed"},
		{
			name:       "changed nameservers",
			oldDNS:     &corev1.PodDNSConfig{Nameservers: []string{"8.8.8.8"}},
			newDNS:     &corev1.PodDNSConfig{Nameservers: []string{"1.1.1.1"}},
			wantChange: true,
			wantAction: "modified",
		},
		{
			name:       "same value no change",
			oldDNS:     &corev1.PodDNSConfig{Nameservers: []string{"8.8.8.8"}, Searches: []string{"svc.cluster.local"}},
			newDNS:     &corev1.PodDNSConfig{Nameservers: []string{"8.8.8.8"}, Searches: []string{"svc.cluster.local"}},
			wantChange: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithSidecars("a", nil, nil)
			newAction := newActionWithSidecars("a", nil, nil)
			oldAction.Spec.Spec.DNSConfig = tt.oldDNS
			newAction.Spec.Spec.DNSConfig = tt.newDNS

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.SpecChanges)

			var found *fieldChange
			for i := range diff.ChangedAction.SpecChanges.FieldChanges {
				if diff.ChangedAction.SpecChanges.FieldChanges[i].Field == "dnsConfig" {
					found = &diff.ChangedAction.SpecChanges.FieldChanges[i]
					break
				}
			}

			require.NotNil(t, found, "expected field change for dnsConfig")
			assert.Equal(t, tt.wantAction, found.Action)
		})
	}
}

// findFieldChange returns a field by name from the change list.
func findFieldChange(changes []fieldChange, field string) *fieldChange {
	for i := range changes {
		if changes[i].Field == field {
			return &changes[i]
		}
	}

	return nil
}

// newActionWithParams creates an Action with the given ParamsConfig.
func newActionWithParams(name string, params *actionv1.ParamsConfig) *actionv1.Action {
	return &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: actionv1.ActionSpec{
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{UID: "main-uid", Name: "main", Image: "example/main:latest"},
			},
			Params: params,
		},
	}
}

// TestCompareActions_ImagePullSecrets checks that imagePullSecrets is compared
// with the exact action: added/removed/modified.
func TestCompareActions_ImagePullSecrets(t *testing.T) {
	tests := []struct {
		name       string
		old, new   []corev1.LocalObjectReference
		wantChange bool
		wantAction string
	}{
		{name: "nil to nil no change", old: nil, new: nil, wantChange: false},
		{
			name:       "nil to set is added",
			old:        nil,
			new:        []corev1.LocalObjectReference{{Name: "regcred"}},
			wantChange: true,
			wantAction: "added",
		},
		{
			name:       "set to nil is removed",
			old:        []corev1.LocalObjectReference{{Name: "regcred"}},
			new:        nil,
			wantChange: true,
			wantAction: "removed",
		},
		{
			name:       "changed value",
			old:        []corev1.LocalObjectReference{{Name: "a"}},
			new:        []corev1.LocalObjectReference{{Name: "b"}},
			wantChange: true,
			wantAction: "modified",
		},
		{
			name:       "same value no change",
			old:        []corev1.LocalObjectReference{{Name: "a"}},
			new:        []corev1.LocalObjectReference{{Name: "a"}},
			wantChange: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithSidecars("a", nil, nil)
			newAction := newActionWithSidecars("a", nil, nil)
			oldAction.Spec.Spec.ImagePullSecrets = tt.old
			newAction.Spec.Spec.ImagePullSecrets = tt.new

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.SpecChanges)

			found := findFieldChange(diff.ChangedAction.SpecChanges.FieldChanges, "imagePullSecrets")
			require.NotNil(t, found, "expected field change for imagePullSecrets")
			assert.Equal(t, tt.wantAction, found.Action)
		})
	}
}

// TestCompareActions_NodeSelector checks that nodeSelector is compared
// with the exact action: added/removed/modified.
func TestCompareActions_NodeSelector(t *testing.T) {
	tests := []struct {
		name       string
		old, new   map[string]string
		wantChange bool
		wantAction string
	}{
		{name: "nil to nil no change", old: nil, new: nil, wantChange: false},
		{name: "nil to set is added", old: nil, new: map[string]string{"disk": "ssd"}, wantChange: true, wantAction: "added"},
		{name: "set to nil is removed", old: map[string]string{"disk": "ssd"}, new: nil, wantChange: true, wantAction: "removed"},
		{name: "changed value", old: map[string]string{"disk": "ssd"}, new: map[string]string{"disk": "hdd"}, wantChange: true, wantAction: "modified"},
		{name: "same value no change", old: map[string]string{"disk": "ssd"}, new: map[string]string{"disk": "ssd"}, wantChange: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithSidecars("a", nil, nil)
			newAction := newActionWithSidecars("a", nil, nil)
			oldAction.Spec.Spec.NodeSelector = tt.old
			newAction.Spec.Spec.NodeSelector = tt.new

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.SpecChanges)

			found := findFieldChange(diff.ChangedAction.SpecChanges.FieldChanges, "nodeSelector")
			require.NotNil(t, found, "expected field change for nodeSelector")
			assert.Equal(t, tt.wantAction, found.Action)
		})
	}
}

// TestCompareActions_Volumes checks that volumes is compared
// with the exact action: added/removed/modified.
func TestCompareActions_Volumes(t *testing.T) {
	tests := []struct {
		name       string
		old, new   []actionv1.Volume
		wantChange bool
		wantAction string
	}{
		{name: "nil to nil no change", old: nil, new: nil, wantChange: false},
		{
			name:       "nil to set is added",
			old:        nil,
			new:        []actionv1.Volume{{Name: "data", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			wantChange: true,
			wantAction: "added",
		},
		{
			name:       "set to nil is removed",
			old:        []actionv1.Volume{{Name: "data", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			new:        nil,
			wantChange: true,
			wantAction: "removed",
		},
		{
			name:       "changed volume is modified",
			old:        []actionv1.Volume{{Name: "a", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			new:        []actionv1.Volume{{Name: "b", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			wantChange: true,
			wantAction: "modified",
		},
		{
			name:       "same value no change",
			old:        []actionv1.Volume{{Name: "data", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			new:        []actionv1.Volume{{Name: "data", VolumeSource: actionv1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
			wantChange: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithSidecars("a", nil, nil)
			newAction := newActionWithSidecars("a", nil, nil)
			oldAction.Spec.Spec.Volumes = tt.old
			newAction.Spec.Spec.Volumes = tt.new

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.SpecChanges)

			found := findFieldChange(diff.ChangedAction.SpecChanges.FieldChanges, "volumes")
			require.NotNil(t, found, "expected field change for volumes")
			assert.Equal(t, tt.wantAction, found.Action)
		})
	}
}

// TestCompareActions_ExtractFields checks that extractFields is compared
// with the exact action: added/removed/modified.
func TestCompareActions_ExtractFields(t *testing.T) {
	cfgA := []actionv1.ExtractConfig{{Name: "FIELD", Targets: []string{"env"}, FieldPaths: []string{"a"}}}
	cfgB := []actionv1.ExtractConfig{{Name: "FIELD", Targets: []string{"labels"}, FieldPaths: []string{"a"}}}

	tests := []struct {
		name       string
		old, new   []actionv1.ExtractConfig
		wantChange bool
		wantAction string
	}{
		{name: "nil to nil no change", old: nil, new: nil, wantChange: false},
		{name: "nil to set is added", old: nil, new: cfgA, wantChange: true, wantAction: "added"},
		{name: "set to nil is removed", old: cfgA, new: nil, wantChange: true, wantAction: "removed"},
		{name: "changed value", old: cfgA, new: cfgB, wantChange: true, wantAction: "modified"},
		{name: "same value no change", old: cfgA, new: cfgA, wantChange: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithParams("a", &actionv1.ParamsConfig{ExtractFields: tt.old})
			newAction := newActionWithParams("a", &actionv1.ParamsConfig{ExtractFields: tt.new})

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.ParamsChanges)

			found := findFieldChange(diff.ChangedAction.ParamsChanges.FieldChanges, "extractFields")
			require.NotNil(t, found, "expected field change for extractFields")
			assert.Equal(t, tt.wantAction, found.Action)
		})
	}
}

// TestCompareActions_TTLFields checks that ttl is compared by subfields
// ttl.maxItems and ttl.maxAge.
func TestCompareActions_TTLFields(t *testing.T) {
	tests := []struct {
		name       string
		old, new   actionv1.TTLConfig
		field      string
		wantChange bool
	}{
		{
			name:       "maxItems changed",
			old:        actionv1.TTLConfig{MaxItems: 100},
			new:        actionv1.TTLConfig{MaxItems: 200},
			field:      "ttl.maxItems",
			wantChange: true,
		},
		{
			name:       "maxAge changed",
			old:        actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 84 * time.Hour}},
			new:        actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 48 * time.Hour}},
			field:      "ttl.maxAge",
			wantChange: true,
		},
		{
			name:       "same no change",
			old:        actionv1.TTLConfig{MaxItems: 100},
			new:        actionv1.TTLConfig{MaxItems: 100},
			wantChange: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithParams("a", &actionv1.ParamsConfig{TTL: tt.old})
			newAction := newActionWithParams("a", &actionv1.ParamsConfig{TTL: tt.new})

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.ParamsChanges)

			found := findFieldChange(diff.ChangedAction.ParamsChanges.FieldChanges, tt.field)
			require.NotNil(t, found, "expected field change for %s", tt.field)
			assert.Equal(t, "modified", found.Action)
		})
	}
}

// TestCompareActions_Webhook checks that completion.webhook is compared
// with the exact action: added/removed/modified.
func TestCompareActions_Webhook(t *testing.T) {
	tests := []struct {
		name       string
		old, new   *actionv1.WebhookConfig
		wantChange bool
		wantAction string
	}{
		{name: "nil to nil no change", old: nil, new: nil, wantChange: false},
		{name: "nil to set is added", old: nil, new: &actionv1.WebhookConfig{URL: "https://example.com"}, wantChange: true, wantAction: "added"},
		{name: "set to nil is removed", old: &actionv1.WebhookConfig{URL: "https://example.com"}, new: nil, wantChange: true, wantAction: "removed"},
		{name: "changed url is modified", old: &actionv1.WebhookConfig{URL: "https://a.example.com"}, new: &actionv1.WebhookConfig{URL: "https://b.example.com"}, wantChange: true, wantAction: "modified"},
		{
			name:       "headers from secrets added is modified",
			old:        &actionv1.WebhookConfig{URL: "https://example.com"},
			new:        &actionv1.WebhookConfig{URL: "https://example.com", HeadersFromSecrets: map[string]actionv1.SecretKeySelector{"X-Token": {Name: "s", Key: "k"}}},
			wantChange: true,
			wantAction: "modified",
		},
		{
			name:       "changed secret key is modified",
			old:        &actionv1.WebhookConfig{URL: "https://example.com", HeadersFromSecrets: map[string]actionv1.SecretKeySelector{"X-Token": {Name: "s", Key: "k"}}},
			new:        &actionv1.WebhookConfig{URL: "https://example.com", HeadersFromSecrets: map[string]actionv1.SecretKeySelector{"X-Token": {Name: "s", Key: "k2"}}},
			wantChange: true,
			wantAction: "modified",
		},
		{
			name:       "same headers from secrets no change",
			old:        &actionv1.WebhookConfig{URL: "https://example.com", HeadersFromSecrets: map[string]actionv1.SecretKeySelector{"X-Token": {Name: "s", Key: "k"}}},
			new:        &actionv1.WebhookConfig{URL: "https://example.com", HeadersFromSecrets: map[string]actionv1.SecretKeySelector{"X-Token": {Name: "s", Key: "k"}}},
			wantChange: false,
		},
		{name: "same no change", old: &actionv1.WebhookConfig{URL: "https://example.com"}, new: &actionv1.WebhookConfig{URL: "https://example.com"}, wantChange: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithParams("a", &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{Webhook: tt.old},
			})
			newAction := newActionWithParams("a", &actionv1.ParamsConfig{
				Completion: actionv1.CompletionConfig{Webhook: tt.new},
			})

			diff := CompareActions(oldAction, newAction)

			if !tt.wantChange {
				assert.Nil(t, diff.ChangedAction)
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.ParamsChanges)

			found := findFieldChange(diff.ChangedAction.ParamsChanges.FieldChanges, "completion.webhook")
			require.NotNil(t, found, "expected field change for completion.webhook")
			assert.Equal(t, tt.wantAction, found.Action)
		})
	}
}

// TestIsSignificantTTLChange checks that tightening the TTL (decreasing maxItems/maxAge)
// is detected as a significant change, while relaxing or no change is not.
func TestIsSignificantTTLChange(t *testing.T) {
	tests := []struct {
		name     string
		old, new actionv1.TTLConfig
		want     bool
	}{
		{
			name: "maxItems decreased",
			old:  actionv1.TTLConfig{MaxItems: 100},
			new:  actionv1.TTLConfig{MaxItems: 50},
			want: true,
		},
		{
			name: "maxItems increased",
			old:  actionv1.TTLConfig{MaxItems: 50},
			new:  actionv1.TTLConfig{MaxItems: 100},
			want: false,
		},
		{
			name: "maxAge decreased",
			old:  actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 84 * time.Hour}},
			new:  actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 48 * time.Hour}},
			want: true,
		},
		{
			name: "maxAge increased",
			old:  actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 48 * time.Hour}},
			new:  actionv1.TTLConfig{MaxAge: actionv1.Duration{Duration: 84 * time.Hour}},
			want: false,
		},
		{
			name: "no change",
			old:  actionv1.TTLConfig{MaxItems: 100},
			new:  actionv1.TTLConfig{MaxItems: 100},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldAction := newActionWithParams("a", &actionv1.ParamsConfig{TTL: tt.old})
			newAction := newActionWithParams("a", &actionv1.ParamsConfig{TTL: tt.new})

			diff := CompareActions(oldAction, newAction)

			if !tt.want {
				if diff.ChangedAction != nil && diff.ChangedAction.ParamsChanges != nil {
					assert.False(t, diff.ChangedAction.ParamsChanges.IsSignificantTTLChange())
				}
				return
			}

			require.NotNil(t, diff.ChangedAction)
			require.NotNil(t, diff.ChangedAction.ParamsChanges)
			assert.True(t, diff.ChangedAction.ParamsChanges.IsSignificantTTLChange())
		})
	}
}
