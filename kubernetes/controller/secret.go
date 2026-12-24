package controller

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/workqueue"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/health"
)

const (
	kubeSecretComponentName string = "k8s_controller_secret"

	secretWatcherReconcileInterval = 10 * time.Second
)

type controllerSecret struct {
	sync.Mutex

	clientset kubernetes.Interface
	queue     workqueue.TypedRateLimitingInterface[string]

	ready  atomic.Bool
	logger log.Logger

	subscribers []SecretSubscriber

	watchers    map[string]watch.Interface
	cancelFuncs map[string]context.CancelFunc
}

var _ SecretSubscriber = (*certificates.Manager)(nil)
var _ SecretSubscriber = (*auth.Manager)(nil)

func newSecretEventHandler(clientset kubernetes.Interface, logger log.Logger, subscribers ...SecretSubscriber) *controllerSecret {
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	return &controllerSecret{
		clientset:   clientset,
		queue:       queue,
		logger:      logger.WithComponent(kubeSecretComponentName),
		subscribers: subscribers,
		watchers:    make(map[string]watch.Interface),
		cancelFuncs: make(map[string]context.CancelFunc),
	}
}

func (cs *controllerSecret) run(ctx context.Context, readyCh chan<- error) {
	system.GetWaitGroup().Add(1)
	healthManager := health.GetHealthManager()
	healthManager.RegisterComponent(cs)

	defer func() {
		cs.stopAllWatchers()
		system.GetWaitGroup().Done()
		cs.queue.ShutDown()
		cs.ready.Store(false)
		healthManager.SetUnhealthy(cs.Name())
	}()

	// Start the queue worker
	go wait.UntilWithContext(ctx, cs.runWorker, time.Second)

	// Start the watcher synchronizer
	go cs.syncWatchers(ctx)

	cs.ready.Store(true)
	healthManager.SetReady(cs.Name())
	readyCh <- nil

	cs.logger.DebugwCtx(ctx, "", "Secret controller initialized and ready")

	<-ctx.Done()
	cs.logger.DebugwCtx(ctx, "", "Shutting down Secret Event Handler")
}

// runWorker processes the queue events
func (cs *controllerSecret) runWorker(ctx context.Context) {
	for cs.processNextItem(ctx) {
	}
}

// processNextItem handles the next queue item
func (cs *controllerSecret) processNextItem(ctx context.Context) bool {
	key, quit := cs.queue.Get()
	if quit {
		return false
	}
	defer cs.queue.Done(key)

	err := cs.handleQueueItem(ctx, key)
	if err != nil {
		cs.logger.ErrorwCtx(ctx, "", "Failed to process queue item", "name", key, "error", err)
		cs.queue.AddRateLimited(key)
	} else {
		cs.queue.Forget(key)
	}

	return true
}

// handleQueueItem handles a queue item
func (cs *controllerSecret) handleQueueItem(ctx context.Context, name string) error {
	// Check whether anyone needs this Secret
	if !cs.isSecretWatched(name) {
		cs.logger.DebugwCtx(ctx, "", "Secret not watched by anyone, skipping", "name", name)

		return nil
	}

	secret, err := cs.clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			cs.logger.WarnwCtx(ctx, "", "Watched secret deleted", "secret", name)
			cs.notifySubscribersDeleted(ctx, name)

			return nil
		}

		return fmt.Errorf("failed to get secret %s: %w", name, err)
	}

	cs.notifySubscribersChanged(ctx, secret)

	return nil
}

func (cs *controllerSecret) isSecretWatched(name string) bool {
	for _, sub := range cs.subscribers {
		if sub.InterestedIn(name) {
			return true
		}
	}

	return false
}

func (cs *controllerSecret) notifySubscribersChanged(ctx context.Context, secret *corev1.Secret) {
	for _, sub := range cs.subscribers {
		if sub.InterestedIn(secret.Name) {
			sub.OnSecretChanged(ctx, secret)
		}
	}
}

func (cs *controllerSecret) notifySubscribersDeleted(ctx context.Context, name string) {
	for _, sub := range cs.subscribers {
		if sub.InterestedIn(name) {
			sub.OnSecretDeleted(ctx, name)
		}
	}
}

// syncWatchers periodically reconciles the watched Secret list with the config
func (cs *controllerSecret) syncWatchers(ctx context.Context) {
	// Run the first synchronization
	cs.reconcileWatchers(ctx)

	ticker := time.NewTicker(secretWatcherReconcileInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			cs.reconcileWatchers(ctx)

		case <-ctx.Done():
			return
		}
	}
}

// reconcileWatchers syncs the watchers with the current Secret list
func (cs *controllerSecret) reconcileWatchers(ctx context.Context) {
	// Collect every wanted Secret from all subscribers
	watchedMap := make(map[string]bool)
	for _, sub := range cs.subscribers {
		for _, name := range sub.GetWatchedSecretNames() {
			watchedMap[name] = true
		}
	}

	cs.Lock()

	// Stop the watchers of the Secrets gone from the config
	for name, watcher := range cs.watchers {
		if !watchedMap[name] {
			cs.logger.DebugwCtx(ctx, "", "Stopping watcher for unwatched secret", "name", name)

			watcher.Stop()
			if cancel, exists := cs.cancelFuncs[name]; exists {
				cancel()
				delete(cs.cancelFuncs, name)
			}
			delete(cs.watchers, name)
		}
	}

	// Start the watchers of the new Secrets
	starter := make([]string, 0, len(watchedMap))

	for name := range watchedMap {
		if _, exists := cs.watchers[name]; exists {
			continue
		}

		cs.logger.InfowCtx(ctx, "", "Starting watcher for secret", "name", name)

		if cs.startWatcherLocked(ctx, name) {
			starter = append(starter, name)
		}
	}
	cs.Unlock()

	for _, name := range starter {
		cs.queue.Add(name)
	}
}

// startWatcherLocked starts the watcher of one Secret
func (cs *controllerSecret) startWatcherLocked(ctx context.Context, name string) bool {
	watcherCtx, cancel := context.WithCancel(ctx)

	watcher, err := cs.clientset.CoreV1().Secrets(conf.Config.Kubernetes.Namespace).Watch(watcherCtx, metav1.ListOptions{
		FieldSelector: fmt.Sprintf("metadata.name=%s", name),
		Watch:         true,
	})

	if err != nil {
		cs.logger.ErrorwCtx(ctx, "", "Failed to start watching secret", "name", name, "error", err)
		cancel()

		return false
	}

	cs.watchers[name] = watcher
	cs.cancelFuncs[name] = cancel

	// Run the event handling in its own goroutine
	go cs.processEvents(watcherCtx, name, watcher)

	return true
}

// processEvents handles the events of one Secret watcher
func (cs *controllerSecret) processEvents(ctx context.Context, name string, watcher watch.Interface) {
	defer func() {
		cs.detachWatcher(name, watcher)
		cs.logger.DebugwCtx(ctx, "", "Event processor stopped for secret", "name", name)
	}()

	for {
		select {
		case event, ok := <-watcher.ResultChan():
			if !ok {
				cs.logger.WarnwCtx(ctx, "", "Watch channel closed, scheduling reconnect", "name", name)
				cs.queue.Add(name)

				return
			}

			if event.Type == watch.Error {
				cs.logger.WarnwCtx(ctx, "", "Watch error, scheduling reconnect", "name", name)
				cs.queue.Add(name)

				return
			}

			cs.handleWatchEvent(name, event)

		case <-ctx.Done():
			return
		}
	}
}

// handleWatchEvent handles one watcher event
func (cs *controllerSecret) handleWatchEvent(name string, event watch.Event) {
	if !cs.isSecretWatched(name) {
		return
	}

	switch event.Type {
	case watch.Added, watch.Modified:
		_, ok := event.Object.(*corev1.Secret)
		if !ok {
			cs.logger.ErrorwCtx(context.Background(), "", "Failed to cast object to Secret", "name", name)
			return
		}
		cs.logger.DebugwCtx(context.Background(), "", "Secret changed", "name", name, "event", event.Type)
		cs.queue.Add(name)

	case watch.Deleted:
		cs.logger.DebugwCtx(context.Background(), "", "Secret deleted", "name", name)
		cs.queue.Add(name)

	default:
		cs.logger.WarnwCtx(context.Background(), "", "Unknown watch event type", "name", name, "event", event.Type)
	}
}

// stopAllWatchers stops every active watcher
func (cs *controllerSecret) stopAllWatchers() {
	cs.Lock()
	defer cs.Unlock()

	cs.logger.InfowCtx(context.Background(), "", "Stopping all secret watchers", "count", len(cs.watchers))

	for name, watcher := range cs.watchers {
		watcher.Stop()
		if cancel, exists := cs.cancelFuncs[name]; exists {
			cancel()
		}
	}

	cs.watchers = make(map[string]watch.Interface)
	cs.cancelFuncs = make(map[string]context.CancelFunc)
}

// detachWatcher drops the record of a finished watcher so reconcile starts it again
func (cs *controllerSecret) detachWatcher(name string, watcher watch.Interface) {
	cs.Lock()
	defer cs.Unlock()

	current, exists := cs.watchers[name]
	if !exists || current != watcher {
		return
	}

	watcher.Stop()

	if cancel, exists := cs.cancelFuncs[name]; exists {
		cancel()
	}

	delete(cs.watchers, name)
	delete(cs.cancelFuncs, name)
}

// Name returns the component name used by the health checks
func (cs *controllerSecret) Name() string {
	return kubeSecretComponentName
}

// CheckHealth checks the component health
func (cs *controllerSecret) CheckHealth(ctx context.Context) health.Status {
	if !cs.ready.Load() {
		return health.StatusUnhealthy
	}

	return health.StatusHealthy
}
