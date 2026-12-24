package manager

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStandbyReady checks the readiness check from the leader election point of view:
// without a lease the pod must be NotReady (otherwise the Service sends API traffic to it instead of
// the active pod), with leader election disabled the check does not apply.
//
// Route: StandbyReady(elected, leaderElection) ->
//
//	LE off                -> nil;
//	LE on + no lease      -> ErrStandbyWaitingLease (pod NotReady);
//	LE on + lease acquired -> nil
func TestStandbyReady(t *testing.T) {
	standby := make(chan struct{})
	acquired := make(chan struct{})
	close(acquired)

	tests := []struct {
		name           string
		elected        <-chan struct{}
		leaderElection bool
		wantErr        error
	}{
		{name: "leader election disabled", elected: standby, leaderElection: false, wantErr: nil},
		{name: "standby: lease not acquired", elected: standby, leaderElection: true, wantErr: ErrStandbyWaitingLease},
		{name: "leader: lease acquired", elected: acquired, leaderElection: true, wantErr: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := StandbyReady(tt.elected, tt.leaderElection)

			if tt.wantErr == nil {
				require.NoError(t, err)

				return
			}

			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}
