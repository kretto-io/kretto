package actionrules

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/utils/ptr"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// actionWithSpec builds a minimal Action with the given spec.spec
func actionWithSpec(mutate func(*actionv1.SpecConfig)) *actionv1.Action {
	spec := &actionv1.SpecConfig{
		Container: &actionv1.Container{Name: "main", Image: "example/main:latest"},
	}

	if mutate != nil {
		mutate(spec)
	}

	return &actionv1.Action{
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{},
			Spec:   spec,
		},
	}
}

// TestApply_DoesNotMaterializeParallelism — the mutating webhook does not write the pod count into the Action:
// the default comes from the CRD schema, and completions is derived when building the Job. Otherwise the webhook would create
// drift in Argo CD (git without the field, the live object with the field) — the same invariant as maxAge.
func TestApply_DoesNotMaterializeParallelism(t *testing.T) {
	action := actionWithSpec(func(s *actionv1.SpecConfig) { s.Parallelism = ptr.To(int32(5)) })

	Static().Apply(action)

	assert.Equal(t, ptr.To(int32(5)), action.Spec.Spec.Parallelism, "an explicit value is not overwritten")
	assert.Nil(t, action.Spec.Spec.Completions, "deriving completions is not the defaulter's job")
}

// TestParallelismHelpers checks the helpers used when building a Job
// without running the defaults (CronJob template, Action from git)
func TestParallelismHelpers(t *testing.T) {
	assert.Equal(t, int32(1), *ParallelismOrDefault(nil), "nil — the former behavior")
	assert.Equal(t, int32(1), *ParallelismOrDefault(ptr.To(int32(0))), "0 is treated as 1")
	assert.Equal(t, int32(7), *ParallelismOrDefault(ptr.To(int32(7))))

	assert.Equal(t, int32(1), *CompletionsOrDefault(nil, nil))
	assert.Equal(t, int32(4), *CompletionsOrDefault(ptr.To(int32(4)), nil), "derived from parallelism")
	assert.Equal(t, int32(2), *CompletionsOrDefault(ptr.To(int32(4)), ptr.To(int32(2))), "an explicit value wins")
	assert.Equal(t, int32(4), *CompletionsOrDefault(ptr.To(int32(4)), ptr.To(int32(0))), "0 does not count as explicit")
}

// TestValidate_ParallelismBounds — the pod count bounds are closed in the webhook:
// 0 pods and "hundreds of pods" must not reach the cluster
func TestValidate_ParallelismBounds(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*actionv1.SpecConfig)
		wantErrs bool
	}{
		{name: "parallelism 1", mutate: func(s *actionv1.SpecConfig) { s.Parallelism = ptr.To(int32(1)) }},
		{name: "parallelism at maximum", mutate: func(s *actionv1.SpecConfig) { s.Parallelism = ptr.To(MaxParallelism) }},
		{name: "parallelism 0", mutate: func(s *actionv1.SpecConfig) { s.Parallelism = ptr.To(int32(0)) }, wantErrs: true},
		{
			name:     "parallelism over the limit",
			mutate:   func(s *actionv1.SpecConfig) { s.Parallelism = ptr.To(MaxParallelism + 1) },
			wantErrs: true,
		},
		{name: "completions 0", mutate: func(s *actionv1.SpecConfig) { s.Completions = ptr.To(int32(0)) }, wantErrs: true},
		{
			name:     "completions over the limit",
			mutate:   func(s *actionv1.SpecConfig) { s.Completions = ptr.To(MaxParallelism + 1) },
			wantErrs: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(actionWithSpec(tt.mutate), Options{SidecarsEnabled: true})

			if tt.wantErrs {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
		})
	}
}

// TestValidate_ParallelismExceedsLimit — the cross-field "parallelism <= params.limit" is closed by local
// validation: an infeasible configuration (7 pods against limit 5) must not reach the API.
// 0 — "no limit"; equality is allowed. The global platform ceiling is checked too.
func TestValidate_ParallelismExceedsLimit(t *testing.T) {
	tests := []struct {
		name        string
		parallelism *int32
		limit       int32
		maxTotal    int32
		wantErr     string
	}{
		{name: "parallelism exceeds limit", parallelism: ptr.To(int32(7)), limit: 5, wantErr: "must not exceed params.limit (5)"},
		{name: "parallelism equals limit", parallelism: ptr.To(int32(5)), limit: 5},
		{name: "limit disabled", parallelism: ptr.To(int32(50)), limit: 0},
		{name: "parallelism not set", limit: 2},
		{name: "parallelism exceeds platform budget", parallelism: ptr.To(int32(5)), maxTotal: 4, wantErr: "must not exceed the platform pod limit (4)"},
		{name: "parallelism equals platform budget", parallelism: ptr.To(int32(4)), maxTotal: 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			action := actionWithSpec(func(s *actionv1.SpecConfig) {
				s.Parallelism = tc.parallelism
			})
			action.Spec.Params.Limit = tc.limit

			err := Validate(action, Options{MaxTotalPods: tc.maxTotal})

			if tc.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Contains(t, err.Error(), "parallelism")
		})
	}
}
