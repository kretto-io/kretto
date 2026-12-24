package k8s

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/util/validation"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/contracts"
)

// TestSanitizeLabelValue_ValidShortUnchanged checks that a short valid label value is unchanged.
func TestSanitizeLabelValue_ValidShortUnchanged(t *testing.T) {
	assert.Equal(t, "webhook-test", sanitizeLabelValue("webhook-test"))
	assert.Equal(t, "550e8400-e29b-41d4-a716-446655440000", sanitizeLabelValue("550e8400-e29b-41d4-a716-446655440000"))
}

// TestSanitizeLabelValue_LongValueTruncated checks truncating a long value to 63 characters.
func TestSanitizeLabelValue_LongValueTruncated(t *testing.T) {
	value := "demo-collect-f6f98b20-1a72-4a05-acbb-6c2097c8b54d-external-client-01"

	got := sanitizeLabelValue(value)

	assert.Equal(t, value[:validation.LabelValueMaxLength], got)
	assert.Empty(t, validation.IsValidLabelValue(got))
}

// TestSanitizeLabelValue_InvalidCharsSanitized checks replacing invalid characters in a label value.
func TestSanitizeLabelValue_InvalidCharsSanitized(t *testing.T) {
	assert.Equal(t, "hello-world", sanitizeLabelValue("hello world!"))
}

// TestPrepareLabels_IncludesUserID checks that the task user_id gets into the label.
func TestPrepareLabels_IncludesUserID(t *testing.T) {
	task := &contracts.JobTask{ID: "id-1", Type: "demo-collect", UserID: "user-1", Source: contracts.TriggerAPI}

	labels := prepareLabels("", task, nil)

	assert.Equal(t, "user-1", labels["user_id"])
	assert.Empty(t, validation.IsValidLabelValue(labels["user_id"]))
}

// TestPrepareLabels_SanitizesExtractedValues checks that label values extracted from the payload are sanitized.
func TestPrepareLabels_SanitizesExtractedValues(t *testing.T) {
	data := `{"user_id":"hello world!"}`
	task := &contracts.JobTask{ID: "id-1", Type: "demo-collect", Source: contracts.TriggerAPI}
	extractFields := []actionv1.ExtractConfig{
		{Name: "USER_ID", Targets: []string{"labels"}, FieldPaths: []string{"user_id"}},
	}

	labels := prepareLabels(data, task, extractFields)

	assert.Equal(t, "hello-world", labels["user_id"])
	assert.Equal(t, "id-1", labels["job_id"])
	assert.Equal(t, "demo-collect", labels["job_type"])
	assert.Equal(t, contracts.TriggerAPI, labels["trigger-by"])
}

// TestPrepareLabels_TruncatesLongExtractedValue checks that a long extracted label value is truncated.
func TestPrepareLabels_TruncatesLongExtractedValue(t *testing.T) {
	long := strings.Repeat("a", 80)
	data := fmt.Sprintf(`{"long":"%s"}`, long)
	task := &contracts.JobTask{ID: "id-1", Type: "demo-collect", Source: contracts.TriggerAPI}
	extractFields := []actionv1.ExtractConfig{
		{Name: "LONG_VALUE", Targets: []string{"labels"}, FieldPaths: []string{"long"}},
	}

	labels := prepareLabels(data, task, extractFields)

	assert.Empty(t, validation.IsValidLabelValue(labels["long_value"]))
	assert.LessOrEqual(t, len(labels["long_value"]), validation.LabelValueMaxLength)
}
