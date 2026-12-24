package controller

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/cache"
)

// ResourceSnapshot is the source of Job/Pod snapshots for the metrics collectors
type ResourceSnapshot interface {
	JobsSnapshot() ([]*batchv1.Job, bool)
	PodsSnapshot() ([]*corev1.Pod, bool)
}

// JobsSnapshot yields the Jobs from the watch cache of the Job controller informer
func (kc *KubernetesController) JobsSnapshot() ([]*batchv1.Job, bool) {
	if kc == nil || kc.jobController == nil || !kc.jobController.informer.HasSynced() {
		return nil, false
	}

	return snapshotObjects[batchv1.Job](kc.jobController.informer.GetIndexer()), true
}

// PodsSnapshot yields the pods from the watch cache of the pod controller informer
func (kc *KubernetesController) PodsSnapshot() ([]*corev1.Pod, bool) {
	if kc == nil || kc.podController == nil || !kc.podController.informer.HasSynced() {
		return nil, false
	}

	return snapshotObjects[corev1.Pod](kc.podController.informer.GetIndexer()), true
}

// snapshotObjects collects pointers to the informer objects
func snapshotObjects[T any](indexer cache.Indexer) []*T {
	objects := indexer.List()
	result := make([]*T, 0, len(objects))

	for _, object := range objects {
		if typed, ok := object.(*T); ok {
			result = append(result, typed)
		}
	}

	return result
}
