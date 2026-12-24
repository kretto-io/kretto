package admission

import (
	"context"

	"github.com/kretto-io/kretto/internal/actionrules"
	"github.com/kretto-io/kretto/internal/contracts"
	k8s "github.com/kretto-io/kretto/kubernetes"
)

// CounterSource is the current number of active Action tasks from the limiter.
type CounterSource interface {
	GetActionCounter(action string) (count int, known bool)
}

// Snapshot is the input of the admission rule: the Action configuration and the limiter counter.
type Snapshot struct {
	Action  contracts.ActionResponse
	Found   bool
	Counter int
	Known   bool

	// Err is an Action read failure other than "no Action": the caller classifies it (503 on
	// admission, a penalty-free retry in the worker).
	Err error
}

// LoadSnapshot reads the Action and the limiter counter: the single admission rule input for the
// API gate (dispatcher.AdmitJob) and the worker (worker.processTask), so they never gather the
// data differently and diverge in interpretation.
//
// A missing Action (NotFound) is a rule verdict (VerdictActionMissing) rather than an
// infrastructure failure, so it stays out of Err. Any other read error is returned as Err so the
// caller tells a transient unavailability from an "unrunnable task".
func LoadSnapshot(ctx context.Context, actions contracts.ActionReader, counters CounterSource, action string) Snapshot {
	snapshot := Snapshot{}

	snapshot.Counter, snapshot.Known = counters.GetActionCounter(action)

	switch resp, err := actions.GetAction(ctx, action); {
	case err == nil:
		snapshot.Action = resp
		snapshot.Found = true

	case k8s.IsNotFound(err):

	default:
		snapshot.Err = err
	}

	return snapshot
}

// Decide is the admission verdict for a snapshot.
func (s Snapshot) Decide() actionrules.Verdict {
	return actionrules.DecideAdmission(s.Found, s.Action.Spec, s.Counter, s.Known)
}
