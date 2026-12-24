package dispatcher

import (
	"sort"

	"github.com/kretto-io/kretto/internal/contracts"
)

// sortActionExecutions sorts the list deterministically: newest first (start_time desc) and by
// name ascending when start_time is equal or missing.
func sortActionExecutions(result []contracts.ActionExecutionResponse) {
	sort.SliceStable(result, func(i, j int) bool {
		a, b := result[i], result[j]

		if a.StartTime != nil && b.StartTime != nil && !a.StartTime.Time.Equal(b.StartTime.Time) {
			return a.StartTime.Time.After(b.StartTime.Time)
		}

		if a.StartTime != nil && b.StartTime == nil {
			return true
		}

		if a.StartTime == nil && b.StartTime != nil {
			return false
		}

		return a.Name < b.Name
	})
}

// paginateActionExecutions sorts the ActionExecution list and cuts a page out of it.
func paginateActionExecutions(result []contracts.ActionExecutionResponse, page, pageSize int) contracts.ActionExecutionPage {
	items, total, p, ps := paginate(result, sortActionExecutions, page, pageSize, false)

	return contracts.ActionExecutionPage{
		Items:    items,
		Total:    total,
		Page:     p,
		PageSize: ps,
	}
}

// sortJobs sorts the list deterministically: newest first (started_at desc), not started ones
// (zero time) last, by name when equal
func sortJobs(result []contracts.JobResponse) {
	sort.SliceStable(result, func(i, j int) bool {
		a, b := result[i], result[j]

		aZero := a.StartedAt == nil || a.StartedAt.IsZero()
		bZero := b.StartedAt == nil || b.StartedAt.IsZero()

		if !aZero && !bZero && !a.StartedAt.Equal(*b.StartedAt) {
			return a.StartedAt.After(*b.StartedAt)
		}

		if !aZero && bZero {
			return true
		}

		if aZero && !bZero {
			return false
		}

		return a.Name < b.Name
	})
}

// paginateJobs sorts the Job list and cuts a page out of it.
// pageSize <= 0 means "return everything" (used by internal consumers such as the limiter)
func paginateJobs(result []contracts.JobResponse, page, pageSize int) contracts.JobPage {
	items, total, p, ps := paginate(result, sortJobs, page, pageSize, true)

	return contracts.JobPage{
		Items:    items,
		Total:    total,
		Page:     p,
		PageSize: ps,
	}
}

// sortCronJobs sorts the CronJob list by name ascending
func sortCronJobs(result []contracts.CronJobResponse) {
	sort.SliceStable(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
}

// sortActions sorts the Action list by name ascending
func sortActions(result []contracts.ActionResponse) {
	sort.SliceStable(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
}

// paginateCronJobs sorts the CronJob list and cuts a page out of it
func paginateCronJobs(result []contracts.CronJobResponse, page, pageSize int) contracts.CronJobPage {
	items, total, p, ps := paginate(result, sortCronJobs, page, pageSize, false)

	return contracts.CronJobPage{
		Items:    items,
		Total:    total,
		Page:     p,
		PageSize: ps,
	}
}

// paginateActions sorts the Action list and cuts a page out of it
func paginateActions(result []contracts.ActionResponse, page, pageSize int) contracts.ActionPage {
	items, total, p, ps := paginate(result, sortActions, page, pageSize, true)

	return contracts.ActionPage{
		Items:    items,
		Total:    total,
		Page:     p,
		PageSize: ps,
	}
}

// slicePage cuts a page (1-based) of pageSize out of the already sorted items slice
func slicePage[T any](items []T, page, pageSize int) []T {
	total := len(items)

	start := (page - 1) * pageSize
	if start > total {
		start = total
	}

	end := start + pageSize
	if end > total {
		end = total
	}

	out := make([]T, 0, end-start)

	return append(out, items[start:end]...)
}

func normalizePagination(page, pageSize int) (int, int) {
	if page < contracts.DefaultPage {
		page = contracts.DefaultPage
	}

	if pageSize < 1 {
		pageSize = contracts.DefaultPageSize
	} else if pageSize > contracts.MaxPageSize {
		pageSize = contracts.MaxPageSize
	}

	return page, pageSize
}

// paginate sorts items, normalizes page/pageSize and cuts the page. allowAll: pageSize <= 0
// means "return everything" (internal consumers)
func paginate[T any](items []T, sortFn func([]T), page, pageSize int, allowAll bool) (pageItems []T, total, p, ps int) {
	sortFn(items)
	total = len(items)

	if allowAll && pageSize <= 0 {
		return items, total, contracts.DefaultPage, total
	}

	p, ps = normalizePagination(page, pageSize)

	return slicePage(items, p, ps), total, p, ps
}
