package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// GroupName is the API group name for the Action CRD
	GroupName = "kretto.io"
)

var (
	// SchemaGroupVersion is the group version used to register these objects
	SchemaGroupVersion = schema.GroupVersion{
		Group:   GroupName,
		Version: "v1alpha1",
	}

	// SchemeBuilder is used to add go types to the GroupVersionKind scheme
	SchemeBuilder = runtime.NewSchemeBuilder(addToScheme)

	// AddToScheme adds the types in this group-version to the given scheme
	AddToScheme = SchemeBuilder.AddToScheme
)

func addToScheme(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(SchemaGroupVersion, &Action{}, &ActionList{}, &ActionExecution{}, &ActionExecutionList{})
	metav1.AddToGroupVersion(scheme, SchemaGroupVersion)

	return nil
}
