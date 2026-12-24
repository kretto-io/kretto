package health

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
)

const (
	ComponentDispatcher    = "dispatcher"
	ComponentKubernetes    = "k8s_controller"
	ComponentHub           = "hub"
	ComponentWorkerManager = "worker_manager"
)

// ComponentHealth represents the health status of a single component.
type ComponentHealth struct {
	Name   string
	Status Status
}

// ComponentInterface defines the interface that components must implement for health checks.
type ComponentInterface interface {
	Name() string
	CheckHealth(ctx context.Context) Status
}

// Manager is responsible for tracking and managing the health status of registered components.
type Manager struct {
	mu           sync.RWMutex
	components   map[string]*ComponentHealth
	callbacks    map[string]ComponentInterface
	overall      Status
	shuttingDown atomic.Bool
}

// ManagerResponse represents the response structure for health manager status queries.
type ManagerResponse struct {
	Components map[string]string `yaml:"components" json:"components"`
	Overall    string            `yaml:"overall" json:"overall"`
}

var healthManager *Manager

// InitHealthManager initializes the global Health Manager instance.
func InitHealthManager() {
	healthManager = &Manager{
		components: make(map[string]*ComponentHealth),
		callbacks:  make(map[string]ComponentInterface),
		overall:    StatusStarting,
	}
}

// GetHealthManager returns the global Health Manager instance.
func GetHealthManager() *Manager {
	return healthManager
}

// RegisterComponent registers a new component for health monitoring.
func (hm *Manager) RegisterComponent(component ComponentInterface) error {
	hm.mu.Lock()
	defer hm.mu.Unlock()

	name := component.Name()
	if _, exists := hm.components[name]; exists {
		return fmt.Errorf("component %s already registered", name)
	}

	hm.components[name] = &ComponentHealth{
		Name:   name,
		Status: StatusStarting,
	}
	hm.callbacks[name] = component

	return nil
}

func (hm *Manager) updateStatus(name string, status Status) {
	hm.mu.Lock()
	defer hm.mu.Unlock()

	component, exists := hm.components[name]
	if !exists {
		return
	}

	if component.Status != status {
		component.Status = status
	}

	hm.recalculateOverallStatus()
}

// Ensure the overall status is Healthy only when every component is Healthy
// or Paused. Paused is treated as ready, because a deliberately paused
// worker must not take the whole pod out of readiness.
func (hm *Manager) recalculateOverallStatus() {
	if len(hm.components) == 0 {
		hm.overall = StatusStarting
		return
	}

	allHealthy := true

	for _, component := range hm.components {
		if component.Status != StatusHealthy && component.Status != StatusPaused {
			allHealthy = false
			break
		}
	}

	if allHealthy && len(hm.components) > 0 {
		hm.overall = StatusHealthy
	} else {
		hm.overall = StatusUnhealthy
	}
}

// SetReady marks a component as healthy.
func (hm *Manager) SetReady(name string) {
	hm.updateStatus(name, StatusHealthy)
}

// SetUnhealthy marks a component as unhealthy.
func (hm *Manager) SetUnhealthy(name string) {
	hm.updateStatus(name, StatusUnhealthy)
}

// SetPaused marks a component as paused.
func (hm *Manager) SetPaused(name string) {
	hm.updateStatus(name, StatusPaused)
}

func (hm *Manager) checkComponent(ctx context.Context, name string) {
	hm.mu.RLock()
	callback, exists := hm.callbacks[name]
	hm.mu.RUnlock()

	if !exists {
		return
	}

	status := callback.CheckHealth(ctx)
	hm.updateStatus(name, status)
}

// SetShuttingDown marks the manager as shutting down gracefully.
func (hm *Manager) SetShuttingDown() {
	hm.shuttingDown.Store(true)
}

// GetAllStatuses returns a map of component names to their health status strings.
func (hm *Manager) GetAllStatuses() map[string]string {
	hm.mu.RLock()
	defer hm.mu.RUnlock()

	result := make(map[string]string)
	for name, component := range hm.components {
		result[name] = component.Status.String()
	}

	return result
}

// GetOverallStatus returns the current overall health status.
func (hm *Manager) GetOverallStatus() Status {
	hm.mu.RLock()
	defer hm.mu.RUnlock()

	return hm.overall
}

// GetStatus returns the health status of a specific component.
func (hm *Manager) GetStatus(name string) (Status, bool) {
	hm.mu.RLock()
	defer hm.mu.RUnlock()

	component, ok := hm.components[name]
	if !ok {
		return StatusUnknown, false
	}

	return component.Status, true
}

// CheckComponent refreshes and returns the status of one component
func (hm *Manager) CheckComponent(ctx context.Context, name string) (Status, bool) {
	hm.mu.RLock()
	_, exists := hm.callbacks[name]
	hm.mu.RUnlock()

	if !exists {
		return StatusUnknown, false
	}

	hm.checkComponent(ctx, name)

	status, _ := hm.GetStatus(name)

	return status, true
}

// ShuttingDown reports whether a graceful shutdown was initiated (SIGTERM/SIGINT)
func (hm *Manager) ShuttingDown() bool {
	return hm.shuttingDown.Load()
}
