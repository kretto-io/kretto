package health

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// MockComponent for testing
type MockComponent struct {
	name     string
	healthFn func(ctx context.Context) Status
}

func (m *MockComponent) Name() string {
	return m.name
}

func (m *MockComponent) CheckHealth(ctx context.Context) Status {
	if m.healthFn != nil {
		return m.healthFn(ctx)
	}
	return StatusHealthy
}

func setupTest(t *testing.T) *Manager {
	t.Helper()

	InitHealthManager()

	manager := GetHealthManager()

	return manager
}

// TestHealthManager_RegisterComponent checks registering a component in Manager:
// a repeated registration is rejected with an error, the component keeps StatusStarting.
//
// Route: Register component №1 -> Again register component №1 (error) -> Check status component = Starting
func TestHealthManager_RegisterComponent(t *testing.T) {
	hm := setupTest(t)

	comp1 := &MockComponent{name: "test1"}
	err := hm.RegisterComponent(comp1)
	assert.NoError(t, err)

	err = hm.RegisterComponent(comp1)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "already registered", "Component was already registered")

	status, exists := hm.GetStatus("test1")
	assert.True(t, exists, "Component must have been registered")
	assert.Equal(t, StatusStarting, status, "After registration the component gets StatusStarting")
}

// TestHealthManager_UpdateStatus checks updating a component status in Manager.
//
// Route: Register component -> Update status component -> Check status component = Healthy ->
// -> Update status non-existent component without error -> Check exist fake component
func TestHealthManager_UpdateStatus(t *testing.T) {
	hm := setupTest(t)

	comp := &MockComponent{name: "test"}
	hm.RegisterComponent(comp)

	hm.updateStatus("test", StatusHealthy)
	status, _ := hm.GetStatus("test")
	assert.Equal(t, StatusHealthy, status, "Status must be Healthy")

	hm.updateStatus("nonexistent", StatusHealthy)
	status, exists := hm.GetStatus("nonexistent")
	assert.False(t, exists, "Component does not exist")
}

// TestHealthManager_SetReady_Unhealthy_Paused checks sequential updates of the component
// status in Manager.
//
// Route: Register component -> Update status component -> Check status component = Ready -> Update status component ->
// -> Check status component = Unhealthy -> Update status component -> Check status component = Paused
func TestHealthManager_SetReady_Unhealthy_Paused(t *testing.T) {
	hm := setupTest(t)

	comp := &MockComponent{name: "test"}
	hm.RegisterComponent(comp)

	hm.SetReady("test")
	status, _ := hm.GetStatus("test")
	assert.Equal(t, StatusHealthy, status, "Status must be Healthy")

	hm.SetUnhealthy("test")
	status, _ = hm.GetStatus("test")
	assert.Equal(t, StatusUnhealthy, status, "Status must be Unhealthy")

	hm.SetPaused("test")
	status, _ = hm.GetStatus("test")
	assert.Equal(t, StatusPaused, status, "Status must be Paused")
}

// TestHealthManager_CheckComponent checks checking a component state with
// a custom function.
//
// Route: Register component -> Check state with custom function -> Check status component = Unhealthy
func TestHealthManager_CheckComponent(t *testing.T) {
	hm := setupTest(t)

	// Create a component with a custom check function
	comp := &MockComponent{
		name: "test",
		healthFn: func(ctx context.Context) Status {
			return StatusUnhealthy
		},
	}

	hm.RegisterComponent(comp)

	hm.checkComponent(context.Background(), "test")

	status, _ := hm.GetStatus("test")
	assert.Equal(t, StatusUnhealthy, status, "Status must be Unhealthy")
}

// TestHealthManager_GetAllStatuses checks getting the current state of all components.
//
// Route: Register component №1 and №2 -> Update status component №1 and №2 -> Get all statuses ->
// -> Check statuses component №1 and №2
func TestHealthManager_GetAllStatuses(t *testing.T) {
	hm := setupTest(t)

	comp1 := &MockComponent{name: "test1"}
	comp2 := &MockComponent{name: "test2"}
	hm.RegisterComponent(comp1)
	hm.RegisterComponent(comp2)

	hm.SetReady("test1")
	hm.SetUnhealthy("test2")

	statuses := hm.GetAllStatuses()

	assert.Equal(t, 2, len(statuses))
	assert.Equal(t, "healthy", statuses["test1"])
	assert.Equal(t, "unhealthy", statuses["test2"])
}

// TestHealthManager_GetStatus checks getting the current state of a component.
//
// Route: Register component -> Get status -> Check status component №1 = Starting ->
// -> Get status non-existent component
func TestHealthManager_GetStatus(t *testing.T) {
	hm := setupTest(t)

	comp := &MockComponent{name: "test"}
	hm.RegisterComponent(comp)

	// Existing component
	status, exists := hm.GetStatus("test")
	assert.True(t, exists)
	assert.Equal(t, StatusStarting, status)

	// Non-existent component
	_, exists = hm.GetStatus("nonexistent")
	assert.False(t, exists)
}

// TestHealthManager_CheckComponent_ReportsRegistration checks the public check
// of one component: the status is recomputed from its CheckHealth, and
// an unregistered component differs from an "unhealthy" one — ok=false
// (readyz turns this into "not registered yet" rather than a silent green).
//
// Route: Register component(unhealthy) -> CheckComponent -> (Unhealthy, true) ->
// -> CheckComponent("nonexistent") -> (StatusUnknown, false)
func TestHealthManager_CheckComponent_ReportsRegistration(t *testing.T) {
	hm := setupTest(t)

	hm.RegisterComponent(&MockComponent{
		name: "test1",
		healthFn: func(ctx context.Context) Status {
			return StatusUnhealthy
		},
	})

	status, ok := hm.CheckComponent(context.Background(), "test1")
	assert.True(t, ok, "A registered component must return ok=true")
	assert.Equal(t, StatusUnhealthy, status, "The status must come from the component's CheckHealth")

	storedStatus, _ := hm.GetStatus("test1")
	assert.Equal(t, StatusUnhealthy, storedStatus, "CheckComponent must update the stored status")

	status, ok = hm.CheckComponent(context.Background(), "nonexistent")
	assert.False(t, ok, "Unregistered component: ok=false (readyz distinguishes it from not ready)")
	assert.Equal(t, StatusUnknown, status)
}

// TestHealthManager_ShuttingDown checks the graceful shutdown flag: before SIGTERM
// it is false, after SetShuttingDown — true (readyz turns red, the pod leaves endpoints).
//
// Route: ShuttingDown() = false -> SetShuttingDown() -> ShuttingDown() = true
func TestHealthManager_ShuttingDown(t *testing.T) {
	hm := setupTest(t)

	assert.False(t, hm.ShuttingDown(), "Before SIGTERM the application is not in shutdown")

	hm.SetShuttingDown()
	assert.True(t, hm.ShuttingDown(), "After SetShuttingDown the flag must be raised")
}
