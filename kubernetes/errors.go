package k8s

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"syscall"

	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
)

// APICategory is the coarse category of Kubernetes API unavailability:
type APICategory string

const (
	// APICategoryTimeout: the request ran out of budget (client deadline, server timeout)
	APICategoryTimeout APICategory = "timeout"
	// APICategoryThrottled: the server asks to slow down (429)
	APICategoryThrottled APICategory = "throttled"
	// APICategoryServerUnavailable: the server or a called admission webhook is not serving
	APICategoryServerUnavailable APICategory = "server_unavailable"
	// APICategoryTransport: the API server was unreachable (dial/read, broken connection)
	APICategoryTransport APICategory = "transport"
)

// ClassifyAPIError returns the unavailability category, or "" when the class is different
func ClassifyAPIError(err error) APICategory {
	if err == nil {
		return ""
	}

	switch {
	case errors.Is(err, context.DeadlineExceeded), k8s_errors.IsTimeout(err), k8s_errors.IsServerTimeout(err):
		return APICategoryTimeout

	case k8s_errors.IsTooManyRequests(err):
		return APICategoryThrottled

	case k8s_errors.IsServiceUnavailable(err), k8s_errors.IsInternalError(err), k8s_errors.IsUnexpectedServerError(err):
		return APICategoryServerUnavailable
	}

	var netErr net.Error
	var urlErr *url.Error

	if errors.As(err, &netErr) || errors.As(err, &urlErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return APICategoryTransport
	}

	return ""
}

// IsTransientAPIError is the short form of ClassifyAPIError: "transient, retry"
func IsTransientAPIError(err error) bool {
	return ClassifyAPIError(err) != ""
}

// Terminal API failures: the domain packages (`dispatcher`, `worker`) do not import apimachinery
// directly, so every predicate lives here: the semantics and the k8s error version change in one
// place instead of spreading over the call sites.

// IsNotFound: the object is missing (terminal for a read; do not confuse with unavailability)
func IsNotFound(err error) bool { return k8s_errors.IsNotFound(err) }

// IsAlreadyExists: the object exists already (for admission it is a repeat, not a refusal)
func IsAlreadyExists(err error) bool { return k8s_errors.IsAlreadyExists(err) }

// IsManifestInvalid: the API validation rejected the object (schema, admission policy refusal)
func IsManifestInvalid(err error) bool { return k8s_errors.IsInvalid(err) }

// IsForbidden: a permissions or policy refusal (RBAC, our validator)
func IsForbidden(err error) bool { return k8s_errors.IsForbidden(err) }
