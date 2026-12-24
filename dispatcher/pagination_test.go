package dispatcher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/internal/contracts"
)

// TestNormalizeActionExecutionPagination checks page/pageSize normalization:
// default values, pageSize clamping and bringing page to the minimum.
func TestNormalizeActionExecutionPagination(t *testing.T) {
	tests := []struct {
		name         string
		page, size   int
		wantPage     int
		wantPageSize int
	}{
		{"zero values get defaults", 0, 0, contracts.DefaultPage, contracts.DefaultPageSize},
		{"negative page becomes default", -5, 10, contracts.DefaultPage, 10},
		{"negative pageSize becomes default", 2, -1, 2, contracts.DefaultPageSize},
		{"pageSize above max is clamped", 2, 500, 2, contracts.MaxPageSize},
		{"valid values preserved", 3, 50, 3, 50},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotPage, gotSize := normalizePagination(tt.page, tt.size)
			assert.Equal(t, tt.wantPage, gotPage)
			assert.Equal(t, tt.wantPageSize, gotSize)
		})
	}
}

// TestPaginateActionExecutions checks sorting (newest first, nil to the end),
// slicing by page and filling total.
func TestPaginateActionExecutions(t *testing.T) {
	tOld := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	tMid := metav1.NewTime(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	tNew := metav1.NewTime(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC))

	input := []contracts.ActionExecutionResponse{
		{Name: "old", StartTime: &tOld},
		{Name: "newest", StartTime: &tNew},
		{Name: "mid", StartTime: &tMid},
		{Name: "no-time"},
	}

	t.Run("sorts newest first and nil last", func(t *testing.T) {
		page := paginateActionExecutions(input, 1, 10)

		assert.Equal(t, 4, page.Total)
		require.Len(t, page.Items, 4)
		assert.Equal(t, []string{"newest", "mid", "old", "no-time"}, []string{
			page.Items[0].Name, page.Items[1].Name, page.Items[2].Name, page.Items[3].Name,
		})
	})

	t.Run("slices by page and pageSize", func(t *testing.T) {
		page := paginateActionExecutions(input, 2, 2)

		assert.Equal(t, 4, page.Total)
		assert.Equal(t, 2, page.Page)
		assert.Equal(t, 2, page.PageSize)
		require.Len(t, page.Items, 2)
		assert.Equal(t, "old", page.Items[0].Name)
		assert.Equal(t, "no-time", page.Items[1].Name)
	})

	t.Run("page beyond range returns empty items but keeps total", func(t *testing.T) {
		page := paginateActionExecutions(input, 99, 20)

		assert.Equal(t, 4, page.Total)
		assert.Empty(t, page.Items)
	})

	t.Run("empty input returns empty page", func(t *testing.T) {
		page := paginateActionExecutions(nil, 1, 20)

		assert.Equal(t, 0, page.Total)
		assert.Empty(t, page.Items)
		assert.Equal(t, contracts.DefaultPage, page.Page)
		assert.Equal(t, contracts.DefaultPageSize, page.PageSize)
	})
}

// TestSortJobs checks Job sorting: newest first (started_at desc),
// not started ones (nil/zero time) — to the end, ties — by name.
func TestSortJobs(t *testing.T) {
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mid := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	newest := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	zero := time.Time{}

	input := []contracts.JobResponse{
		{Name: "old", StartedAt: &old},
		{Name: "newest", StartedAt: &newest},
		{Name: "mid", StartedAt: &mid},
		{Name: "no-start"},
		{Name: "zero-start", StartedAt: &zero},
	}

	sortJobs(input)

	require.Len(t, input, 5)
	assert.Equal(t, "newest", input[0].Name)
	assert.Equal(t, "mid", input[1].Name)
	assert.Equal(t, "old", input[2].Name)
	// "No start" — both nil and zero time: both at the end, ordered among themselves by name.
	assert.Equal(t, "no-start", input[3].Name)
	assert.Equal(t, "zero-start", input[4].Name)
}

// TestSortJobs_TieBreakByName checks the name tie-break on equal started_at.
func TestSortJobs_TieBreakByName(t *testing.T) {
	same := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	input := []contracts.JobResponse{
		{Name: "b", StartedAt: &same},
		{Name: "a", StartedAt: &same},
	}

	sortJobs(input)

	assert.Equal(t, "a", input[0].Name)
	assert.Equal(t, "b", input[1].Name)
}

// TestPaginateJobs checks slicing by page, total and the pageSize <= 0 scenario ("all").
func TestPaginateJobs(t *testing.T) {
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mid := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	newest := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)

	input := []contracts.JobResponse{
		{Name: "old", StartedAt: &old},
		{Name: "newest", StartedAt: &newest},
		{Name: "mid", StartedAt: &mid},
		{Name: "no-start"},
	}

	t.Run("pageSize <= 0 returns all", func(t *testing.T) {
		page := paginateJobs(input, 0, 0)

		assert.Equal(t, 4, page.Total)
		require.Len(t, page.Items, 4)
		assert.Equal(t, "newest", page.Items[0].Name)
		assert.Equal(t, "no-start", page.Items[3].Name)
	})

	t.Run("slices by page and pageSize", func(t *testing.T) {
		page := paginateJobs(input, 2, 2)

		assert.Equal(t, 4, page.Total)
		assert.Equal(t, 2, page.Page)
		assert.Equal(t, 2, page.PageSize)
		require.Len(t, page.Items, 2)
		assert.Equal(t, "old", page.Items[0].Name)
		assert.Equal(t, "no-start", page.Items[1].Name)
	})

	t.Run("clamps pageSize to max", func(t *testing.T) {
		page := paginateJobs(input, 1, 500)

		assert.Equal(t, contracts.MaxPageSize, page.PageSize)
	})

	t.Run("page beyond range returns empty items but keeps total", func(t *testing.T) {
		page := paginateJobs(input, 99, 20)

		assert.Equal(t, 4, page.Total)
		assert.Empty(t, page.Items)
	})

	t.Run("empty input", func(t *testing.T) {
		page := paginateJobs(nil, 1, 20)

		assert.Equal(t, 0, page.Total)
		assert.Empty(t, page.Items)
	})
}

// TestSortCronJobs checks CronJob sorting by name ascending.
func TestSortCronJobs(t *testing.T) {
	input := []contracts.CronJobResponse{
		{Name: "cronjob-b"},
		{Name: "cronjob-a"},
		{Name: "cronjob-c"},
	}

	sortCronJobs(input)

	require.Len(t, input, 3)
	assert.Equal(t, "cronjob-a", input[0].Name)
	assert.Equal(t, "cronjob-b", input[1].Name)
	assert.Equal(t, "cronjob-c", input[2].Name)
}

// TestPaginateCronJobs checks slicing by page, total and sorting by name.
func TestPaginateCronJobs(t *testing.T) {
	input := []contracts.CronJobResponse{
		{Name: "cronjob-b"},
		{Name: "cronjob-a"},
		{Name: "cronjob-c"},
		{Name: "cronjob-d"},
	}

	t.Run("sorts by name and slices", func(t *testing.T) {
		page := paginateCronJobs(input, 1, 2)

		assert.Equal(t, 4, page.Total)
		assert.Equal(t, 1, page.Page)
		assert.Equal(t, 2, page.PageSize)
		require.Len(t, page.Items, 2)
		assert.Equal(t, "cronjob-a", page.Items[0].Name)
		assert.Equal(t, "cronjob-b", page.Items[1].Name)
	})

	t.Run("second page", func(t *testing.T) {
		page := paginateCronJobs(input, 2, 2)

		require.Len(t, page.Items, 2)
		assert.Equal(t, "cronjob-c", page.Items[0].Name)
		assert.Equal(t, "cronjob-d", page.Items[1].Name)
	})

	t.Run("page beyond range returns empty items but keeps total", func(t *testing.T) {
		page := paginateCronJobs(input, 99, 20)

		assert.Equal(t, 4, page.Total)
		assert.Empty(t, page.Items)
	})

	t.Run("empty input", func(t *testing.T) {
		page := paginateCronJobs(nil, 1, 20)

		assert.Equal(t, 0, page.Total)
		assert.Empty(t, page.Items)
	})
}

// TestSortActions checks Action sorting by name ascending.
func TestSortActions(t *testing.T) {
	input := []contracts.ActionResponse{
		{Name: "action-b"},
		{Name: "action-a"},
		{Name: "action-c"},
	}

	sortActions(input)

	require.Len(t, input, 3)
	assert.Equal(t, "action-a", input[0].Name)
	assert.Equal(t, "action-b", input[1].Name)
	assert.Equal(t, "action-c", input[2].Name)
}

// TestPaginateActions checks slicing by page, total and the pageSize <= 0 scenario ("all").
func TestPaginateActions(t *testing.T) {
	input := []contracts.ActionResponse{
		{Name: "action-b"},
		{Name: "action-a"},
		{Name: "action-c"},
		{Name: "action-d"},
	}

	t.Run("pageSize <= 0 returns all", func(t *testing.T) {
		page := paginateActions(input, 0, 0)

		assert.Equal(t, 4, page.Total)
		require.Len(t, page.Items, 4)
		assert.Equal(t, "action-a", page.Items[0].Name)
		assert.Equal(t, "action-d", page.Items[3].Name)
	})

	t.Run("sorts by name and slices", func(t *testing.T) {
		page := paginateActions(input, 1, 2)

		assert.Equal(t, 4, page.Total)
		assert.Equal(t, 1, page.Page)
		assert.Equal(t, 2, page.PageSize)
		require.Len(t, page.Items, 2)
		assert.Equal(t, "action-a", page.Items[0].Name)
		assert.Equal(t, "action-b", page.Items[1].Name)
	})

	t.Run("second page", func(t *testing.T) {
		page := paginateActions(input, 2, 2)

		require.Len(t, page.Items, 2)
		assert.Equal(t, "action-c", page.Items[0].Name)
		assert.Equal(t, "action-d", page.Items[1].Name)
	})

	t.Run("page beyond range returns empty items but keeps total", func(t *testing.T) {
		page := paginateActions(input, 99, 20)

		assert.Equal(t, 4, page.Total)
		assert.Empty(t, page.Items)
	})

	t.Run("empty input", func(t *testing.T) {
		page := paginateActions(nil, 1, 20)

		assert.Equal(t, 0, page.Total)
		assert.Empty(t, page.Items)
	})
}
