package proxy

import (
	"context"
	"encoding/json"
	"net/http"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/upstream"
)

// Backend is implemented by the core engine and connects the HTTP proxy
// handler to upstream runners and telemetry.
type Backend interface {
	EnabledServer(name string) bool
	EnsureServer(ctx context.Context, name string) (*upstream.ReadyInfo, error)
	CurrentEra(name string) string
	ForwardRequest(ctx context.Context, name, sessionID string, kind upstream.ForwardKind, msg *protocol.Message, extraHeaders http.Header, sink upstream.ForwardSink) error
	SendToUpstream(ctx context.Context, name string, raw []byte, extraHeaders http.Header) error
	CallUpstream(ctx context.Context, name, sessionID string, msg *protocol.Message) (*protocol.Message, error)
	CancelUpstreamRequest(name, sessionID string, downstreamID json.RawMessage, reason string) bool
	CancelUpstreamSession(name, sessionID string)
	ExclusiveInFlight(name string) (sessionID string, downstreamID json.RawMessage, ok bool)
	RequestTimeoutMs(name string) int
	HasCapability(name, capability string) bool
	RecordLog(server, level, source, text string)
	RecordAudit(entry telemetry.AuditEntry)
	SummarizeParams(server string, params json.RawMessage) string
}
