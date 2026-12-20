package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
)

const (
	maxRequestBodyBytes = 4 << 20
	listenHost          = "127.0.0.1"
	legacyAllowMethods  = "POST, GET, DELETE"
	modernAllowMethods  = "POST"
)

// Handler implements the downstream Streamable HTTP endpoint for both
// protocol eras.
type Handler struct {
	backend Backend
	port    atomic.Int32

	mu      sync.RWMutex
	servers map[string]*serverState
}

// NewHandler creates a proxy handler bound to the given loopback port.
func NewHandler(backend Backend, port int) *Handler {
	handler := &Handler{backend: backend, servers: make(map[string]*serverState)}
	handler.port.Store(int32(port))
	return handler
}

// SetPort updates the port used for Host and Origin validation.
func (h *Handler) SetPort(port int) { h.port.Store(int32(port)) }

func (h *Handler) getServerState(name string) *serverState {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.servers[name]
	if state == nil {
		state = newServerState(name)
		h.servers[name] = state
	}
	return state
}

func (h *Handler) existingServerState(name string) *serverState {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.servers[name]
}

// ServeHTTP serves only /<mcpname>/mcp on the loopback listener.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.validateHostAndOrigin(r) {
		http.Error(w, "forbidden host or origin", http.StatusForbidden)
		return
	}
	name, ok := parseMCPPath(r.URL.Path)
	if !ok || !h.backend.EnabledServer(name) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodPost:
		h.servePost(w, r, name)
	case http.MethodGet:
		h.serveGet(w, r, name)
	case http.MethodDelete:
		h.serveDelete(w, r, name)
	default:
		allow := legacyAllowMethods
		if h.isModernEndpointRequest(r, name) {
			allow = modernAllowMethods
		}
		w.Header().Set("Allow", allow)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) validateHostAndOrigin(r *http.Request) bool {
	port := int(h.port.Load())
	hostOK := false
	for _, allowed := range []string{
		fmt.Sprintf("%s:%d", listenHost, port),
		fmt.Sprintf("localhost:%d", port),
	} {
		if strings.EqualFold(r.Host, allowed) {
			hostOK = true
			break
		}
	}
	if !hostOK {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) > 1 {
		return false
	}
	for _, allowed := range []string{
		fmt.Sprintf("http://%s:%d", listenHost, port),
		fmt.Sprintf("http://localhost:%d", port),
	} {
		if strings.EqualFold(origins[0], allowed) {
			return true
		}
	}
	return false
}

func parseMCPPath(path string) (string, bool) {
	if !strings.HasPrefix(path, "/") {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "mcp" {
		return "", false
	}
	return parts[0], true
}

func (h *Handler) isModernEndpointRequest(r *http.Request, name string) bool {
	headerVersion := strings.TrimSpace(r.Header.Get(protocol.HeaderProtocolVersion))
	if protocol.IsModernOrNewer(headerVersion) {
		return true
	}
	return h.backend.CurrentEra(name) == string(protocol.EraModern)
}

func (h *Handler) servePost(w http.ResponseWriter, r *http.Request, name string) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	if r.ContentLength > maxRequestBodyBytes {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodyBytes+1))
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	if len(body) > maxRequestBodyBytes {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	msg, err := protocol.ParseMessage(body)
	if err != nil {
		h.writeParseError(w, err)
		return
	}
	if isModernMessage(msg, r.Header.Get(protocol.HeaderProtocolVersion)) {
		h.handleModernPost(w, r, name, msg, body)
		return
	}
	h.handleLegacyPost(w, r, name, msg, body)
}

func isModernMessage(msg *protocol.Message, headerVersion string) bool {
	if _, present := metaProtocolVersionPresence(msg); present {
		return true
	}
	return protocol.IsModernOrNewer(strings.TrimSpace(headerVersion))
}

func metaProtocolVersionPresence(msg *protocol.Message) (string, bool) {
	meta, ok := msg.MetaObject()
	if !ok {
		return "", false
	}
	raw, ok := meta[protocol.MetaKeyProtocolVersion]
	if !ok {
		return "", false
	}
	var version string
	_ = json.Unmarshal(raw, &version)
	return version, true
}

func (h *Handler) writeParseError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, protocol.ErrBatchNotSupported):
		h.writeJSONRPC(w, http.StatusBadRequest, protocol.NewErrorResponse(nil, protocol.CodeInvalidRequest, "batch JSON-RPC arrays are not supported", nil))
	case errors.Is(err, protocol.ErrInvalidMessage):
		h.writeJSONRPC(w, http.StatusBadRequest, protocol.NewErrorResponse(nil, protocol.CodeInvalidRequest, "invalid JSON-RPC request", nil))
	default:
		h.writeJSONRPC(w, http.StatusBadRequest, protocol.NewErrorResponse(nil, protocol.CodeParseError, "parse error", nil))
	}
}

func (h *Handler) writeJSONRPC(w http.ResponseWriter, status int, msg *protocol.Message) {
	data, err := msg.Bytes()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func (h *Handler) writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, err error) {
	h.writeJSONRPC(w, status, protocol.ErrorResponseFor(id, err))
}

func (h *Handler) log(server, level, text string) {
	h.backend.RecordLog(server, level, "proxy", text)
}

func shortSession(sessionID string) string {
	if sessionID == "" {
		return "-"
	}
	if len(sessionID) > 8 {
		return sessionID[:8]
	}
	return sessionID
}

func (h *Handler) audit(server, sessionID, method string, started time.Time, outcome string, errCode *int, params json.RawMessage) {
	entry := telemetry.AuditEntry{
		Timestamp:     time.Now(),
		Server:        server,
		Session:       shortSession(sessionID),
		Method:        method,
		DurationMs:    time.Since(started).Milliseconds(),
		Outcome:       outcome,
		ErrorCode:     errCode,
		ParamsSummary: h.backend.SummarizeParams(server, params),
	}
	h.backend.RecordAudit(entry)
}

func proxyErrorCode(err error) *int {
	var proxyErr *protocol.ProxyError
	if errors.As(err, &proxyErr) {
		code := proxyErr.Code
		return &code
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		code := rpcErr.Code
		return &code
	}
	var requestErr *protocol.RequestError
	if errors.As(err, &requestErr) {
		code := requestErr.Code
		return &code
	}
	return nil
}

func intCode(code int) *int { return &code }

func hasAccept(headers http.Header, mediaType string) bool {
	values := headers.Values("Accept")
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			base, _, _ := strings.Cut(item, ";")
			if strings.EqualFold(strings.TrimSpace(base), mediaType) {
				return true
			}
		}
	}
	return false
}

func requireLegacyPostAccept(w http.ResponseWriter, r *http.Request) bool {
	if hasAccept(r.Header, "application/json") && hasAccept(r.Header, "text/event-stream") {
		return true
	}
	http.Error(w, "Accept header must include application/json and text/event-stream", http.StatusNotAcceptable)
	return false
}
