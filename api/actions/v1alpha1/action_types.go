package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Action is the Schema for the actions API
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=act
type Action struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ActionSpec   `json:"spec,omitempty"`
	Status ActionStatus `json:"status,omitempty"`
}

const (
	ConcurrencyPolicyAllow   = "Allow"
	ConcurrencyPolicyForbid  = "Forbid"
	ConcurrencyPolicyReplace = "Replace"
)

// ActionSpec defines the desired state of Action
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="!has(self.spec) || !has(self.spec.parallelism) || !has(self.params) || self.params.limit == 0 || self.spec.parallelism <= self.params.limit",message="spec.spec.parallelism must not exceed params.limit"
type ActionSpec struct {
	// Params contains action parameters
	// +kubebuilder:validation:Optional
	Params *ParamsConfig `json:"params,omitempty"`

	// Cron configuration for scheduled execution
	// +kubebuilder:validation:Optional
	Cron *CronConfig `json:"cron,omitempty"`

	// Job specification
	// +kubebuilder:validation:Optional
	Spec *SpecConfig `json:"spec,omitempty"`
}

// ActionStatus defines the observed state of Action
// +kubebuilder:object:generate=true
type ActionStatus struct {
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`
}

// ActionList contains a list of Action
// +kubebuilder:object:root=true
type ActionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Action `json:"items"`
}

// ParamsConfig holds the parameters configuration for an action
// +kubebuilder:object:generate=true
type ParamsConfig struct {
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`

	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=0
	Limit int32 `json:"limit"`

	// +kubebuilder:validation:Optional
	ExtractFields []ExtractConfig `json:"extractFields,omitempty"`

	// +kubebuilder:default=false
	ManualRun bool `json:"manualRun,omitempty"`

	// +kubebuilder:validation:Optional
	TTL TTLConfig `json:"ttlExecutions,omitempty"`

	// +kubebuilder:validation:Optional
	Completion CompletionConfig `json:"completion,omitempty"`
}

// SpecConfig defines the Kubernetes Job specification
// +kubebuilder:object:generate=true
type SpecConfig struct {
	// +kubebuilder:validation:Optional
	InitContainers []Container `json:"initContainers,omitempty"`

	// +kubebuilder:validation:Optional
	Sidecars []Container `json:"sidecars,omitempty"`

	// +kubebuilder:validation:Required
	Container *Container `json:"container,omitempty"`

	// +kubebuilder:default=1800
	// +kubebuilder:validation:Minimum=300
	ActiveDeadlineSeconds int64 `json:"activeDeadlineSeconds,omitempty"`

	// +kubebuilder:default=6
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Optional
	BackoffLimit *int32 `json:"backoffLimit,omitempty"`

	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:validation:Optional
	Parallelism *int32 `json:"parallelism,omitempty"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:validation:Optional
	Completions *int32 `json:"completions,omitempty"`

	// +kubebuilder:default=3600
	// +kubebuilder:validation:Minimum=300
	TTLSecondsAfterFinished int32 `json:"ttlSecondsAfterFinished,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=0
	TerminationGracePeriodSeconds *int64 `json:"terminationGracePeriodSeconds,omitempty"`

	// +kubebuilder:validation:Optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// +kubebuilder:validation:Optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`

	// +kubebuilder:validation:Optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// +kubebuilder:validation:Optional
	DNSConfig *corev1.PodDNSConfig `json:"dnsConfig,omitempty"`

	// +kubebuilder:validation:Optional
	Volumes []Volume `json:"volumes,omitempty"`

	// NetworkPolicy configures network isolation for the pods of this Action.
	// +kubebuilder:validation:Optional
	NetworkPolicy *NetworkPolicyConfig `json:"networkPolicy,omitempty"`
}

// ExtractConfig defines how to extract fields from job payloads
// +kubebuilder:object:generate=true
type ExtractConfig struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	Targets []string `json:"targets"`

	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	FieldPaths []string `json:"fieldPaths"`

	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=^[A-Z][A-Z0-9_]*$
	Name string `json:"name"`
}

// TTLConfig defines the cleanup strategy for ActionExecution records.
// It supports both age-based and count-based retention policies.
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="!has(self.maxAge) || size(self.maxAge) == 0 || duration(self.maxAge) <= duration('720h')",message="maxAge must be <= 30d"
type TTLConfig struct {
	// +kubebuilder:default=100
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	MaxItems int32 `json:"maxItems,omitempty"`

	// +kubebuilder:default="168h"
	MaxAge Duration `json:"maxAge,omitempty"`
}

// CompletionConfig defines the behaviour when a Job completes
// +kubebuilder:object:generate=true
type CompletionConfig struct {
	// Webhook notifies the calling system about completion
	// +optional
	Webhook *WebhookConfig `json:"webhook,omitempty"`
}

// WebhookConfig describes the endpoint and its authentication
// +kubebuilder:object:generate=true
type WebhookConfig struct {
	// URL the result is delivered to
	// +required
	// +kubebuilder:validation:Pattern=`^https?://.+`
	URL string `json:"url"`

	// TLS configuration for HTTPS webhooks
	// +optional
	TLS *WebhookTLSConfig `json:"tls,omitempty"`

	// Timeout of a single HTTP request, in seconds
	// +kubebuilder:default=30
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=300
	TimeoutSeconds int32 `json:"timeoutSeconds,omitempty"`

	// DialTimeout is the TCP connection timeout, in seconds
	// +kubebuilder:default=5
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=60
	// +optional
	DialTimeoutSeconds int32 `json:"dialTimeoutSeconds,omitempty"`

	// Retry policy for this webhook
	// +optional
	RetryPolicy *WebhookRetryPolicy `json:"retryPolicy,omitempty"`

	// Custom request headers
	// +optional
	Headers map[string]string `json:"headers,omitempty"`

	// Headers whose values are read from a Secret (tokens, signatures and other secrets)
	// +optional
	HeadersFromSecrets map[string]SecretKeySelector `json:"headersFromSecrets,omitempty"`

	// HTTP method of the request
	// +kubebuilder:default=POST
	// +kubebuilder:validation:Enum=POST;PUT;PATCH
	// +optional
	Method string `json:"method,omitempty"`

	// HTTP status codes treated as success
	// +kubebuilder:default={200,201,202,204}
	// +optional
	SuccessStatuses []int32 `json:"successStatuses,omitempty"`

	// Authentication configuration
	// +optional
	Auth *AuthConfig `json:"auth,omitempty"`

	// Proxy configuration
	// +optional
	Proxy *ProxyConfig `json:"proxy,omitempty"`
}

// WebhookTLSConfig defines TLS settings for the webhook
// +kubebuilder:object:generate=true
type WebhookTLSConfig struct {
	// SecretName is a Secret with TLS certificates in kubernetes.io/tls format
	// The Secret must contain tls.crt, tls.key and optionally ca.crt
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// InsecureSkipVerify skips verification of the server certificate
	// +kubebuilder:default=false
	// +optional
	InsecureSkipVerify bool `json:"insecureSkipVerify,omitempty"`
}

// WebhookRetryPolicy describes retry settings
// +kubebuilder:object:generate=true
type WebhookRetryPolicy struct {
	// MaxAttempts is the maximum number of attempts
	// +kubebuilder:default=10
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	MaxAttempts int32 `json:"maxAttempts,omitempty"`

	// InitialBackoff is the delay before the first retry
	// +kubebuilder:default="1s"
	InitialBackoff Duration `json:"initialBackoff,omitempty"`

	// MaxBackoff is the maximum delay between attempts
	// +kubebuilder:default="5m"
	MaxBackoff Duration `json:"maxBackoff,omitempty"`

	// BackoffMultiplier is the growth factor of the exponential backoff
	// +kubebuilder:default="2.0"
	// +kubebuilder:validation:Pattern=`^[1-9]+(\.[0-9]+)?$`
	BackoffMultiplier string `json:"backoffMultiplier,omitempty"`
}

// AuthConfig selects the webhook authentication method
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="(has(self.basicAuth) ? 1 : 0) + (has(self.bearerToken) ? 1 : 0) <= 1", message="basicAuth and bearerToken are mutually exclusive, only one authentication method can be configured"
type AuthConfig struct {
	// BasicAuth configures HTTP Basic Authentication
	// +optional
	BasicAuth *BasicAuthConfig `json:"basicAuth,omitempty"`

	// BearerToken configures Bearer Token authentication
	// +optional
	BearerToken *BearerTokenConfig `json:"bearerToken,omitempty"`
}

// ProxyConfig configures a proxy for the webhook
// +kubebuilder:object:generate=true
type ProxyConfig struct {
	// URL of the proxy
	// +optional
	// +kubebuilder:validation:Pattern=`^https?://.+`
	URL string `json:"url,omitempty"`

	// Auth configures proxy authentication
	// +optional
	Auth *BasicAuthConfig `json:"auth,omitempty"`
}

// BasicAuthConfig holds HTTP Basic Authentication parameters
// +kubebuilder:object:generate=true
// +kubebuilder:validation:XValidation:rule="has(self.username) && self.username != \"\"", message="username is required"
type BasicAuthConfig struct {
	// Username for BasicAuth
	// +required
	Username string `json:"username"`

	// Password for BasicAuth
	// +optional
	Password *SecretKeySelector `json:"password,omitempty"`
}

// BearerTokenConfig holds Bearer Token authentication parameters
// +kubebuilder:object:generate=true
type BearerTokenConfig struct {
	// TokenSecretRef references the Secret holding the Bearer token
	// +required
	TokenSecretRef *SecretKeySelector `json:"tokenSecretRef"`
}

// SecretKeySelector references a key in a Kubernetes Secret
// +kubebuilder:object:generate=true
type SecretKeySelector struct {
	// Name of the Secret
	// +required
	Name string `json:"name"`

	// Key inside the Secret
	// +required
	Key string `json:"key"`
}

// CronConfig define the Kubernetes CronJob configuration
// +kubebuilder:object:generate=true
type CronConfig struct {
	// +kubebuilder:validation:Optional
	Schedule string `json:"schedule"`

	// +kubebuilder:validation:Optional
	TimeZone string `json:"timeZone,omitempty"`

	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum=Allow;Forbid;Replace
	// +kubebuilder:default=Allow
	ConcurrencyPolicy string `json:"concurrencyPolicy,omitempty"`
}

// Container defines a container configuration
// +kubebuilder:object:generate=true
type Container struct {
	UID string `json:"-"`

	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	// +kubebuilder:validation:Optional
	Name string `json:"name"`

	// +kubebuilder:validation:Required
	Image string `json:"image"`

	// +kubebuilder:validation:Optional
	Command []string `json:"command,omitempty"`

	// +kubebuilder:validation:Optional
	Args []string `json:"args,omitempty"`

	// +kubebuilder:validation:Optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// +kubebuilder:validation:Optional
	EnvFrom []corev1.EnvFromSource `json:"envFrom,omitempty"`

	// +kubebuilder:validation:Optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// +kubebuilder:validation:Enum=Always;Never;IfNotPresent
	// +kubebuilder:validation:Optional
	// +kubebuilder:default=IfNotPresent
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`

	// +kubebuilder:validation:Optional
	VolumeMounts []corev1.VolumeMount `json:"volumeMounts,omitempty"`
}

// Volume defines a volume configuration
// +kubebuilder:object:generate=true
type Volume struct {
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// +kubebuilder:validation:Optional
	VolumeSource `json:",inline"`
}

// VolumeSource defines the source of a volume
// +kubebuilder:object:generate=true
type VolumeSource struct {
	// +kubebuilder:validation:Optional
	EmptyDir *corev1.EmptyDirVolumeSource `json:"emptyDir,omitempty"`

	// +kubebuilder:validation:Optional
	HostPath *corev1.HostPathVolumeSource `json:"hostPath,omitempty"`

	// +kubebuilder:validation:Optional
	ConfigMap *corev1.ConfigMapVolumeSource `json:"configMap,omitempty"`

	// +kubebuilder:validation:Optional
	Secret *corev1.SecretVolumeSource `json:"secret,omitempty"`

	// +kubebuilder:validation:Optional
	PersistentVolumeClaim *corev1.PersistentVolumeClaimVolumeSource `json:"persistentVolumeClaim,omitempty"`
}

// NetworkPolicyConfig describes network isolation for Action pods.
// The operator builds a NetworkPolicy with a podSelector matching the job pods
// (owner=kretto, job_type=<Action name>)
// +kubebuilder:object:generate=true
type NetworkPolicyConfig struct {
	// Enabled creates a NetworkPolicy for the pods of this Action
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`

	// AllowSameNamespace permits traffic between pods in the same namespace.
	// +kubebuilder:default=true
	// +kubebuilder:validation:Optional
	AllowSameNamespace *bool `json:"allowSameNamespace,omitempty"`

	// AllowDNS permits DNS (UDP/TCP 53) to CoreDNS in kube-system.
	// +kubebuilder:default=true
	// +kubebuilder:validation:Optional
	AllowDNS *bool `json:"allowDNS,omitempty"`

	// RestrictIngress also applies default-deny to inbound traffic
	// +kubebuilder:default=false
	RestrictIngress bool `json:"restrictIngress,omitempty"`

	// AllowEgressToNamespaces lists cluster namespaces that pods may reach
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=32
	AllowEgressToNamespaces []string `json:"allowEgressToNamespaces,omitempty"`

	// AllowEgressToCIDRs lists destination CIDRs (external services)
	// A /0 CIDR is rejected: "allow everything" is expressed by enabled=false
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=32
	AllowEgressToCIDRs []string `json:"allowEgressToCIDRs,omitempty"`

	// AllowEgressPorts lists the ports allowed for egress to destinations from
	// allowEgressToNamespaces / allowEgressToCIDRs / allowEgressToAPIServer
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:MaxItems=16
	AllowEgressPorts []int32 `json:"allowEgressPorts,omitempty"`

	// AllowEgressToAPIServer permits access to the Kubernetes API
	// +kubebuilder:default=false
	AllowEgressToAPIServer bool `json:"allowEgressToAPIServer,omitempty"`
}
