package testutil

import (
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// NewFakeClientBuilder is the single place that creates the fake client in tests.
//
// It enables a global resourceVersion counter: without it the fake computes the version per
// object and every created object gets RV=1, so checks that "the object changed" by RV lie.
// With the option the versions are unique and monotonic, like the etcd revision in the apiserver.
//
// The caller adds its own options afterwards: WithScheme, WithObjects/WithRuntimeObjects,
// WithStatusSubresource, WithIndex, WithInterceptorFuncs.
//
// A direct fake.NewClientBuilder() call outside this file is forbidden by a scanner test
// TestFakeClient_NewClientBuilderOnlyInHelper (internal/testutil/fakeclient_test.go).
func NewFakeClientBuilder() *fake.ClientBuilder {
	return fake.NewClientBuilder().WithGlobalResourceVersionCounter()
}
