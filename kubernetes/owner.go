package k8s

import (
	"fmt"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

// The owner label is a contract between whoever creates objects (PrepareJob, PrepareCronJob,
// PrepareNetworkPolicy, webhook configs) and whoever looks them up later (manager cache
// selectors, controller predicates, lister and collector LISTs, cleanup on start and stop).
//
// The value is the product name `kretto`. Backward compatibility with the pre-rename value is
// **not** supported: objects labeled with it are invisible to this version. When migrating from
// the previous version they must be relabeled or deleted.
//
// Note: the label value is NOT the deployment name. The product may be rolled out into a
// cluster under any release name (a pre-rename release name included); the label does not
// depend on it and stays the product name.
//
// Literals elsewhere in the code are forbidden: TestOwnerLabel_NoLiterals checks this.
const (
	// OwnerLabelKey is the key of the owner label
	OwnerLabelKey = "owner"

	// OwnerLabelValue is the label value: everything the service creates carries it
	OwnerLabelValue = "kretto"

	// OwnerLabelSelector is the selector for ListOptions.LabelSelector
	OwnerLabelSelector = OwnerLabelKey + "=" + OwnerLabelValue
)

// ownerLabelSelectorSet is OwnerLabelSelector as a labels.Selector. It is built from a
// requirement rather than by parsing the string: the key and value are package constants.
var ownerLabelSelectorSet = mustOwnerLabelSelector()

func mustOwnerLabelSelector() labels.Selector {
	requirement, err := labels.NewRequirement(OwnerLabelKey, selection.Equals, []string{OwnerLabelValue})
	if err != nil {
		// Unreachable: the key and value are constants. Panicking at startup keeps a typo in a
		// constant from becoming a selector that silently matches nothing.
		panic(fmt.Sprintf("k8s: invalid owner label requirement: %v", err))
	}

	return labels.NewSelector().Add(*requirement)
}

// OwnerLabelSelectorSet returns the selector for the APIs that take a labels.Selector rather
// than a string: client.MatchingLabelsSelector and cache.ByObject.Label.
func OwnerLabelSelectorSet() labels.Selector {
	return ownerLabelSelectorSet
}

// OwnerLabels returns the owner labels of a new object. Every call returns a fresh map so the
// caller may add its own labels to it.
func OwnerLabels() map[string]string {
	return map[string]string{OwnerLabelKey: OwnerLabelValue}
}

// IsOwner reports whether the object belongs to the service by the owner label.
func IsOwner(objectLabels map[string]string) bool {
	return objectLabels[OwnerLabelKey] == OwnerLabelValue
}
