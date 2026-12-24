package contracts

// Auth methods: the method determines what a request is allowed to do
const (
	MethodSession = "session"
	MethodBearer  = "bearer"
)

// Identity is who performs the request: the method used and the name behind it.
// The name is the signed-in username for a session and the API client name from the Secret key
// (`bearer-token-<name>`) for a bearer token; an unsuffixed key gives an empty name
type Identity struct {
	Method   string `json:"method,omitempty"`
	Username string `json:"username,omitempty"`
}

// LoginRequest is the POST /api/v1/auth/login request body
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// LoginResponse is the POST /api/v1/auth/login response
type LoginResponse struct {
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username"`
}

// LogoutResponse is the POST /api/v1/auth/logout response
type LogoutResponse struct {
	Authenticated bool   `json:"authenticated"`
	LogoutURL     string `json:"logoutURL,omitempty"`
}

// AuthStatusResponse is the GET /api/v1/auth/status response
type AuthStatusResponse struct {
	Enabled       bool   `json:"enabled"`
	Authenticated bool   `json:"authenticated"`
	Method        string `json:"method,omitempty"`
	Username      string `json:"username,omitempty"`
}

// IsUI reports that the request came from the web console (session), not from an external system
func (i Identity) IsUI() bool {
	return i.Method == MethodSession
}
