package controller

import (
	"context"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	conf "github.com/kretto-io/kretto/config"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// clientsetSnapshot — a ResourceSnapshot over a fake clientset: serves what is in the tracker,
// emulating the informer watch cache. For tests only: production reads informers directly.
type clientsetSnapshot struct {
	clientset kubernetes.Interface
	namespace string
	synced    bool
}

func newClientsetSnapshot(clientset kubernetes.Interface) *clientsetSnapshot {
	return &clientsetSnapshot{
		clientset: clientset,
		namespace: conf.Config.Kubernetes.Namespace,
		synced:    true,
	}
}

func (s *clientsetSnapshot) JobsSnapshot() ([]*batchv1.Job, bool) {
	if !s.synced {
		return nil, false
	}

	list, err := s.clientset.BatchV1().Jobs(s.namespace).List(context.Background(), metav1.ListOptions{
		LabelSelector: kube.OwnerLabelSelector,
	})
	if err != nil {
		return nil, false
	}

	jobs := make([]*batchv1.Job, 0, len(list.Items))
	for i := range list.Items {
		jobs = append(jobs, &list.Items[i])
	}

	return jobs, true
}

func (s *clientsetSnapshot) PodsSnapshot() ([]*corev1.Pod, bool) {
	if !s.synced {
		return nil, false
	}

	list, err := s.clientset.CoreV1().Pods(s.namespace).List(context.Background(), metav1.ListOptions{
		LabelSelector: kube.OwnerLabelSelector,
	})
	if err != nil {
		return nil, false
	}

	pods := make([]*corev1.Pod, 0, len(list.Items))
	for i := range list.Items {
		pods = append(pods, &list.Items[i])
	}

	return pods, true
}
