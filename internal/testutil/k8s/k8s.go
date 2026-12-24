package testutil_k8s

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"

	kube "github.com/kretto-io/kretto/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/event"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/contracts"
)

type TestK8s struct {
	Client *fake.Clientset
}

func NewTestK8s(t *testing.T) *TestK8s {
	t.Helper()

	return &TestK8s{
		Client: fake.NewClientset(),
	}
}

type MockJobHandler struct {
	Changes chan *contracts.JobStatusChange
}

type MockPodHandler struct {
	Changes chan *contracts.PodStatusChange
}

// MockSecretSubscriber is a test implementation of SecretSubscriber for unit tests.
//
// The mutex is required: the controller goroutine writes the events (watch → worker) while the
// test reads them from its own goroutine (assert.Eventually). Without it `go test -race` reports
// a DATA RACE on the maps.
type MockSecretSubscriber struct {
	mu sync.Mutex

	name           string
	interestedIn   map[string]bool
	changedSecrets map[string]*corev1.Secret
	deletedSecrets map[string]bool
}

func NewMockJobHandler() *MockJobHandler {
	return &MockJobHandler{
		Changes: make(chan *contracts.JobStatusChange, 100),
	}
}

func NewMockPodHandler() *MockPodHandler {
	return &MockPodHandler{
		Changes: make(chan *contracts.PodStatusChange, 100),
	}
}

// CreateCronJobForManualRun creates a test CronJob in the fake client for a manual run.
func CreateCronJobForManualRun(t *testing.T, clientset kubernetes.Interface, actionName string) {
	t.Helper()

	cronJob := &v1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cronjob-" + actionName,
			Namespace: conf.Config.Kubernetes.Namespace,
		},
		Spec: v1.CronJobSpec{
			Schedule: "*/5 * * * *",
			JobTemplate: v1.JobTemplateSpec{
				Spec: v1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers: []corev1.Container{
								{
									Name:  "main",
									Image: "alpine:latest",
								},
							},
						},
					},
				},
			},
		},
	}

	_, err := clientset.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).Create(context.Background(), cronJob, metav1.CreateOptions{})
	require.NoError(t, err)
}

// CollectGenericEventNames reads the expected number of events from the channel and returns
// the set of object names that reached the queue.
func CollectGenericEventNames(t *testing.T, ch chan event.GenericEvent, count int) map[string]bool {
	t.Helper()

	names := make(map[string]bool, count)
	for i := 0; i < count; i++ {
		select {
		case evt := <-ch:
			names[evt.Object.GetName()] = true

		case <-time.After(time.Second):
			t.Fatalf("expected %d events, got %d", count, i)
		}
	}

	return names
}

// NewMockSecretSubscriber creates the mock subscriber
func NewMockSecretSubscriber(name string, interested ...string) *MockSecretSubscriber {
	m := &MockSecretSubscriber{
		name:           name,
		interestedIn:   make(map[string]bool),
		changedSecrets: make(map[string]*corev1.Secret),
		deletedSecrets: make(map[string]bool),
	}

	for _, n := range interested {
		m.interestedIn[n] = true
	}

	return m
}

func (m *MockJobHandler) OnStatusChange(ctx context.Context, change *contracts.JobStatusChange) {
	m.Changes <- change
}

// PublishJobEvent implements statusengine.Publisher, so MockJobHandler can act as the publisher
// of the canonical engine events.
func (m *MockJobHandler) PublishJobEvent(change *contracts.JobStatusChange) {
	m.Changes <- change
}

func (m *MockJobHandler) Cleanup() {
	for len(m.Changes) > 0 {
		<-m.Changes
	}
}

func (m *MockPodHandler) OnStatusChange(ctx context.Context, change *contracts.PodStatusChange) {
	m.Changes <- change
}

func (m *MockPodHandler) Cleanup() {
	for len(m.Changes) > 0 {
		<-m.Changes
	}
}

func ComponentsJobEventHandlerTest(clientset kubernetes.Interface, startTime time.Time) (workqueue.TypedRateLimitingInterface[string], cache.SharedIndexInformer) {
	// Build a rate-limited queue for the event processing
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	informerFactory := informers.NewSharedInformerFactory(clientset, 0)
	informer := informerFactory.Batch().V1().Jobs().Informer()

	// Event handlers
	informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			key, err := cache.MetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
		UpdateFunc: func(oldObj interface{}, newObj interface{}) {
			oldJob := oldObj.(*v1.Job)
			newJob := newObj.(*v1.Job)

			// Drop an event that arrives with the same ResourceVersion
			if oldJob.ResourceVersion == newJob.ResourceVersion {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				queue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			// Reached when the object no longer exists in ETCD
			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
	})

	return queue, informer
}

func ComponentsPodEventHandlerTest(clientset kubernetes.Interface) (workqueue.TypedRateLimitingInterface[string], cache.SharedIndexInformer) {
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	informerFactory := informers.NewSharedInformerFactory(clientset, 0)
	informer := informerFactory.Core().V1().Pods().Informer()

	informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			pod := obj.(*corev1.Pod)
			// Keep only the pods owned by a Job
			if !isJobPod(pod) {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldPod := oldObj.(*corev1.Pod)
			newPod := newObj.(*corev1.Pod)

			if oldPod.ResourceVersion == newPod.ResourceVersion {
				return
			}

			if !isJobPod(newPod) {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				queue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			pod, ok := obj.(*corev1.Pod)
			if !ok {
				tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
				if !ok {
					return
				}

				pod, ok = tombstone.Obj.(*corev1.Pod)
				if !ok {
					return
				}
			}

			if !isJobPod(pod) {
				return
			}

			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
	})

	return queue, informer
}

func ComponentsCronJobEventHandlerTest(clientset kubernetes.Interface) (workqueue.TypedRateLimitingInterface[string], cache.SharedIndexInformer) {
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	informerFactory := informers.NewSharedInformerFactory(clientset, 0)
	informer := informerFactory.Batch().V1().CronJobs().Informer()

	informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldCronJob := oldObj.(*v1.CronJob)
			newCronJob := newObj.(*v1.CronJob)

			if oldCronJob.ResourceVersion == newCronJob.ResourceVersion {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err != nil {
				queue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
	})

	return queue, informer
}

// ComponentsNetworkPolicyEventHandlerTest assembles the queue and the NetworkPolicy informer for
// the networkpolicy controller tests (no label filter, so the fake client sees the objects)
func ComponentsNetworkPolicyEventHandlerTest(clientset kubernetes.Interface) (workqueue.TypedRateLimitingInterface[string], cache.SharedIndexInformer) {
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	informerFactory := informers.NewSharedInformerFactory(clientset, 0)
	informer := informerFactory.Networking().V1().NetworkPolicies().Informer()

	informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(oldObj, newObj interface{}) {
			oldPolicy := oldObj.(*networkingv1.NetworkPolicy)
			newPolicy := newObj.(*networkingv1.NetworkPolicy)

			if oldPolicy.ResourceVersion == newPolicy.ResourceVersion {
				return
			}

			key, err := cache.MetaNamespaceKeyFunc(newObj)
			if err == nil {
				queue.Add(key)
			}
		},
		DeleteFunc: func(obj interface{}) {
			key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
			if err == nil {
				queue.Add(key)
			}
		},
	})

	return queue, informer
}

func isJobPod(pod *corev1.Pod) bool {
	if !kube.IsOwner(pod.Labels) {
		return false
	}

	for _, owner := range pod.OwnerReferences {
		if owner.APIVersion == "batch/v1" && owner.Kind == "Job" {
			return true
		}
	}

	return false
}

func (t *TestK8s) Cleanup() {
	t.Client.BatchV1().Jobs(conf.Config.Kubernetes.Namespace).DeleteCollection(context.Background(), metav1.DeleteOptions{}, metav1.ListOptions{})
	t.Client.CoreV1().Pods(conf.Config.Kubernetes.Namespace).DeleteCollection(context.Background(), metav1.DeleteOptions{}, metav1.ListOptions{})
	t.Client.BatchV1().CronJobs(conf.Config.Kubernetes.Namespace).DeleteCollection(context.Background(), metav1.DeleteOptions{}, metav1.ListOptions{})
}

// InterestedIn reports whether the subscriber watches the Secret
func (m *MockSecretSubscriber) InterestedIn(name string) bool {
	return m.interestedIn[name]
}

// OnSecretChanged records a Secret change
func (m *MockSecretSubscriber) OnSecretChanged(ctx context.Context, secret *corev1.Secret) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.changedSecrets[secret.Name] = secret
}

// OnSecretDeleted records a Secret deletion
func (m *MockSecretSubscriber) OnSecretDeleted(ctx context.Context, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.deletedSecrets[name] = true
}

// GetWatchedSecretNames returns the watched Secret names
func (m *MockSecretSubscriber) GetWatchedSecretNames() []string {
	names := make([]string, 0, len(m.interestedIn))
	for name := range m.interestedIn {
		names = append(names, name)
	}

	return names
}

// WasNotifiedAboutChange reports whether a change notification happened
func (m *MockSecretSubscriber) WasNotifiedAboutChange(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.changedSecrets[name] != nil
}

// WasNotifiedAboutDelete reports whether a deletion notification happened
func (m *MockSecretSubscriber) WasNotifiedAboutDelete(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.deletedSecrets[name]
}

// GetChangedSecretData returns the data of the changed Secret
func (m *MockSecretSubscriber) GetChangedSecretData(name string) map[string][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()

	if s := m.changedSecrets[name]; s != nil {
		return s.Data
	}

	return nil
}

// Reset clears the mock state
func (m *MockSecretSubscriber) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.changedSecrets = make(map[string]*corev1.Secret)
	m.deletedSecrets = make(map[string]bool)
}
