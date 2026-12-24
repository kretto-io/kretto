package actiondiff

import (
	"reflect"

	corev1 "k8s.io/api/core/v1"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
)

// ActionCRDDiff represents the changes of the Action CRD
type ActionCRDDiff struct {
	AddedAction   string      `json:"addedAction,omitempty"`
	RemovedAction string      `json:"removedAction,omitempty"`
	ChangedAction *ActionDiff `json:"changesAction,omitempty"`
}

// ActionDiff represents the field changes inside the Action CRD
type ActionDiff struct {
	Action        string      `json:"action"`
	SpecChanges   *specDiff   `json:"spec,omitempty"`
	ParamsChanges *paramsDiff `json:"params,omitempty"`
	CronChanges   *cronDiff   `json:"cron,omitempty"`
}

type specDiff struct {
	FieldChanges         []fieldChange   `json:"changedFields,omitempty"`
	InitContainerChanges []containerDiff `json:"initContainers,omitempty"`
	SidecarChanges       []containerDiff `json:"sidecars,omitempty"`
	ContainerChanges     []containerDiff `json:"container,omitempty"`
}

type paramsDiff struct {
	FieldChanges []fieldChange `json:"changedFields,omitempty"`
}

type cronDiff struct {
	FieldChanges []fieldChange `json:"changedFields,omitempty"`
}

type fieldChange struct {
	Field    string      `json:"field,omitempty"`
	Action   string      `json:"action"`
	OldValue interface{} `json:"old,omitempty"`
	NewValue interface{} `json:"new,omitempty"`
}

type containerDiff struct {
	Action        string        `json:"action"`
	ContainerName string        `json:"containerName,omitempty"`
	FieldChanges  []fieldChange `json:"fieldChanges,omitempty"`
}

func (d *ActionDiff) hasChanges() bool {
	return d.SpecChanges != nil || d.ParamsChanges != nil || d.CronChanges != nil
}

func (s *specDiff) hasChanges() bool {
	return len(s.FieldChanges) > 0 || len(s.InitContainerChanges) > 0 || len(s.SidecarChanges) > 0 || s.ContainerChanges != nil
}

func (p *paramsDiff) hasChanges() bool {
	return len(p.FieldChanges) > 0
}

func (c *cronDiff) hasChanges() bool {
	return len(c.FieldChanges) > 0
}

// CompareActions detects the changes between two Action states
func CompareActions(oldObj, newObj *actionv1.Action) *ActionCRDDiff {
	diff := &ActionCRDDiff{}

	// Check whether this is a new action
	if oldObj == nil && newObj != nil {
		diff.AddedAction = newObj.Name
		return diff
	}

	// Check whether the action was removed
	if oldObj != nil && newObj == nil {
		diff.RemovedAction = oldObj.Name
		return diff
	}

	actionDiff := &ActionDiff{}

	// Compare the Spec
	specDiff := compareSpecs(oldObj.Spec.Spec, newObj.Spec.Spec)
	if specDiff != nil && specDiff.hasChanges() {
		actionDiff.SpecChanges = specDiff
	}

	// Compare the Params
	paramsDiff := compareParams(oldObj.Spec.Params, newObj.Spec.Params)
	if paramsDiff != nil && paramsDiff.hasChanges() {
		actionDiff.ParamsChanges = paramsDiff
	}

	// Compare the Cron
	cronDiff := compareCron(oldObj.Spec.Cron, newObj.Spec.Cron)
	if cronDiff != nil && cronDiff.hasChanges() {
		actionDiff.CronChanges = cronDiff
	}

	if actionDiff.hasChanges() {
		actionDiff.Action = newObj.Name
		diff.ChangedAction = actionDiff
	}

	return diff
}

func compareSpecs(oldSpec, newSpec *actionv1.SpecConfig) *specDiff {
	if oldSpec == nil && newSpec == nil {
		return nil
	}

	diff := &specDiff{}

	// Compare the main container
	var oldContainers, newContainers []actionv1.Container
	if oldSpec.Container != nil {
		oldContainers = append(oldContainers, *oldSpec.Container)
	}

	if newSpec.Container != nil {
		newContainers = append(newContainers, *newSpec.Container)
	}

	containerDifference := compareContainers(oldContainers, newContainers)
	if len(containerDifference) > 0 {
		diff.ContainerChanges = containerDifference
	}

	// Compare the init containers
	initContainersDiff := compareContainers(getInitContainers(oldSpec), getInitContainers(newSpec))
	if len(initContainersDiff) > 0 {
		diff.InitContainerChanges = initContainersDiff
	}

	// Compare the sidecars
	sidecarDiff := compareContainers(getSidecars(oldSpec), getSidecars(newSpec))
	if len(sidecarDiff) > 0 {
		diff.SidecarChanges = sidecarDiff
	}

	addFieldChangeIfDifferent(&diff.FieldChanges, "activeDeadlineSeconds", getActiveDeadlineSeconds(oldSpec), getActiveDeadlineSeconds(newSpec))
	addFieldChangeIfDifferent(&diff.FieldChanges, "backoffLimit", getBackoffLimit(oldSpec), getBackoffLimit(newSpec))
	addFieldChangeIfDifferent(&diff.FieldChanges, "ttlSecondsAfterFinished", getTTLSecondsAfterFinished(oldSpec), getTTLSecondsAfterFinished(newSpec))
	addFieldChangeIfDifferent(&diff.FieldChanges, "terminationGracePeriodSeconds", getTerminationGracePeriodSeconds(oldSpec), getTerminationGracePeriodSeconds(newSpec))
	addFieldChangeIfDifferent(&diff.FieldChanges, "serviceAccountName", getServiceAccountName(oldSpec), getServiceAccountName(newSpec))

	// Compare the DNSConfig
	if dnsChanges := compareField("dnsConfig", getDNSConfig(oldSpec), getDNSConfig(newSpec)); len(dnsChanges) > 0 {
		diff.FieldChanges = append(diff.FieldChanges, dnsChanges...)
	}

	// Compare the NodeSelector
	if nodeSelectorChanges := compareField("nodeSelector", getNodeSelector(oldSpec), getNodeSelector(newSpec)); len(nodeSelectorChanges) > 0 {
		diff.FieldChanges = append(diff.FieldChanges, nodeSelectorChanges...)
	}

	// Compare the ImagePullSecrets
	addFieldChangeIfDifferent(&diff.FieldChanges, "imagePullSecrets", getImagePullSecrets(oldSpec), getImagePullSecrets(newSpec))

	// Compare the Volumes
	if volumeChanges := compareVolumes(getVolumes(oldSpec), getVolumes(newSpec)); len(volumeChanges) > 0 {
		diff.FieldChanges = append(diff.FieldChanges, volumeChanges...)
	}

	if networkPolicyChanges := compareField("networkPolicy", getNetworkPolicy(oldSpec), getNetworkPolicy(newSpec)); len(networkPolicyChanges) > 0 {
		diff.FieldChanges = append(diff.FieldChanges, networkPolicyChanges...)
	}

	if !diff.hasChanges() {
		return nil
	}

	return diff
}

func compareContainers(oldContainers, newContainers []actionv1.Container) []containerDiff {
	var diffs []containerDiff
	var defaults bool

	oldMap := make(map[string]actionv1.Container)
	newMap := make(map[string]actionv1.Container)

	for _, c := range oldContainers {
		if c.UID == "" {
			defaults = true
		}
		oldMap[c.UID] = c
	}

	for _, c := range newContainers {
		newMap[c.UID] = c
	}

	if !defaults {
		// Look for added containers
		for uid, container := range newMap {
			if _, exists := oldMap[uid]; !exists {
				diffs = append(diffs, containerDiff{
					Action:        "added",
					ContainerName: container.Name,
				})
			}
		}

		// Look for removed containers
		for uid, container := range oldMap {
			if _, exists := newMap[uid]; !exists {
				diffs = append(diffs, containerDiff{
					Action:        "removed",
					ContainerName: container.Name,
				})
			}
		}
	}

	// Look for changed containers
	for uid, newContainer := range newMap {
		if oldContainer, exists := oldMap[uid]; exists {
			changes := compareContainerFields(&oldContainer, &newContainer)
			if len(changes) > 0 {
				containerDiff := containerDiff{
					Action:       "modified",
					FieldChanges: changes,
				}

				if newContainer.Name == oldContainer.Name {
					containerDiff.ContainerName = newContainer.Name
				}

				diffs = append(diffs, containerDiff)
			}
		}
	}

	return diffs
}

func compareContainerFields(old, new *actionv1.Container) []fieldChange {
	var changes []fieldChange

	addFieldChangeIfDifferent(&changes, "name", old.Name, new.Name)
	addFieldChangeIfDifferent(&changes, "image", old.Image, new.Image)
	addFieldChangeIfDifferent(&changes, "command", old.Command, new.Command)
	addFieldChangeIfDifferent(&changes, "args", old.Args, new.Args)
	addFieldChangeIfDifferent(&changes, "imagePullPolicy", old.ImagePullPolicy, new.ImagePullPolicy)

	addFieldChangeIfModified(&changes, "env", old.Env, new.Env)
	addFieldChangeIfModified(&changes, "envFrom", old.EnvFrom, new.EnvFrom)
	addFieldChangeIfModified(&changes, "resources", old.Resources, new.Resources)
	addFieldChangeIfModified(&changes, "volumeMounts", old.VolumeMounts, new.VolumeMounts)

	return changes
}

func addFieldChangeIfDifferent(changes *[]fieldChange, field string, old, new interface{}) {
	oldIsNil := isNil(old)
	newIsNil := isNil(new)

	var action string
	var oldVal, newVal interface{}
	hasChange := false

	switch {
	case oldIsNil && !newIsNil:
		action = "added"
		newVal = new
		hasChange = true

	case !oldIsNil && newIsNil:
		action = "removed"
		oldVal = old
		hasChange = true

	case !oldIsNil && !newIsNil && !reflect.DeepEqual(old, new):
		if isSlice(old) && isSlice(new) {
			oldLen := reflect.ValueOf(old).Len()
			newLen := reflect.ValueOf(new).Len()

			if oldLen == 0 && newLen > 0 {
				action = "added"
				newVal = new
			} else if oldLen > 0 && newLen == 0 {
				action = "removed"
				oldVal = old
			} else {
				action = "modified"
				oldVal = old
				newVal = new
			}
		} else {
			action = "modified"
			oldVal = old
			newVal = new
		}
		hasChange = true
	}

	if hasChange {
		*changes = append(*changes, fieldChange{
			Field:    field,
			Action:   action,
			OldValue: oldVal,
			NewValue: newVal,
		})
	}
}

func compareParams(oldParams, newParams *actionv1.ParamsConfig) *paramsDiff {
	if oldParams == nil && newParams == nil {
		return nil
	}

	diff := &paramsDiff{}

	addFieldChangeIfDifferent(&diff.FieldChanges, "enabled", getParamsEnabled(oldParams), getParamsEnabled(newParams))
	addFieldChangeIfDifferent(&diff.FieldChanges, "limit", getParamsLimit(oldParams), getParamsLimit(newParams))
	addFieldChangeIfDifferent(&diff.FieldChanges, "manualRun", getParamsManualRun(oldParams), getParamsManualRun(newParams))

	// Compare the ExtractFields
	addFieldChangeIfDifferent(&diff.FieldChanges, "extractFields", getParamsExtractConfig(oldParams), getParamsExtractConfig(newParams))

	// Compare the TTL subfields
	addFieldChangeIfDifferent(&diff.FieldChanges, "ttl.maxItems", getParamsTTLMaxItems(oldParams), getParamsTTLMaxItems(newParams))
	addFieldChangeIfDifferent(&diff.FieldChanges, "ttl.maxAge", getParamsTTLMaxAge(oldParams), getParamsTTLMaxAge(newParams))

	// Compare the Completion
	if webhookChanges := compareField("completion.webhook", getParamsWebhook(oldParams), getParamsWebhook(newParams)); len(webhookChanges) > 0 {
		diff.FieldChanges = append(diff.FieldChanges, webhookChanges...)
	}

	if !diff.hasChanges() {
		return nil
	}

	return diff
}

func compareCron(oldCron, newCron *actionv1.CronConfig) *cronDiff {
	if oldCron == nil && newCron == nil {
		return nil
	}

	diff := &cronDiff{}

	addFieldChangeIfDifferent(&diff.FieldChanges, "schedule", getCronSchedule(oldCron), getCronSchedule(newCron))
	addFieldChangeIfDifferent(&diff.FieldChanges, "timeZone", getCronTimeZone(oldCron), getCronTimeZone(newCron))

	if !diff.hasChanges() {
		return nil
	}

	return diff
}

func getInitContainers(spec *actionv1.SpecConfig) []actionv1.Container {
	if spec == nil {
		return nil
	}

	return spec.InitContainers
}

func getSidecars(spec *actionv1.SpecConfig) []actionv1.Container {
	if spec == nil {
		return nil
	}

	return spec.Sidecars
}

func getActiveDeadlineSeconds(spec *actionv1.SpecConfig) int64 {
	if spec == nil {
		return 0
	}

	return spec.ActiveDeadlineSeconds
}

func getBackoffLimit(spec *actionv1.SpecConfig) int32 {
	if spec == nil {
		return actionrules.BackoffLimit
	}

	return *actionrules.BackoffLimitOrDefault(spec.BackoffLimit)
}

func getTTLSecondsAfterFinished(spec *actionv1.SpecConfig) int32 {
	if spec == nil {
		return 0
	}

	return spec.TTLSecondsAfterFinished
}

func getTerminationGracePeriodSeconds(spec *actionv1.SpecConfig) *int64 {
	if spec == nil {
		return nil
	}

	return spec.TerminationGracePeriodSeconds
}

func getNodeSelector(spec *actionv1.SpecConfig) map[string]string {
	if spec == nil {
		return nil
	}

	return spec.NodeSelector
}

func getImagePullSecrets(spec *actionv1.SpecConfig) []corev1.LocalObjectReference {
	if spec == nil {
		return nil
	}

	return spec.ImagePullSecrets
}

func getServiceAccountName(spec *actionv1.SpecConfig) string {
	if spec == nil {
		return ""
	}

	return spec.ServiceAccountName
}

func getDNSConfig(spec *actionv1.SpecConfig) *corev1.PodDNSConfig {
	if spec == nil {
		return nil
	}

	return spec.DNSConfig
}

func getVolumes(spec *actionv1.SpecConfig) []actionv1.Volume {
	if spec == nil {
		return nil
	}

	return spec.Volumes
}

func getNetworkPolicy(spec *actionv1.SpecConfig) *actionv1.NetworkPolicyConfig {
	if spec == nil {
		return nil
	}

	return spec.NetworkPolicy
}

func getParamsEnabled(params *actionv1.ParamsConfig) bool {
	if params == nil {
		return false
	}

	return params.Enabled
}

func getParamsLimit(params *actionv1.ParamsConfig) int32 {
	if params == nil {
		return 0
	}

	return params.Limit
}

func getParamsManualRun(params *actionv1.ParamsConfig) bool {
	if params == nil {
		return false
	}

	return params.ManualRun
}

func getParamsExtractConfig(params *actionv1.ParamsConfig) []actionv1.ExtractConfig {
	if params == nil {
		return nil
	}

	return params.ExtractFields
}

func getCronSchedule(cron *actionv1.CronConfig) string {
	if cron == nil {
		return ""
	}

	return cron.Schedule
}

func getCronTimeZone(cron *actionv1.CronConfig) string {
	if cron == nil {
		return ""
	}

	return cron.TimeZone
}

func getParamsTTLMaxItems(params *actionv1.ParamsConfig) int32 {
	if params == nil {
		return 0
	}

	return params.TTL.MaxItems
}

func getParamsTTLMaxAge(params *actionv1.ParamsConfig) actionv1.Duration {
	if params == nil {
		return actionv1.Duration{}
	}

	return params.TTL.MaxAge
}

func getParamsWebhook(params *actionv1.ParamsConfig) *actionv1.WebhookConfig {
	if params == nil {
		return nil
	}

	return params.Completion.Webhook
}

// compareVolumes compares the Volumes
func compareVolumes(old, new []actionv1.Volume) []fieldChange {
	return compareFieldWithEqual("volumes", old, new, compareInternalVolumes)
}

// compareInternalVolumes compares the Volumes content
func compareInternalVolumes(old, new []actionv1.Volume) bool {
	if len(old) != len(new) {
		return false
	}

	oldMap := make(map[string]actionv1.Volume)
	for _, vol := range old {
		oldMap[vol.Name] = vol
	}

	for _, newVol := range new {
		if oldVol, exists := oldMap[newVol.Name]; exists {
			if !reflect.DeepEqual(oldVol.VolumeSource, newVol.VolumeSource) {
				return false
			}
		} else {
			return false
		}
	}

	return true
}

func isNil(i interface{}) bool {
	if i == nil {
		return true
	}

	v := reflect.ValueOf(i)

	switch v.Kind() {
	case reflect.Slice, reflect.Ptr, reflect.Map:
		return v.IsNil()
	}

	return false
}

func isSlice(i interface{}) bool {
	if i == nil {
		return false
	}

	v := reflect.ValueOf(i)
	switch v.Kind() {
	case reflect.Array, reflect.Slice:
		return true
	}

	return false
}

// isEmptyValue reports an empty value: a nil pointer or an empty collection
func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}

	rv := reflect.ValueOf(v)

	switch rv.Kind() {
	case reflect.Ptr:
		return rv.IsNil()

	case reflect.Map, reflect.Slice, reflect.Array:
		return rv.Len() == 0
	}

	return false
}

// compareField builds a fieldChange for a field whose emptiness is a nil pointer or an empty
// map/slice
func compareField[T any](field string, old, new T) []fieldChange {
	return compareFieldWithEqual(field, old, new, func(a, b T) bool {
		return reflect.DeepEqual(a, b)
	})
}

// compareFieldWithEqual is compareField with a custom equality check
func compareFieldWithEqual[T any](field string, old, new T, equal func(a, b T) bool) []fieldChange {
	if equal(old, new) {
		return nil
	}

	change := fieldChange{Field: field}

	switch {
	case isEmptyValue(old) && !isEmptyValue(new):
		change.Action = "added"
		change.NewValue = new

	case !isEmptyValue(old) && isEmptyValue(new):
		change.Action = "removed"
		change.OldValue = old

	default:
		change.Action = "modified"
		change.OldValue = old
		change.NewValue = new
	}

	return []fieldChange{change}
}

// addFieldChangeIfModified adds a change only when the values differ
func addFieldChangeIfModified(changes *[]fieldChange, field string, old, new interface{}) {
	if !reflect.DeepEqual(old, new) {
		*changes = append(*changes, fieldChange{
			Field:    field,
			Action:   "modified",
			OldValue: old,
			NewValue: new,
		})
	}
}
