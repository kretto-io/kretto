package contracts

// List pagination parameters
const (
	// DefaultPage is the default page (1-based)
	DefaultPage = 1

	// DefaultPageSize is the default page size
	DefaultPageSize = 20

	// MaxPageSize is the largest allowed page size
	MaxPageSize = 100
)

// ErrorResponse is the error body of every non-2xx HTTP API response
type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message,omitempty"`
	Code    int    `json:"code,omitempty"`
	Reason  string `json:"reason,omitempty"`
}
