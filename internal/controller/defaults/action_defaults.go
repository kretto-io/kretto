package defaults

import (
	"fmt"
	"reflect"

	"k8s.io/apimachinery/pkg/util/uuid"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/internal/actionrules"
)

// ApplyActionDefaults fills the Action with the default values. Used both in the Defaulter and
// in the startup migration
func ApplyActionDefaults(newAction, oldAction *actionv1.Action) bool {
	needsUpdate := false

	d := actionrules.Static()
	if conf.Config != nil {
		if conf.Config.Kubernetes.TTLActionExecutionMaxAge > 0 {
			d.TTLMaxAge = conf.Config.Kubernetes.TTLActionExecutionMaxAge
		}

		if conf.Config.Kubernetes.TTLActionExecutionMaxItems > 0 {
			d.TTLMaxItems = int32(conf.Config.Kubernetes.TTLActionExecutionMaxItems)
		}
	}

	beforeSpec := newAction.Spec.DeepCopy()
	d.Apply(newAction)

	if !reflect.DeepEqual(*beforeSpec, newAction.Spec) {
		needsUpdate = true
	}

	// The main container
	if newAction.Spec.Spec != nil && newAction.Spec.Spec.Container != nil {
		needsUpdate = applyContainerDefaults(newAction.Spec.Spec.Container, getOldMainContainer(oldAction)) || needsUpdate
	}

	// Name the init containers
	if newAction.Spec.Spec != nil && len(newAction.Spec.Spec.InitContainers) > 0 {
		oldInitContainers := getOldInitContainers(oldAction)

		for i := range newAction.Spec.Spec.InitContainers {
			newContainer := &newAction.Spec.Spec.InitContainers[i]

			// Look up the matching old container by UID
			var oldContainer *actionv1.Container
			if newContainer.UID != "" {
				if old, exists := oldInitContainers[newContainer.UID]; exists {
					oldContainer = old
				}
			}

			needsUpdate = applyInitContainerDefaults(newContainer, oldContainer, i) || needsUpdate
		}
	}

	// Name the sidecar containers
	if newAction.Spec.Spec != nil && len(newAction.Spec.Spec.Sidecars) > 0 {
		oldSidecars := getOldSidecars(oldAction)

		for i := range newAction.Spec.Spec.Sidecars {
			newContainer := &newAction.Spec.Spec.Sidecars[i]

			var oldContainer *actionv1.Container
			if newContainer.UID != "" {
				if old, exists := oldSidecars[newContainer.UID]; exists {
					oldContainer = old
				}
			}

			needsUpdate = applySidecarDefaults(newContainer, oldContainer, i) || needsUpdate
		}
	}

	// manualRun matters for a CronJob only
	if newAction.Spec.Cron == nil || newAction.Spec.Cron.Schedule == "" {
		if newAction.Spec.Params.ManualRun {
			newAction.Spec.Params.ManualRun = false
			needsUpdate = true
		}
	}

	return needsUpdate
}

// applyContainerDefaults fills the main container defaults
func applyContainerDefaults(newContainer, oldContainer *actionv1.Container) bool {
	needsUpdate := false

	// Assign the UID
	if newContainer.UID == "" {
		newContainer.UID = generateUID()

		needsUpdate = false
	}

	// Assign the container name
	if newContainer.Name == "" {
		// Reuse the name of the old container when there is one
		if oldContainer != nil && oldContainer.Name != "" {
			newContainer.Name = oldContainer.Name
		} else {
			newContainer.Name = GetDefaultMainContainerName()
		}
		needsUpdate = true
	}

	return needsUpdate
}

// applyInitContainerDefaults fills the init container defaults
func applyInitContainerDefaults(newContainer, oldContainer *actionv1.Container, index int) bool {
	needsUpdate := false

	// Assign the UID
	if newContainer.UID == "" {
		newContainer.UID = generateUID()
		needsUpdate = false
	}

	if newContainer.Name == "" {
		if oldContainer != nil && oldContainer.Name != "" {
			newContainer.Name = oldContainer.Name
		} else {
			newContainer.Name = fmt.Sprintf("init-container-%d", index)
		}
		needsUpdate = true
	}

	return needsUpdate
}

// applySidecarDefaults fills the sidecar defaults
func applySidecarDefaults(newContainer, oldContainer *actionv1.Container, index int) bool {
	needsUpdate := false

	// Assign the UID
	if newContainer.UID == "" {
		newContainer.UID = generateUID()
		needsUpdate = false
	}

	if newContainer.Name == "" {
		if oldContainer != nil && oldContainer.Name != "" {
			newContainer.Name = oldContainer.Name
		} else {
			newContainer.Name = fmt.Sprintf("sidecar-%d", index)
		}
		needsUpdate = true
	}

	return needsUpdate
}

// getOldMainContainer returns the main container of the old object
func getOldMainContainer(oldAction *actionv1.Action) *actionv1.Container {
	if oldAction == nil || oldAction.Spec.Spec == nil {
		return nil
	}

	return oldAction.Spec.Spec.Container
}

// getOldInitContainers maps the init containers of the old object by container UID
func getOldInitContainers(oldAction *actionv1.Action) map[string]*actionv1.Container {
	if oldAction == nil || oldAction.Spec.Spec == nil {
		return make(map[string]*actionv1.Container)
	}

	containersMap := make(map[string]*actionv1.Container)
	for i := range oldAction.Spec.Spec.InitContainers {
		container := &oldAction.Spec.Spec.InitContainers[i]
		if container.UID != "" {
			containersMap[container.UID] = container
		}
	}

	return containersMap
}

// getOldSidecars maps the sidecars of the old object by container UID
func getOldSidecars(oldAction *actionv1.Action) map[string]*actionv1.Container {
	if oldAction == nil || oldAction.Spec.Spec == nil {
		return make(map[string]*actionv1.Container)
	}

	containersMap := make(map[string]*actionv1.Container)
	for i := range oldAction.Spec.Spec.Sidecars {
		container := &oldAction.Spec.Spec.Sidecars[i]
		if container.UID != "" {
			containersMap[container.UID] = container
		}
	}

	return containersMap
}

// GetDefaultMainContainerName returns the default container name
func GetDefaultMainContainerName() string {
	return "main-container"
}

// generateUID generates a unique container identifier
func generateUID() string {
	return string(uuid.NewUUID())
}
