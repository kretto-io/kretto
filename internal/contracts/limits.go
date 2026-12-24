package contracts

// LimitRejectionReason is the machine-readable capacity refusal: why an execution got no pods
type LimitRejectionReason string

const (
	// LimitRejectionNone means capacity is available
	LimitRejectionNone LimitRejectionReason = ""
	// LimitRejectionUnknownAction means the limiter does not know the Action
	LimitRejectionUnknownAction LimitRejectionReason = "unknown_action"
	// LimitRejectionActionLimit means the Action pod ceiling (params.limit) is exhausted
	LimitRejectionActionLimit LimitRejectionReason = "action_limit"
	// LimitRejectionGlobalLimit means the platform pod ceiling (--kretto-max-total-pods) is exhausted
	LimitRejectionGlobalLimit LimitRejectionReason = "global_limit"
)

// LimitRejection carries the capacity refusal and the numbers for diagnosis: pods requested,
// the effective limit and how much is taken
type LimitRejection struct {
	Reason      LimitRejectionReason
	Requested   int
	ActionLimit int32
	ActionPods  int
	GlobalLimit int32
	TotalPods   int
}

// LimiterDebug is the limiter snapshot for GET /debug/limiter: per-Action usage and the global ceiling
type LimiterDebug struct {
	PodsUsed     int                  `json:"podsUsed" yaml:"podsUsed"`
	MaxTotalPods int32                `json:"maxTotalPods" yaml:"maxTotalPods"`
	Actions      []LimiterDebugAction `json:"actions" yaml:"actions"`
}

// LimiterDebugAction is one snapshot row: pods taken, the effective limit (0 means no limit)
// and the number of executions holding capacity
type LimiterDebugAction struct {
	Action     string `json:"action" yaml:"action"`
	PodsUsed   int    `json:"podsUsed" yaml:"podsUsed"`
	Limit      int32  `json:"limit" yaml:"limit"`
	Executions int    `json:"executions" yaml:"executions"`
}
