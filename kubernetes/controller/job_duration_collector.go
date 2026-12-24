package controller

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kretto-io/kretto/internal/contracts"
	kube "github.com/kretto-io/kretto/kubernetes"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/ttlmap"
)

const (
	k8sJobCollectorComponentName string = "k8s_job_metrics_collector"

	// completedJobTTL is how long a finished Job stays in the metric
	completedJobTTL = 10 * time.Minute

	// completedJobCapacity caps the memory for finished Jobs
	completedJobCapacity = 4096
)

// A struct for passing finished jobs into the metrics
type completedJobInfo struct {
	action   string
	duration float64
}

// JobDurationCollector collects duration metrics for running and recently completed jobs.
type JobDurationCollector struct {
	ctx    context.Context
	source ResourceSnapshot
	logger log.Logger

	jobDuration   *prometheus.Desc
	completedJobs *ttlmap.Map[string, completedJobInfo]
}

var _ contracts.JobEventHandler = (*JobDurationCollector)(nil)

// NewJobDurationCollector creates a new JobDurationCollector with the given context and clientset.
func NewJobDurationCollector(ctx context.Context, source ResourceSnapshot, logger log.Logger) *JobDurationCollector {
	if ctx == nil {
		ctx = context.Background()
	}

	c := &JobDurationCollector{
		ctx:    ctx,
		source: source,
		jobDuration: prometheus.NewDesc(
			"kretto_jobs_current_duration_seconds",
			"Current execution duration of current jobs",
			[]string{"action", "job_name"}, nil,
		),
		logger: logger.WithComponent(k8sJobCollectorComponentName),
		completedJobs: ttlmap.New[string, completedJobInfo](ttlmap.Options[string, completedJobInfo]{
			TTL:      completedJobTTL,
			Capacity: completedJobCapacity,
		}),
	}

	return c
}

// Describe sends the metric descriptors to the provided channel.
func (c *JobDurationCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.jobDuration
}

// Collect gathers job duration metrics and sends them to the provided channel.
func (c *JobDurationCollector) Collect(ch chan<- prometheus.Metric) {
	now := time.Now()

	liveJobs := make(map[string]struct{})

	if jobs, ok := c.source.JobsSnapshot(); ok {
		for _, job := range jobs {
			action := job.Labels["job_type"]
			status := kube.GetJobStatus(job, "")

			alive := status == kube.JobRunning || (status == kube.JobFailed && !kube.IsFinalJobResult(status, kube.JobFailedCount(job), kube.BackoffLimitOf(job)))

			if alive && job.Status.StartTime != nil {
				duration := now.Sub(job.Status.StartTime.Time).Seconds()

				liveJobs[job.Name] = struct{}{}

				ch <- prometheus.MustNewConstMetric(c.jobDuration, prometheus.GaugeValue, duration, action, job.Name)
			}
		}
	}

	c.completedJobs.Range(func(name string, completed completedJobInfo) bool {
		if _, ok := liveJobs[name]; ok {
			c.completedJobs.Delete(name)

			return true
		}

		ch <- prometheus.MustNewConstMetric(c.jobDuration, prometheus.GaugeValue, completed.duration, completed.action, name)

		return true
	})
}

// HandleJobEvent processes job status change events from the Hub.
func (c *JobDurationCollector) HandleJobEvent(event *contracts.JobStatusChange) {
	if event.EventType == contracts.EventTypeAdd || !contracts.IsFinalJobResult(event.NewStatus, event.FailedPods, event.BackoffLimit) {
		return
	}

	if event.Duration <= 0 {
		return
	}

	c.recordCompletedJob(event.Name, event.JobType, event.Duration)
}

func (c *JobDurationCollector) recordCompletedJob(jobName, action string, duration time.Duration) {
	c.completedJobs.Set(jobName, completedJobInfo{
		action:   action,
		duration: duration.Seconds(),
	})

	c.logger.DebugfCtx(c.ctx, "", "Recorded completed job %s in collector, action: %s, duration: %v, expires in %v", jobName, action, duration.Seconds(), completedJobTTL)
}

// Register registers the collector with the provided Prometheus registry.
func (c *JobDurationCollector) Register(reg *prometheus.Registry) {
	reg.MustRegister(c)
}
