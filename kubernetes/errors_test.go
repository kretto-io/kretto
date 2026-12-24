package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// timeoutErr — a minimal net.Error implementation (dial/read timeout on the transport to the API server).
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// TestClassifyAPIError — the single Kubernetes API error classifier. It decides whether admission
// returns 503 instead of fail-open, and the worker returns the message without an attempt penalty; terminal
// rejections must stay without a category.
func TestClassifyAPIError(t *testing.T) {
	statusErr := func(reason metav1.StatusReason) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Reason: reason}}
	}

	tests := []struct {
		name string
		err  error
		want APICategory
	}{
		{name: "nil", err: nil, want: ""},
		{name: "InternalError — webhook unavailable", err: statusErr(metav1.StatusReasonInternalError), want: APICategoryServerUnavailable},
		{name: "ServiceUnavailable", err: statusErr(metav1.StatusReasonServiceUnavailable), want: APICategoryServerUnavailable},
		{name: "ServerTimeout", err: statusErr(metav1.StatusReasonServerTimeout), want: APICategoryTimeout},
		{name: "Timeout", err: statusErr(metav1.StatusReasonTimeout), want: APICategoryTimeout},
		{name: "client deadline", err: fmt.Errorf("admission: %w", context.DeadlineExceeded), want: APICategoryTimeout},
		{name: "TooManyRequests", err: statusErr(metav1.StatusReasonTooManyRequests), want: APICategoryThrottled},
		{
			name: "wrapped InternalError (as from createKubernetesJob)",
			err:  fmt.Errorf("failed to create job in k8s: %w", statusErr(metav1.StatusReasonInternalError)),
			want: APICategoryServerUnavailable,
		},
		{name: "transport timeout", err: timeoutErr{}, want: APICategoryTransport},
		{name: "connection refused", err: fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED), want: APICategoryTransport},
		{name: "connection reset", err: fmt.Errorf("read: %w", syscall.ECONNRESET), want: APICategoryTransport},
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF, want: APICategoryTransport},
		{name: "Invalid — manifest defect", err: statusErr(metav1.StatusReasonInvalid), want: ""},
		{name: "Forbidden — policy rejection", err: statusErr(metav1.StatusReasonForbidden), want: ""},
		{name: "NotFound — terminal", err: apierrors.NewNotFound(schema.GroupResource{Resource: "actions"}, "a"), want: ""},
		{name: "ordinary error", err: errors.New("boom"), want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ClassifyAPIError(tt.err))
			assert.Equal(t, tt.want != "", IsTransientAPIError(tt.err), "IsTransientAPIError — shorthand for ClassifyAPIError")
		})
	}
}
