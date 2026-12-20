// Package telemetry implements bounded in-memory logs and request audits,
// redaction/truncation, event batching and process metric sampling.
package telemetry

import (
	"time"
)

// Event names emitted to the desktop shell / Web UI.
const (
	EventInstanceState = "instance:state"
	EventMetricsTick   = "metrics:tick"
	EventLogsAppend    = "logs:append"
	EventAuditAppend   = "audit:append"
	EventConfigApplied = "config:applied"
	EventAppError      = "app:error"
)

// RingCapacity is the maximum number of log or audit entries per server.
const RingCapacity = 200

// MaxLogBytes is the maximum UTF-8 byte length of a log line.
const MaxLogBytes = 2048

// MaxParamsSummaryRunes is the maximum character length of an audit summary.
const MaxParamsSummaryRunes = 512

// Audit outcome values.
const (
	OutcomeOK        = "ok"
	OutcomeError     = "error"
	OutcomeCancelled = "cancelled"
	OutcomeRejected  = "rejected"
)

// InstanceState mirrors the lifecycle states of an upstream instance.
type InstanceState string

const (
	StateDisabled   InstanceState = "disabled"
	StateStopped    InstanceState = "stopped"
	StateStarting   InstanceState = "starting"
	StateRunning    InstanceState = "running"
	StateRestarting InstanceState = "restarting"
	StateStopping   InstanceState = "stopping"
)

// InstanceSnapshot is the UI-facing runtime view of one configured server.
type InstanceSnapshot struct {
	Name              string        `json:"name"`
	Transport         string        `json:"transport"`
	ProtocolConfig    string        `json:"protocolConfig"`
	Era               string        `json:"era,omitempty"`
	NegotiatedVersion string        `json:"negotiatedVersion,omitempty"`
	State             InstanceState `json:"state"`
	ManualStop        bool          `json:"manualStop"`
	PID               *int          `json:"pid"`
	StartedAt         *time.Time    `json:"startedAt,omitempty"`
	Restarts          int           `json:"restarts"`
	ActiveSessions    int           `json:"activeSessions"`
	InFlight          int           `json:"inFlight"`
	TotalRequests     uint64        `json:"totalRequests"`
	TotalErrors       uint64        `json:"totalErrors"`
	LastError         string        `json:"lastError,omitempty"`
	CPUPercent        *float64      `json:"cpuPercent"`
	MemoryBytes       *uint64       `json:"memoryBytes"`
}

// LogEntry is one bounded log record.
type LogEntry struct {
	Timestamp time.Time `json:"timestamp"`
	Server    string    `json:"server"`
	Level     string    `json:"level"`
	Source    string    `json:"source"`
	Text      string    `json:"text"`
}

// AuditEntry is one bounded request audit record.
type AuditEntry struct {
	Timestamp     time.Time `json:"timestamp"`
	Server        string    `json:"server"`
	Session       string    `json:"session"`
	Method        string    `json:"method"`
	DurationMs    int64     `json:"durationMs"`
	Outcome       string    `json:"outcome"`
	ErrorCode     *int      `json:"errorCode,omitempty"`
	ParamsSummary string    `json:"paramsSummary"`
}

// Settings is the UI-facing mutable settings snapshot.
type Settings struct {
	AuditEnabled bool `json:"auditEnabled"`
}

// LogBatch is the logs:append event payload.
type LogBatch struct {
	Server  string     `json:"server"`
	Entries []LogEntry `json:"entries"`
}

// AuditBatch is the audit:append event payload.
type AuditBatch struct {
	Server  string       `json:"server"`
	Entries []AuditEntry `json:"entries"`
}

// ConfigAppliedEvent is the config:applied event payload.
type ConfigAppliedEvent struct {
	ListenPort  int      `json:"listenPort"`
	ServerNames []string `json:"serverNames"`
}

// AppErrorEvent is the app:error event payload.
type AppErrorEvent struct {
	Message string `json:"message"`
	Code    string `json:"code,omitempty"`
}

// Emitter receives named events.
type Emitter interface {
	Emit(name string, payload any)
}

// EmitterFunc adapts a function to Emitter.
type EmitterFunc func(name string, payload any)

// Emit implements Emitter.
func (f EmitterFunc) Emit(name string, payload any) { f(name, payload) }
