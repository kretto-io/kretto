package statusengine

import (
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
)

// failedCreateReason is the Reason of a k8s event signalling a pod creation error
const failedCreateReason = "FailedCreate"

// failedCreateReasonCategories are the stable categories of a FailedCreate reason
var failedCreateReasonCategories = []struct {
	substr   string
	category string
}{
	{"service account", "ServiceAccountNotFound"},
	{"quota", "QuotaExceeded"},
	{"admission webhook", "DeniedByAdmission"},
}

// jobProposal maps a Job object to the proposed status
func jobProposal(job *batchv1.Job) contracts.JobStatus {
	return contracts.GetJobStatus(job, "")
}

// podProposal maps a pod status to the proposed Job status.
func podProposal(pod *corev1.Pod) (status contracts.JobStatus, reason string, ok bool) {
	st, reason, _ := kube.GetPodStatus(pod)

	switch st {
	case kube.PodInitContainerRunning:
		return contracts.JobRunningInit, reason, true

	case kube.PodInitContainerWithError:
		return contracts.JobFailedInit, reason, true

	case kube.PodPending:
		return contracts.JobPending, reason, true

	case kube.PodPendingWithError:
		return contracts.JobPendingError, reason, true

	case kube.PodRunning:
		return contracts.JobRunning, reason, true

	default:
		return "", reason, false
	}
}

// eventProposal maps a FailedCreate event to the proposed Job status
func eventProposal(event *corev1.Event) (status contracts.JobStatus, reason string, ok bool) {
	if event == nil || event.Reason != failedCreateReason || event.InvolvedObject.Kind != "Job" {
		return "", "", false
	}

	return contracts.JobFailedCreate, classifyFailedCreateReason(event.Message), true
}

// classifyFailedCreateReason extracts the stable reason category from a FailedCreate message
func classifyFailedCreateReason(message string) string {
	lower := strings.ToLower(message)

	for _, c := range failedCreateReasonCategories {
		if strings.Contains(lower, c.substr) {
			return c.category
		}
	}

	return failedCreateReason
}
