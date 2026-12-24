package contracts

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJobResponseStartedAtJSON checks the JSON contract of the started_at field.
//
// A Job that has not started has no field in the response (omitempty + pointer): the frontend shows "-".
// Zero time must not be emitted — the client would see 0001-01-01T00:00:00Z as a real date.
func TestJobResponseStartedAtJSON(t *testing.T) {
	t.Run("omits started_at when the job has not started", func(t *testing.T) {
		payload, err := json.Marshal(JobResponse{Name: "job-1"})
		require.NoError(t, err)

		assert.NotContains(t, string(payload), "started_at")
	})

	t.Run("includes started_at when it is set", func(t *testing.T) {
		started := time.Date(2026, 9, 17, 16, 42, 15, 0, time.UTC)

		payload, err := json.Marshal(JobResponse{Name: "job-1", StartedAt: &started})
		require.NoError(t, err)

		assert.Contains(t, string(payload), `"started_at":"2026-09-17T16:42:15Z"`)
	})
}

// TestCronJobResponseLastScheduleTimeJSON checks the same contract for CronJob:
// a CronJob without runs has no field, otherwise it would be 0001-01-01.
func TestCronJobResponseLastScheduleTimeJSON(t *testing.T) {
	payload, err := json.Marshal(CronJobResponse{Name: "cronjob-1"})
	require.NoError(t, err)

	assert.NotContains(t, string(payload), "last_schedule_time")

	last := time.Date(2026, 9, 17, 16, 0, 0, 0, time.UTC)

	payload, err = json.Marshal(CronJobResponse{Name: "cronjob-1", LastScheduleTime: &last})
	require.NoError(t, err)

	assert.Contains(t, string(payload), `"last_schedule_time":"2026-09-17T16:00:00Z"`)
}

// TestJobResponseDurationTextJSON — the duration contract in the `/jobs` response:
// `duration` stays in nanoseconds (compatibility with external IS), `duration_text`
// returns the canonical form ("1m30s"), so the client does not need to implement formatting.
func TestJobResponseDurationTextJSON(t *testing.T) {
	payload, err := json.Marshal(JobResponse{Name: "job-1", Duration: 90 * time.Second}.WithDurationText())
	require.NoError(t, err)

	assert.Contains(t, string(payload), `"duration":90000000000`)
	assert.Contains(t, string(payload), `"duration_text":"1m30s"`)

	// A Job that never started: duration == 0, no field — the client draws "-", not "0s"
	payload, err = json.Marshal(JobResponse{Name: "job-1"})
	require.NoError(t, err)
	assert.NotContains(t, string(payload), "duration_text")
}

// TestJobResponseHasNoCustomMarshaler — a guard against the return of custom marshaling.
//
// The canonical duration is returned by the `duration_text` field (filled by WithDurationText when
// building the response), so JobResponse stays a plain struct. Custom MarshalJSON
// is not allowed here: encoding/json for a type with Marshaler does a full encoding pass
// into a temp buffer + compact per element, and a list page (50 Jobs) becomes
// several times more expensive.
func TestJobResponseHasNoCustomMarshaler(t *testing.T) {
	_, valueIsMarshaler := any(JobResponse{}).(json.Marshaler)
	_, pointerIsMarshaler := any(&JobResponse{}).(json.Marshaler)

	assert.False(t, valueIsMarshaler, "JobResponse must not implement MarshalJSON — use WithDurationText")
	assert.False(t, pointerIsMarshaler, "JobResponse must not implement MarshalJSON — use WithDurationText")
}
