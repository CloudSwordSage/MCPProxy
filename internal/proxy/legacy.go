package proxy

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/upstream"
)

func (h *Handler) handleLegacyPost(w http.ResponseWriter, r *http.Request, name string, msg *protocol.Message, body []byte) {
	if !requireLegacyPostAccept(w, r) {
		return
	}
	if msg.Kind == protocol.KindRequest && msg.Method == protocol.MethodInitialize {
		h.handleLegacyInitialize(w, r, name, msg)
		return
	}
	sessionID := r.Header.Get(protocol.HeaderSessionID)
	if sessionID == "" {
		http.Error(w, "Mcp-Session-Id header is required", http.StatusBadRequest)
		return
	}
	ss := h.getServerState(name)
	session := ss.getSession(sessionID)
	if session == nil {
		http.Error(w, "unknown or closed session", http.StatusNotFound)
		return
	}
	if version := strings.TrimSpace(r.Header.Get(protocol.HeaderProtocolVersion)); version != "" && version != session.NegotiatedVersion {
		http.Error(w, "MCP-Protocol-Version does not match the session version", http.StatusBadRequest)
		return
	}
	switch msg.Kind {
	case protocol.KindNotification:
		h.handleLegacyClientNotification(r, name, ss, session, msg, body)
		w.WriteHeader(http.StatusAccepted)
	case protocol.KindResponse:
		h.handleLegacyClientResponse(name, ss, session, msg)
		w.WriteHeader(http.StatusAccepted)
	case protocol.KindRequest:
		h.handleLegacyRequest(w, r, name, ss, session, msg)
	default:
		http.Error(w, "invalid message", http.StatusBadRequest)
	}
}

func newSessionID() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func decodeMapField(params map[string]json.RawMessage, key string) map[string]any {
	raw, ok := params[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func (h *Handler) handleLegacyInitialize(w http.ResponseWriter, r *http.Request, name string, msg *protocol.Message) {
	started := time.Now()
	requested, ok := msg.ParamString("protocolVersion")
	if !ok || requested == "" {
		h.writeJSONRPC(w, http.StatusOK, protocol.NewErrorResponse(msg.ID, protocol.CodeInvalidParams, "params.protocolVersion is required", nil))
		h.audit(name, "", msg.Method, started, telemetry.OutcomeRejected, intCode(protocol.CodeInvalidParams), msg.Params)
		return
	}
	ready, err := h.backend.EnsureServer(r.Context(), name)
	if err != nil {
		h.writeRPCError(w, http.StatusOK, msg.ID, err)
		h.audit(name, "", msg.Method, started, telemetry.OutcomeError, proxyErrorCode(err), msg.Params)
		return
	}
	if ready.Era != protocol.EraLegacy {
		mismatch := protocol.ErrProtocolMismatch(name, "upstream server is locked to a modern protocol version", []string{protocol.VersionModern}, requested)
		h.writeJSONRPC(w, http.StatusOK, mismatch.Response(msg.ID))
		h.audit(name, "", msg.Method, started, telemetry.OutcomeRejected, intCode(mismatch.Code), msg.Params)
		return
	}
	sessionID, err := newSessionID()
	if err != nil {
		h.writeRPCError(w, http.StatusOK, msg.ID, errors.New("failed to generate session id"))
		return
	}
	response, err := protocol.RewriteInitializeResponse(ready.InitCache, msg.ID, requested)
	if err != nil {
		h.writeRPCError(w, http.StatusOK, msg.ID, err)
		h.audit(name, "", msg.Method, started, telemetry.OutcomeError, nil, msg.Params)
		return
	}
	params, _ := msg.ParamsObject()
	session := &Session{
		ID:                 sessionID,
		Server:             name,
		NegotiatedVersion:  protocol.NegotiateLegacyVersion(requested),
		ClientInfo:         decodeMapField(params, "clientInfo"),
		ClientCapabilities: decodeMapField(params, "capabilities"),
		CreatedAt:          time.Now(),
	}
	ss := h.getServerState(name)
	ss.addSession(session)
	w.Header().Set(protocol.HeaderSessionID, sessionID)
	h.writeJSONRPC(w, http.StatusOK, response)
	h.audit(name, sessionID, msg.Method, started, telemetry.OutcomeOK, nil, msg.Params)
}

func (h *Handler) serveGet(w http.ResponseWriter, r *http.Request, name string) {
	if h.isModernEndpointRequest(r, name) {
		w.Header().Set("Allow", modernAllowMethods)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !hasAccept(r.Header, "text/event-stream") {
		http.Error(w, "Accept header must include text/event-stream", http.StatusNotAcceptable)
		return
	}
	sessionID := r.Header.Get(protocol.HeaderSessionID)
	if sessionID == "" {
		http.Error(w, "Mcp-Session-Id header is required", http.StatusBadRequest)
		return
	}
	ss := h.getServerState(name)
	session := ss.getSession(sessionID)
	if session == nil {
		http.Error(w, "unknown or closed session", http.StatusNotFound)
		return
	}
	if version := strings.TrimSpace(r.Header.Get(protocol.HeaderProtocolVersion)); version != "" && version != session.NegotiatedVersion {
		http.Error(w, "MCP-Protocol-Version does not match the session version", http.StatusBadRequest)
		return
	}
	stream, err := startSSE(w)
	if err != nil {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	if old := session.replaceMainStream(stream); old != nil {
		old.Close()
	}
	defer func() {
		stream.Close()
		session.clearMainStream(stream)
	}()
	select {
	case <-stream.Done():
	case <-r.Context().Done():
		stream.Close()
	}
}

func (h *Handler) serveDelete(w http.ResponseWriter, r *http.Request, name string) {
	if h.isModernEndpointRequest(r, name) {
		w.Header().Set("Allow", modernAllowMethods)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sessionID := r.Header.Get(protocol.HeaderSessionID)
	if sessionID == "" {
		http.Error(w, "Mcp-Session-Id header is required", http.StatusBadRequest)
		return
	}
	ss := h.getServerState(name)
	session := ss.getSession(sessionID)
	if session == nil {
		http.Error(w, "unknown or closed session", http.StatusNotFound)
		return
	}
	h.closeSession(ss, session, true)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleLegacyClientNotification(r *http.Request, name string, ss *serverState, session *Session, msg *protocol.Message, body []byte) {
	_ = ss
	switch msg.Method {
	case protocol.MethodInitialized:
		return
	case protocol.MethodCancelled:
		params, err := msg.ParamsObject()
		if err != nil {
			return
		}
		rawID, ok := params["requestId"]
		if !ok {
			return
		}
		reason := ""
		if rawReason, ok := params["reason"]; ok {
			_ = json.Unmarshal(rawReason, &reason)
		}
		h.backend.CancelUpstreamRequest(name, session.ID, rawID, reason)
	case protocol.MethodRootsListChanged:
		h.log(name, "debug", "discarded notifications/roots/list_changed from Legacy client")
	default:
		if err := h.backend.SendToUpstream(r.Context(), name, body, nil); err != nil {
			h.log(name, "warn", "failed to forward client notification: "+err.Error())
		}
	}
}

func (h *Handler) handleLegacyClientResponse(name string, ss *serverState, session *Session, msg *protocol.Message) {
	pending := ss.takeServerRequest(session.ID, msg.ID)
	if pending == nil {
		return
	}
	reply := msg.Clone()
	reply.SetID(pending.upstreamID)
	raw, err := reply.Bytes()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.backend.SendToUpstream(ctx, name, raw, nil); err != nil {
		h.log(name, "warn", "failed to forward client response to upstream: "+err.Error())
	}
}

func (h *Handler) handleLegacyRequest(w http.ResponseWriter, r *http.Request, name string, ss *serverState, session *Session, msg *protocol.Message) {
	started := time.Now()
	ready, err := h.backend.EnsureServer(r.Context(), name)
	if err != nil {
		h.audit(name, session.ID, msg.Method, started, telemetry.OutcomeError, proxyErrorCode(err), msg.Params)
		h.writeSSEErrorResponse(w, msg.ID, err)
		return
	}
	if ready.Era != protocol.EraLegacy {
		mismatch := protocol.ErrProtocolMismatch(name, "upstream server is locked to a modern protocol version", []string{protocol.VersionModern}, session.NegotiatedVersion)
		h.audit(name, session.ID, msg.Method, started, telemetry.OutcomeRejected, intCode(mismatch.Code), msg.Params)
		h.writeSSEErrorResponse(w, msg.ID, mismatch)
		return
	}
	switch msg.Method {
	case "resources/subscribe", "resources/unsubscribe":
		final := h.handleSubscriptionRequest(r.Context(), name, ss, session, msg)
		h.auditFinalResponse(name, session.ID, msg, started, final)
		h.writeSSESingleResponse(w, final)
		return
	case "logging/setLevel":
		final := h.handleSetLevelRequest(r.Context(), name, ss, session, ready, msg)
		h.auditFinalResponse(name, session.ID, msg, started, final)
		h.writeSSESingleResponse(w, final)
		return
	}
	stream, err := startSSE(w)
	if err != nil {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	sink := newLegacyRequestSink(h, ss, session, stream, msg, started)
	ss.registerRequestStream(session.ID, msg.ID, stream)
	if err := h.backend.ForwardRequest(r.Context(), name, session.ID, upstream.ForwardLegacyRequest, msg, nil, sink); err != nil {
		sink.Complete(err)
	}
	select {
	case <-sink.done:
	case <-r.Context().Done():
		stream.Close()
	}
}

func (h *Handler) auditFinalResponse(name, sessionID string, msg *protocol.Message, started time.Time, final *protocol.Message) {
	outcome := telemetry.OutcomeOK
	var code *int
	if final != nil && final.Error != nil {
		outcome = telemetry.OutcomeError
		code = intCode(final.Error.Code)
	}
	h.audit(name, sessionID, msg.Method, started, outcome, code, msg.Params)
}

func (h *Handler) writeSSEErrorResponse(w http.ResponseWriter, id json.RawMessage, err error) {
	h.writeSSESingleResponse(w, protocol.ErrorResponseFor(id, err))
}

func (h *Handler) writeSSESingleResponse(w http.ResponseWriter, final *protocol.Message) {
	stream, err := startSSE(w)
	if err != nil {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	defer stream.Close()
	if final == nil {
		return
	}
	if raw, err := final.Bytes(); err == nil {
		stream.WriteData(raw)
	}
}

type legacyRequestSink struct {
	handler        *Handler
	state          *serverState
	session        *Session
	stream         *SSEStream
	downstreamMsg  *protocol.Message
	started        time.Time
	done           chan struct{}
	doneOnce       sync.Once
	mu             sync.Mutex
	finalDelivered bool
	finalError     *protocol.RPCError
}

func newLegacyRequestSink(h *Handler, ss *serverState, session *Session, stream *SSEStream, msg *protocol.Message, started time.Time) *legacyRequestSink {
	return &legacyRequestSink{
		handler:       h,
		state:         ss,
		session:       session,
		stream:        stream,
		downstreamMsg: msg,
		started:       started,
		done:          make(chan struct{}),
	}
}

func (s *legacyRequestSink) DeliverRaw(raw []byte) {
	msg, err := protocol.ParseMessage(raw)
	if err != nil {
		return
	}
	switch msg.Kind {
	case protocol.KindRequest:
		s.handler.forwardUpstreamServerRequest(s.state, s.session, raw, s.stream)
	case protocol.KindResponse:
		s.mu.Lock()
		s.finalDelivered = true
		if msg.Error != nil {
			copied := *msg.Error
			s.finalError = &copied
		}
		s.mu.Unlock()
		if !s.stream.WriteData(raw) {
			s.handler.log(s.state.name, "debug", "final Legacy response dropped: POST stream is closed")
		}
	case protocol.KindNotification:
		if !s.stream.WriteData(raw) {
			main := s.session.currentMainStream()
			if main == nil || !main.WriteData(raw) {
				s.handler.log(s.state.name, "debug", "Legacy request notification dropped: no active stream")
			}
		}
	}
}

func (s *legacyRequestSink) Complete(err error) {
	s.mu.Lock()
	delivered := s.finalDelivered
	s.mu.Unlock()
	if err != nil && !delivered && !errors.Is(err, protocol.ErrRequestCancelled) {
		if raw, marshalErr := protocol.ErrorResponseFor(s.downstreamMsg.ID, err).Bytes(); marshalErr == nil {
			s.stream.WriteData(raw)
		}
	}
	s.stream.Close()
	s.state.unregisterRequestStream(s.session.ID, s.downstreamMsg.ID, s.stream)
	s.recordAudit(err)
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *legacyRequestSink) recordAudit(err error) {
	s.mu.Lock()
	finalErr := s.finalError
	s.mu.Unlock()
	outcome := telemetry.OutcomeOK
	var code *int
	switch {
	case err != nil && errors.Is(err, protocol.ErrRequestCancelled):
		outcome = telemetry.OutcomeCancelled
	case err != nil:
		outcome = telemetry.OutcomeError
		code = proxyErrorCode(err)
	case finalErr != nil:
		outcome = telemetry.OutcomeError
		code = intCode(finalErr.Code)
	}
	s.handler.audit(s.state.name, s.session.ID, s.downstreamMsg.Method, s.started, outcome, code, s.downstreamMsg.Params)
}
