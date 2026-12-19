package broker

var (
	Request          ObjectType = "request-payload"
	MeshSync         ObjectType = "meshsync-data"
	LogStreamObject  ObjectType = "log-stream"
	SMI              ObjectType = "smi-data"
	ErrorObject      ObjectType = "error"
	ExecInputObject  ObjectType = "exec-input"
	ExecOutputObject ObjectType = "exec-output"
	ActiveExecObject ObjectType = "active-exec"
	InfraDetected    ObjectType = "infra-detected"

	Add        EventType = "ADDED"
	Update     EventType = "MODIFIED"
	Delete     EventType = "DELETED"
	ErrorEvent EventType = "ERROR"
	ReSync     EventType = "RESYNC"

	LogRequestEntity            RequestEntity = "log-stream"
	ReSyncDiscoveryEntity       RequestEntity = "resync-discovery"
	ExecRequestEntity           RequestEntity = "exec-request"
	ActiveExecEntity            RequestEntity = "active-exec"
	InfraDiscoveryRequestEntity RequestEntity = "infra-discovery"
)

type ObjectType string
type EventType string
type RequestEntity string

type Message struct {
	ObjectType ObjectType
	EventType  EventType
	Request    *RequestObject
	Object     interface{}
}

type RequestObject struct {
	Entity  RequestEntity
	Payload interface{}
}

// DetectedInfraPayload carries adapter-delegated Tier-3 infrastructure detection
// details published on InfraDetected broker messages.
//
// MatchedCRDs holds sorted, deduplicated CRD names (e.g.
// "virtualservices.networking.istio.io"). MatchedLabels holds sorted,
// deduplicated Kubernetes label entries formatted as "key=value" (e.g.
// "istio=pilot"). Producers should sort and deduplicate both slices before
// publishing so downstream consumers receive a deterministic wire payload.
type DetectedInfraPayload struct {
	Name          string   `json:"name"`
	MatchedCRDs   []string `json:"matchedCRDs,omitempty"`
	MatchedLabels []string `json:"matchedLabels,omitempty"`
	ClusterID     string   `json:"clusterId,omitempty"`
}
