package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ErrRequestCancelled indicates a request was explicitly cancelled.
var ErrRequestCancelled = errors.New("request cancelled")

// JSON-RPC and MCP error codes.
const (
	CodeParseError                 = -32700
	CodeInvalidRequest             = -32600
	CodeMethodNotFound             = -32601
	CodeInvalidParams              = -32602
	CodeInternalError              = -32603
	CodeHeaderMismatch             = -32020
	CodeUnsupportedProtocolVersion = -32022

	CodeProxyProtocolMismatch    = -32050
	CodeProxyUpstreamUnavailable = -32051
	CodeProxyHandshakeFailed     = -32052
	CodeProxyNoUniqueClient      = -32053
	CodeProxyRequestTimeout      = -32054
	CodeProxySessionLost         = -32055
	CodeProxyInstanceStopped     = -32056
	CodeProxyProtocolError       = -32057
)

// Stable proxyCode strings carried in error.data.proxyCode.
const (
	ProxyCodeProtocolMismatch    = "PROTOCOL_MISMATCH"
	ProxyCodeUpstreamUnavailable = "UPSTREAM_UNAVAILABLE"
	ProxyCodeHandshakeFailed     = "UPSTREAM_HANDSHAKE_FAILED"
	ProxyCodeNoUniqueClient      = "NO_UNIQUE_CLIENT"
	ProxyCodeRequestTimeout      = "REQUEST_TIMEOUT"
	ProxyCodeSessionLost         = "UPSTREAM_SESSION_LOST"
	ProxyCodeInstanceStopped     = "INSTANCE_STOPPED"
	ProxyCodeProtocolError       = "UPSTREAM_PROTOCOL_ERROR"
)

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

// UnsupportedProtocolVersionData is the -32022 error data payload.
type UnsupportedProtocolVersionData struct {
	Supported []string `json:"supported"`
	Requested string   `json:"requested,omitempty"`
}

// ProxyErrorData is the structured data for proxy-defined errors.
type ProxyErrorData struct {
	ProxyCode string   `json:"proxyCode"`
	Server    string   `json:"server,omitempty"`
	Supported []string `json:"supported,omitempty"`
	Requested string   `json:"requested,omitempty"`
}

// ProxyError is a proxy-generated error carrying a stable proxyCode.
type ProxyError struct {
	Code      int
	ProxyCode string
	Server    string
	Message   string
	Supported []string
	Requested string
	Cause     error
}

func (e *ProxyError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Cause)
	}
	return e.Message
}

// Unwrap exposes the wrapped cause for errors.Is/As.
func (e *ProxyError) Unwrap() error { return e.Cause }

// Data returns the JSON error data payload.
func (e *ProxyError) Data() ProxyErrorData {
	return ProxyErrorData{
		ProxyCode: e.ProxyCode,
		Server:    e.Server,
		Supported: append([]string(nil), e.Supported...),
		Requested: e.Requested,
	}
}

// RPCError converts the proxy error to a JSON-RPC error object.
func (e *ProxyError) RPCError() *RPCError {
	data, err := json.Marshal(e.Data())
	if err != nil {
		data = nil
	}
	return &RPCError{Code: e.Code, Message: e.Message, Data: data}
}

// Response builds a JSON-RPC error response for the given id.
func (e *ProxyError) Response(id json.RawMessage) *Message {
	rpcErr := e.RPCError()
	return NewErrorResponse(id, rpcErr.Code, rpcErr.Message, rpcErr.Data)
}

var proxyCodeTable = map[string]struct {
	code    int
	message string
}{
	ProxyCodeProtocolMismatch:    {CodeProxyProtocolMismatch, "no common protocol era or version"},
	ProxyCodeUpstreamUnavailable: {CodeProxyUpstreamUnavailable, "upstream instance is unavailable"},
	ProxyCodeHandshakeFailed:     {CodeProxyHandshakeFailed, "upstream handshake failed"},
	ProxyCodeNoUniqueClient:      {CodeProxyNoUniqueClient, "no unique in-flight client can handle the upstream request"},
	ProxyCodeRequestTimeout:      {CodeProxyRequestTimeout, "request timed out"},
	ProxyCodeSessionLost:         {CodeProxySessionLost, "upstream session was lost"},
	ProxyCodeInstanceStopped:     {CodeProxyInstanceStopped, "upstream instance is stopped"},
	ProxyCodeProtocolError:       {CodeProxyProtocolError, "upstream protocol error"},
}

// NewProxyError creates a proxy error with an explicit JSON-RPC code.
func NewProxyError(code int, proxyCode, server, message string, cause error) *ProxyError {
	return &ProxyError{Code: code, ProxyCode: proxyCode, Server: server, Message: message, Cause: cause}
}

// NewProxyErrorByCode creates a proxy error from a stable proxyCode using the
// default code and message. An empty message selects the default message.
func NewProxyErrorByCode(proxyCode, server, message string, cause error) *ProxyError {
	entry, ok := proxyCodeTable[proxyCode]
	if !ok {
		entry = proxyCodeTable[ProxyCodeUpstreamUnavailable]
		proxyCode = ProxyCodeUpstreamUnavailable
	}
	if message == "" {
		message = entry.message
	}
	return &ProxyError{Code: entry.code, ProxyCode: proxyCode, Server: server, Message: message, Cause: cause}
}

// ErrUpstreamUnavailable builds UPSTREAM_UNAVAILABLE for server.
func ErrUpstreamUnavailable(server string, cause error) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeUpstreamUnavailable, server, "", cause)
}

// ErrHandshakeFailed builds UPSTREAM_HANDSHAKE_FAILED for server.
func ErrHandshakeFailed(server string, cause error) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeHandshakeFailed, server, "", cause)
}

// ErrInstanceStopped builds INSTANCE_STOPPED for server.
func ErrInstanceStopped(server string) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeInstanceStopped, server, "", nil)
}

// ErrRequestTimeout builds REQUEST_TIMEOUT for server.
func ErrRequestTimeout(server string) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeRequestTimeout, server, "", nil)
}

// ErrSessionLost builds UPSTREAM_SESSION_LOST for server.
func ErrSessionLost(server string) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeSessionLost, server, "", nil)
}

// ErrProtocolError builds UPSTREAM_PROTOCOL_ERROR for server.
func ErrProtocolError(server string, cause error) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeProtocolError, server, "", cause)
}

// ErrNoUniqueClient builds NO_UNIQUE_CLIENT for server.
func ErrNoUniqueClient(server string, reason string) *ProxyError {
	return NewProxyErrorByCode(ProxyCodeNoUniqueClient, server, reason, nil)
}

// ErrProtocolMismatch builds PROTOCOL_MISMATCH listing supported versions.
func ErrProtocolMismatch(server, message string, supported []string, requested string) *ProxyError {
	out := NewProxyErrorByCode(ProxyCodeProtocolMismatch, server, message, nil)
	out.Supported = append([]string(nil), supported...)
	out.Requested = requested
	return out
}

// RequestError is a transport-level validation error carrying the HTTP status.
type RequestError struct {
	Status  int
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *RequestError) Error() string { return e.Message }

// Response builds the JSON-RPC error object for this transport error.
func (e *RequestError) Response(id json.RawMessage) *Message {
	return NewErrorResponse(id, e.Code, e.Message, e.Data)
}

// NewRequestError creates a transport validation error.
func NewRequestError(status, code int, message string) *RequestError {
	return &RequestError{Status: status, Code: code, Message: message}
}

// NewUnsupportedVersionError builds a -32022 error payload.
func NewUnsupportedVersionError(requested string) *RPCError {
	data, _ := json.Marshal(UnsupportedProtocolVersionData{Supported: []string{VersionModern}, Requested: requested})
	return &RPCError{
		Code:    CodeUnsupportedProtocolVersion,
		Message: fmt.Sprintf("protocol version %q is not supported", requested),
		Data:    data,
	}
}

// ErrorResponseFor converts any known error into a JSON-RPC error response.
func ErrorResponseFor(id json.RawMessage, err error) *Message {
	var proxyErr *ProxyError
	if errors.As(err, &proxyErr) {
		return proxyErr.Response(id)
	}
	var requestErr *RequestError
	if errors.As(err, &requestErr) {
		return requestErr.Response(id)
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return NewErrorResponse(id, rpcErr.Code, rpcErr.Message, rpcErr.Data)
	}
	return NewErrorResponse(id, CodeInternalError, "internal proxy error", nil)
}
