package k8s

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	authnv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	conf "github.com/kretto-io/kretto/config"
)

// newRBACFakeClientset creates a fake client that answers self-reviews as if
// the ServiceAccount has exactly the passed set of namespace rules (SSRR)
// and any cluster-scoped permissions (SSAR) — those are checked by validateRBAC.
func newRBACFakeClientset(rules []authv1.ResourceRule) *k8sfake.Clientset {
	clientset := k8sfake.NewSimpleClientset()

	clientset.PrependReactor("create", "selfsubjectreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authnv1.SelfSubjectReview{}, nil
	})

	clientset.PrependReactor("create", "selfsubjectrulesreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectRulesReview{
			Status: authv1.SubjectRulesReviewStatus{ResourceRules: rules},
		}, nil
	})

	clientset.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectAccessReview{
			Status: authv1.SubjectAccessReviewStatus{Allowed: true},
		}, nil
	})

	return clientset
}

// rbacRulesWithoutLease returns rules covering all validateRBAC checks
// except leases (coordination.k8s.io). When a new check is added to validateRBAC,
// the corresponding rule must be added here.
func rbacRulesWithoutLease() []authv1.ResourceRule {
	return []authv1.ResourceRule{
		{
			APIGroups: []string{""},
			Resources: []string{"namespaces", "pods", "events", "secrets"},
			Verbs:     []string{"*"},
		},
		{
			APIGroups: []string{"batch"},
			Resources: []string{"jobs", "cronjobs"},
			Verbs:     []string{"*"},
		},
		{
			APIGroups: []string{"admissionregistration.k8s.io"},
			Resources: []string{"mutatingwebhookconfigurations", "validatingwebhookconfigurations"},
			Verbs:     []string{"*"},
		},
		{
			APIGroups: []string{"apps"},
			Resources: []string{"deployments", "replicasets"},
			Verbs:     []string{"*"},
		},
		{
			APIGroups: []string{"kretto.io"},
			Resources: []string{"actions", "actionexecutions", "actions/status", "actionexecutions/status"},
			Verbs:     []string{"*"},
		},
	}
}

// TestValidateRBAC_LeaderElectionLeases checks that the startup permission check
// requires access to leases (coordination.k8s.io) only with
// leader election enabled. Without the permissions client-go does not fail but retries creating
// the lease forever, so the error must appear at startup.
//
// Route: Kubernetes.LeaderElection + SelfSubjectRulesReview -> validateRBAC ->
//
//	LE on + no lease permissions -> "leases.coordination.k8s.io";
//	LE on + permissions present -> nil;
//	LE off + no permissions     -> nil (the check is not added)
func TestValidateRBAC_LeaderElectionLeases(t *testing.T) {
	withoutLease := rbacRulesWithoutLease()

	withLease := append(rbacRulesWithoutLease(), authv1.ResourceRule{
		APIGroups: []string{"coordination.k8s.io"},
		Resources: []string{"leases"},
		Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
	})

	tests := []struct {
		name           string
		leaderElection bool
		rules          []authv1.ResourceRule
		wantErr        string
	}{
		{
			name:           "leader election enabled, leases allowed",
			leaderElection: true,
			rules:          withLease,
		},
		{
			name:           "leader election enabled, leases denied",
			leaderElection: true,
			rules:          withoutLease,
			wantErr:        "leases.coordination.k8s.io",
		},
		{
			name:           "leader election disabled, leases not required",
			leaderElection: false,
			rules:          withoutLease,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := conf.Config
			conf.Config = &conf.Configuration{
				Kubernetes: conf.KubernetesConfiguration{
					Namespace:      "dispatcher",
					LeaderElection: tt.leaderElection,
				},
			}
			t.Cleanup(func() { conf.Config = old })

			err := validateRBAC(context.Background(), newRBACFakeClientset(tt.rules))

			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}
