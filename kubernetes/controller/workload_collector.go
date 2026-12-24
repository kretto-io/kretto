package controller

import (
	kube "github.com/kretto-io/kretto/kubernetes"

	"github.com/prometheus/client_golang/prometheus"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

const (
	jobMetricStateActive    = "Active"
	jobMetricStateSuspended = "Suspended"
	jobMetricStateComplete  = "Complete"
	jobMetricStateFailed    = "Failed"
)

// WorkloadMetricsCollector — a scrape-time workload snapshot from the Job and Pod watch caches:
//   - kretto_pods{action, phase}          — Job pods by k8s phase (an empty phase means Unknown);
//   - kretto_jobs{action, state}          — Jobs by state (Active, Suspended, Complete, Failed);
//   - kretto_jobs_waiting{action, reason} — a subset of kretto_jobs{state="Active"}: the pod has not started yet, and why.

type WorkloadMetricsCollector struct {
	source ResourceSnapshot

	pods        *prometheus.Desc
	jobs        *prometheus.Desc
	jobsWaiting *prometheus.Desc
}

type podKey struct {
	action string
	phase  string
}

type jobKey struct {
	action string
	state  string
}

type podState struct {
	action  string
	pending bool
	running bool
	reason  string
}

// NewWorkloadMetricsCollector creates the workload snapshot collector
func NewWorkloadMetricsCollector(source ResourceSnapshot) *WorkloadMetricsCollector {
	return &WorkloadMetricsCollector{
		source: source,
		pods: prometheus.NewDesc(
			"kretto_pods",
			"Number of Job pods by action and pod phase",
			[]string{"action", "phase"}, nil,
		),
		jobs: prometheus.NewDesc(
			"kretto_jobs",
			"Number of Jobs by action and state (Active, Suspended, Complete, Failed)",
			[]string{"action", "state"}, nil,
		),
		jobsWaiting: prometheus.NewDesc(
			"kretto_jobs_waiting",
			"Number of jobs whose pod has not started yet by action and reason (subset of kretto_jobs{state=\"Active\"})",
			[]string{"action", "reason"}, nil,
		),
	}
}

// Register registers the collector with the metrics registry
func (c *WorkloadMetricsCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}

// Describe sends the metric descriptors
func (c *WorkloadMetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.pods
	ch <- c.jobs
	ch <- c.jobsWaiting
}

// Collect yields the workload snapshot metrics on scrape
func (c *WorkloadMetricsCollector) Collect(ch chan<- prometheus.Metric) {
	if c.source == nil {
		return
	}

	pods, podsSynced := c.source.PodsSnapshot()
	if podsSynced {
		c.collectPods(ch, pods)
	}

	jobs, jobsSynced := c.source.JobsSnapshot()
	if !jobsSynced {
		return
	}

	c.collectJobs(ch, jobs, pods, podsSynced)
}

func (c *WorkloadMetricsCollector) collectPods(ch chan<- prometheus.Metric, pods []*corev1.Pod) {
	counts := make(map[podKey]int)
	for _, pod := range pods {
		key := podKey{
			action: pod.Labels["job_type"],
			phase:  podPhase(pod),
		}
		counts[key]++
	}

	for key, count := range counts {
		ch <- prometheus.MustNewConstMetric(c.pods, prometheus.GaugeValue, float64(count), key.action, key.phase)
	}
}

// collectJobs counts Jobs by Action and state from the Job watch cache
func (c *WorkloadMetricsCollector) collectJobs(ch chan<- prometheus.Metric, jobs []*batchv1.Job, pods []*corev1.Pod, podsSynced bool) {
	states := make(map[jobKey]int)
	liveJobs := make(map[string]struct{})

	for _, job := range jobs {
		state, keep := jobMetricState(job)
		if !keep {
			continue
		}

		action := job.Labels["job_type"]
		states[jobKey{
			action: action,
			state:  state,
		}]++

		if state == jobMetricStateActive {
			liveJobs[job.Namespace+"/"+job.Name] = struct{}{}
		}
	}

	for key, count := range states {
		ch <- prometheus.MustNewConstMetric(c.jobs, prometheus.GaugeValue, float64(count), key.action, key.state)
	}

	if !podsSynced {
		return
	}

	for action, reasons := range jobsWaitingSnapshot(liveJobs, pods) {
		for reason, count := range reasons {
			ch <- prometheus.MustNewConstMetric(c.jobsWaiting, prometheus.GaugeValue, count, action, reason)
		}
	}
}

// jobsWaitingSnapshot counts Jobs from active whose pod has not started yet
func jobsWaitingSnapshot(activeJobs map[string]struct{}, pods []*corev1.Pod) map[string]map[string]float64 {
	byJob := make(map[string]podState)
	for _, pod := range pods {
		key := getJobNameFromPod(pod)

		st := byJob[key]
		st.action = pod.Labels["job_type"]

		status, reason, _ := kube.GetPodStatus(pod)
		switch status {
		case kube.PodRunning, kube.PodInitContainerRunning:
			st.running = true

		case kube.PodPending, kube.PodPendingWithError:
			st.pending = true
			if st.reason == "" {
				st.reason = reason
			}
		}

		byJob[key] = st
	}

	waiting := make(map[string]map[string]float64)
	for key, st := range byJob {
		// Waiting is counted only when the pod has not started yet and the Job is still live
		if !st.pending || st.running {
			continue
		}

		if _, alive := activeJobs[key]; !alive {
			continue
		}

		if waiting[st.action] == nil {
			waiting[st.action] = make(map[string]float64)
		}

		waiting[st.action][st.reason]++
	}

	return waiting
}

// podPhase returns the pod phase
func podPhase(pod *corev1.Pod) string {
	if pod.Status.Phase == "" {
		return string(corev1.PodUnknown)
	}

	return string(pod.Status.Phase)
}

// jobMetricState maps a Job to the metric state
func jobMetricState(job *batchv1.Job) (string, bool) {
	status := kube.GetJobStatus(job, "")

	switch status {
	case kube.JobSuspended:
		return jobMetricStateSuspended, true

	case kube.JobSucceeded:
		return jobMetricStateComplete, true

	case kube.JobFailed:
		if !kube.IsFinalJobResult(status, kube.JobFailedCount(job), kube.BackoffLimitOf(job)) {
			return jobMetricStateActive, true
		}

		return jobMetricStateFailed, true

	case kube.JobFailedDeadline, kube.JobFailedInfra:
		return jobMetricStateFailed, true

	case kube.JobDeleted, kube.JobDeletedTTL:
		return "", false
	}

	return jobMetricStateActive, true
}
