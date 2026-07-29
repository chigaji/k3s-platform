// Package onboarding contains the durable five-system service-onboarding domain
// model and consumer-owned orchestration interfaces.
package onboarding

import "time"

const CurrentSchemaVersion = 1

// ServiceIdentity is the globally unique logical identity of one service.
type ServiceIdentity struct {
	Team    string `json:"team" yaml:"team"`
	Service string `json:"service" yaml:"service"`
}

// RepositorySettings contains immutable repository naming inputs.
type RepositorySettings struct {
	AppName       string `json:"appName" yaml:"appName"`
	ManifestsName string `json:"manifestsName" yaml:"manifestsName"`
	DefaultBranch string `json:"defaultBranch" yaml:"defaultBranch"`
}

// DeploymentSettings contains the desired GitOps destination.
type DeploymentSettings struct {
	Namespace    string `json:"namespace" yaml:"namespace"`
	ManifestPath string `json:"manifestPath" yaml:"manifestPath"`
	Revision     string `json:"revision" yaml:"revision"`
	Automated    bool   `json:"automated" yaml:"automated"`
	Prune        bool   `json:"prune" yaml:"prune"`
	SelfHeal     bool   `json:"selfHeal" yaml:"selfHeal"`
}

// RegistrySettings contains the private Harbor project identity.
type RegistrySettings struct {
	Project string `json:"project" yaml:"project"`
	Host    string `json:"host" yaml:"host"`
}

// SecretSettings contains non-sensitive Vault path and ESO identity inputs.
type SecretSettings struct {
	DataPath       string `json:"dataPath" yaml:"dataPath"`
	MetadataPath   string `json:"metadataPath" yaml:"metadataPath"`
	PolicyName     string `json:"policyName" yaml:"policyName"`
	RoleName       string `json:"roleName" yaml:"roleName"`
	SecretStore    string `json:"secretStore" yaml:"secretStore"`
	ServiceAccount string `json:"serviceAccount" yaml:"serviceAccount"`
}

// ServiceSpec is the canonical, non-sensitive input to onboarding. SpecDigest
// is computed from its immutable fields before state is created.
type ServiceSpec struct {
	SchemaVersion   int                `json:"schemaVersion" yaml:"schemaVersion"`
	Identity        ServiceIdentity    `json:"identity" yaml:"identity"`
	Members         []string           `json:"members,omitempty" yaml:"members,omitempty"`
	Repositories    RepositorySettings `json:"repositories" yaml:"repositories"`
	Registry        RegistrySettings   `json:"registry" yaml:"registry"`
	Deployment      DeploymentSettings `json:"deployment" yaml:"deployment"`
	Secrets         SecretSettings     `json:"secrets" yaml:"secrets"`
	TemplateVersion string             `json:"templateVersion" yaml:"templateVersion"`
	Annotations     map[string]string  `json:"annotations,omitempty" yaml:"annotations,omitempty"`
}

// Phase is the overall onboarding lifecycle phase.
type Phase string

const (
	PhasePending  Phase = "Pending"
	PhaseRunning  Phase = "Running"
	PhaseFailed   Phase = "Failed"
	PhaseComplete Phase = "Complete"
)

// StepStatus is the persisted status of one onboarding step.
type StepStatus string

const (
	StepPending  StepStatus = "Pending"
	StepRunning  StepStatus = "Running"
	StepFailed   StepStatus = "Failed"
	StepComplete StepStatus = "Complete"
	StepConflict StepStatus = "Conflict"
)

// ResourceRef identifies an external resource without credentials.
type ResourceRef struct {
	System    string `json:"system" yaml:"system"`
	Kind      string `json:"kind" yaml:"kind"`
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name      string `json:"name" yaml:"name"`
	ID        string `json:"id,omitempty" yaml:"id,omitempty"`
	URL       string `json:"url,omitempty" yaml:"url,omitempty"`
}

// StepResult is safe to persist. Metadata must be allow-listed by each step and
// must never contain secret values, API response bodies, or credential hashes.
type StepResult struct {
	Resources          map[string]ResourceRef `json:"resources,omitempty" yaml:"resources,omitempty"`
	Metadata           map[string]string      `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	ObservedGeneration int64                  `json:"observedGeneration" yaml:"observedGeneration"`
}

// StepState is the crash-resumable record for one external-system step.
type StepState struct {
	Name        string      `json:"name" yaml:"name"`
	Status      StepStatus  `json:"status" yaml:"status"`
	Attempts    int         `json:"attempts" yaml:"attempts"`
	OperationID string      `json:"operationID,omitempty" yaml:"operationID,omitempty"`
	StartedAt   *time.Time  `json:"startedAt,omitempty" yaml:"startedAt,omitempty"`
	CompletedAt *time.Time  `json:"completedAt,omitempty" yaml:"completedAt,omitempty"`
	Result      *StepResult `json:"result,omitempty" yaml:"result,omitempty"`
}

// StateError is a bounded, sanitized error safe for cluster-side persistence.
type StateError struct {
	Step      string `json:"step" yaml:"step"`
	Code      string `json:"code" yaml:"code"`
	Message   string `json:"message" yaml:"message"`
	Retryable bool   `json:"retryable" yaml:"retryable"`
	Action    string `json:"action,omitempty" yaml:"action,omitempty"`
}

// OnboardingState is the complete non-sensitive cluster-side state document.
type OnboardingState struct {
	SchemaVersion   int             `json:"schemaVersion" yaml:"schemaVersion"`
	ClusterUID      string          `json:"clusterUID" yaml:"clusterUID"`
	Identity        ServiceIdentity `json:"identity" yaml:"identity"`
	Spec            ServiceSpec     `json:"spec" yaml:"spec"`
	SpecDigest      string          `json:"specDigest" yaml:"specDigest"`
	Generation      int64           `json:"generation" yaml:"generation"`
	ResourceVersion string          `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
	Phase           Phase           `json:"phase" yaml:"phase"`
	StartedAt       time.Time       `json:"startedAt" yaml:"startedAt"`
	UpdatedAt       time.Time       `json:"updatedAt" yaml:"updatedAt"`
	Steps           []StepState     `json:"steps" yaml:"steps"`
	LastError       *StateError     `json:"lastError,omitempty" yaml:"lastError,omitempty"`
}
