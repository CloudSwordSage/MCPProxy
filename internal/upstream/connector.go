package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
)

// ConnCallbacks connect an upstream connection to the instance runner.
type ConnCallbacks struct {
	// OnMessage receives every JSON-RPC message read from the upstream.
	OnMessage func(raw []byte)
	// OnRequestStreamError reports that a streaming HTTP response ended or
	// failed before its final response arrived.
	OnRequestStreamError func(upstreamID protocol.UpstreamRequestID, err error)
	// OnResponseContentType reports the content type of a request's HTTP
	// response before any message is delivered.
	OnResponseContentType func(upstreamID protocol.UpstreamRequestID, contentType string)
	// OnProtocolError reports framing/protocol violations that require treating
	// the connection as broken.
	OnProtocolError func(err error)
	// OnProcessExit reports unexpected stdio process exit.
	OnProcessExit func(err error)
	// OnStderr receives complete stderr lines.
	OnStderr func(line string)
}

// SendMeta carries context for outbound messages.
type SendMeta struct {
	Message      *protocol.Message
	IsRequest    bool
	UpstreamID   protocol.UpstreamRequestID
	ExtraHeaders http.Header
}

// Conn is a live upstream transport connection.
type Conn interface {
	// Send hands one JSON-RPC message to the upstream. For requests it returns
	// after the request was accepted; the response stream is delivered through
	// callbacks.
	Send(ctx context.Context, raw []byte, meta SendMeta) error
	// ConfigureLegacy records the Legacy HTTP session id and negotiated version.
	ConfigureLegacy(sessionID, version string)
	// ConfigureModern marks the connection as operating in Modern mode.
	ConfigureModern()
	// StartListener starts transport background streams (Legacy GET SSE).
	StartListener(ctx context.Context)
	// Close releases the connection and terminates child processes.
	Close(ctx context.Context) error
	// PID returns the stdio process id, or nil for HTTP connections.
	PID() *int
}

// Connector creates connections for one transport type.
type Connector interface {
	Start(ctx context.Context, effective config.EffectiveServerConfig, callbacks ConnCallbacks) (Conn, error)
}

// SessionLostError indicates a Legacy HTTP upstream returned 404 for a session.
type SessionLostError struct {
	Status int
}

func (e *SessionLostError) Error() string {
	return fmt.Sprintf("upstream session lost (HTTP %d)", e.Status)
}

// HTTPStatusError reports a non-success HTTP response with optional JSON-RPC
// error payload.
type HTTPStatusError struct {
	Status   int
	RPCError *protocol.RPCError
	Detail   string
}

func (e *HTTPStatusError) Error() string {
	if e.RPCError != nil {
		return fmt.Sprintf("upstream returned HTTP %d: %s", e.Status, e.RPCError.Message)
	}
	if e.Detail != "" {
		return fmt.Sprintf("upstream returned HTTP %d: %s", e.Status, e.Detail)
	}
	return fmt.Sprintf("upstream returned HTTP %d", e.Status)
}

// IsSessionLost reports whether err is a Legacy 404 session loss.
func IsSessionLost(err error) bool {
	var target *SessionLostError
	return errors.As(err, &target)
}

func newConnector(effective config.EffectiveServerConfig) Connector {
	if effective.Transport == config.TransportHTTP {
		return &httpConnector{}
	}
	return &stdioConnector{}
}
