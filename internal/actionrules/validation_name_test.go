package actionrules

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// TestValidateActionName_LabelCompatible checks the Action name contract: it goes as the value
// of the job_type label, so only a DNS-1123 label is allowed (≤63 characters, no dots).
func TestValidateActionName_LabelCompatible(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "single char", value: "a"},
		{name: "dash inside", value: "report-daily"},
		{name: "digits", value: "report-2026"},
		{name: "max length 63", value: strings.Repeat("a", MaxActionNameLength)},
		{name: "one over max length", value: strings.Repeat("a", MaxActionNameLength+1), wantErr: true},
		{name: "dash at max length", value: strings.Repeat("a", MaxActionNameLength-1) + "-", wantErr: true},
		{name: "dot is a DNS subdomain, not a label", value: "report.daily", wantErr: true},
		{name: "uppercase", value: "Report", wantErr: true},
		{name: "leading dash", value: "-report", wantErr: true},
		{name: "trailing dash", value: "report-", wantErr: true},
		{name: "underscore", value: "report_daily", wantErr: true},
		{name: "empty name is not checked here", value: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateActionName(tt.value)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "job_type")

				return
			}

			require.NoError(t, err)
		})
	}
}

// TestValidate_RejectsNameLongerThanLabelValue checks that a name longer than 63 characters
// is rejected by the shared Action validator (called by the webhook and krettoctl import),
// not only at the chart level.
func TestValidate_RejectsNameLongerThanLabelValue(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("a", MaxActionNameLength+1)},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Limit: 10,
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: time.Hour},
					MaxItems: 10,
				},
			},
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
			},
		},
	}

	err := Validate(action, Options{SidecarsEnabled: true})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "job_type")
	assert.Contains(t, err.Error(), "no more than 63 characters")
}

// TestValidate_AcceptsNameOf63Characters — control: the limit is inclusive, a name of exactly
// 63 characters passes (otherwise the backend would reject a name the chart allows).
func TestValidate_AcceptsNameOf63Characters(t *testing.T) {
	action := &actionv1.Action{
		ObjectMeta: metav1.ObjectMeta{Name: strings.Repeat("a", MaxActionNameLength)},
		Spec: actionv1.ActionSpec{
			Params: &actionv1.ParamsConfig{
				Limit: 10,
				TTL: actionv1.TTLConfig{
					MaxAge:   actionv1.Duration{Duration: time.Hour},
					MaxItems: 10,
				},
			},
			Spec: &actionv1.SpecConfig{
				Container: &actionv1.Container{Name: "main", Image: "nginx:latest"},
			},
		},
	}

	require.NoError(t, Validate(action, Options{SidecarsEnabled: true}))
}
