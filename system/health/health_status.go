package health

// Status represents the health status of a component or the overall system.
type Status int

const (
	// StatusUnknown indicates that the health status cannot be determined.
	StatusUnknown Status = iota

	// StatusStarting indicates that the component is in the process of starting up.
	StatusStarting

	// StatusHealthy indicates that the component is functioning correctly.
	StatusHealthy

	// StatusUnhealthy indicates that the component is not functioning correctly.
	StatusUnhealthy

	// StatusPaused indicates that the component is temporarily paused.
	StatusPaused
)

func (hs Status) String() string {
	switch hs {
	case StatusStarting:
		return "starting"

	case StatusHealthy:
		return "healthy"

	case StatusUnhealthy:
		return "unhealthy"

	case StatusPaused:
		return "paused"

	default:
		return "unknown"
	}
}
