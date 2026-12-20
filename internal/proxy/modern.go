package proxy

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"sync"
	"time"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/upstream"
)

func (h *Handler) handleModernPost(w http.ResponseWriter, r *http.Request, name string, msg *protocol.Message, body []byte) {
	started := time.Now()
	if msg.Kind == protocol.KindResponse {
		h.writeJSONRPC(w, http.StatusBadRequest, protocol.NewErrorResponse(msg.ID, protocol.CodeInvalidRequest, "Modern clients must not send JSON-RPC responses", nil))
		return
	}
	if reqErr := protocol.ValidateModernRequest(r.Header, msg); reqErr != nil {
		id := json.RawMessage("null")
		if msg.HasID {
			id = msg.ID
		}
		h.writeJSONRPC(w, reqErr.Status, protocol.NewErrorResponse(id, reqErr.Code, reqErr.Message, reqErr.Data))
		return
	}
	ready, err := h.backend.EnsureServer(r.Context(), name)
	if err != nil {
		if msg.Kind == protocol.KindNotification {
			h.writeRPCError(w, http.StatusServiceUnavailable, nil, err)
			return
		}
		h.writeRPCError(w, http.StatusOK, msg.ID, err)
		h.audit(name, "", msg.Method, started, telemetry.OutcomeError, proxyErrorCode(err), msg.Params)
		return
	}
	if ready.Era != protocol.EraModern {
		if msg.Kind == protocol.KindRequest {
			h.audit(name, "", msg.Method, started, telemetry.OutcomeRejected, intCode(protocol.CodeProxyProtocolMismatch), msg.Params)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("This upstream server is locked to a Legacy protocol version. Fall back to a Legacy initialize request to use it.\n"))
		return
	}
	if msg.Kind == protocol.KindNotification {
		h.handleModernNotification(w, r, name, msg, body)
		return
	}
	h.handleModernRequest(w, r, name, msg, started)
}

func (h *Handler) handleModernNotification(w http.ResponseWriter, r *http.Request, name string, msg *protocol.Message, body []byte) {
	if msg.Method == protocol.MethodCancelled {
		h.log(name, "debug", "discarded Modern notifications/cancelled; Modern cancellation uses stream close")
		w.WriteHeader(http.StatusAccepted)
		return
	}
	extra := protocol.ForwardableMCPHeaders(r.Header)
	if err := h.backend.SendToUpstream(r.Context(), name, body, extra); err != nil {
		status := http.StatusServiceUnavailable
		var statusErr *upstream.HTTPStatusError
		if errors.As(err, &statusErr) {
			status = statusErr.Status
			if status < 400 || status > 599 {
				status = http.StatusBadGateway
			}
			if statusErr.RPCError != nil {
				h.writeJSONRPC(w, status, protocol.NewErrorResponse(nil, statusErr.RPCError.Code, statusErr.RPCError.Message, statusErr.RPCError.Data))
				return
			}
		}
		h.writeRPCError(w, status, nil, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *Handler) handleModernRequest(w http.ResponseWriter, r *http.Request, name string, msg *protocol.Message, started time.Time) {
	extra := protocol.ForwardableMCPHeaders(r.Header)
	kind := upstream.ForwardModernRequest
	if msg.Method == protocol.MethodSubscriptions {
		kind = upstream.ForwardModernListen
	}
	sink := newModernRequestSink(h, name, msg, started, w)
	if err := h.backend.ForwardRequest(r.Context(), name, "", kind, msg, extra, sink); err != nil {
		h.writeRPCError(w, http.StatusOK, msg.ID, err)
		h.audit(name, "", msg.Method, started, telemetry.OutcomeError, proxyErrorCode(err), msg.Params)
		return
	}
	select {
	case <-sink.done:
	case <-r.Context().Done():
		sink.CloseClient()
	}
}

type modernRequestSink struct {
	handler      *Handler
	server       string
	method       string
	downstreamID json.RawMessage
	params       json.RawMessage
	started      time.Time
	w            http.ResponseWriter

	mu               sync.Mutex
	contentType      string
	sse              *SSEStream
	headersCommitted bool
	responseWritten  bool
	clientGone       bool
	finalized        bool
	finalError       *protocol.RPCError

	done         chan struct{}
	doneOnce     sync.Once
	completeOnce sync.Once
}

func newModernRequestSink(h *Handler, server string, msg *protocol.Message, started time.Time, w http.ResponseWriter) *modernRequestSink {
	return &modernRequestSink{
		handler:      h,
		server:       server,
		method:       msg.Method,
		downstreamID: append(json.RawMessage(nil), msg.ID...),
		params:       append(json.RawMessage(nil), msg.Params...),
		started:      started,
		w:            w,
		done:         make(chan struct{}),
	}
}

// SetUpstreamContentType records the upstream HTTP response content type so
// JSON responses can be passed through without SSE wrapping.
func (s *modernRequestSink) SetUpstreamContentType(contentType string) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		return
	}
	s.mu.Lock()
	s.contentType = mediaType
	s.mu.Unlock()
}

func (s *modernRequestSink) DeliverRaw(raw []byte) {
	msg, err := protocol.ParseMessage(raw)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clientGone || s.finalized {
		return
	}
	switch msg.Kind {
	case protocol.KindResponse:
		if msg.Error != nil {
			copied := *msg.Error
			s.finalError = &copied
		}
		if s.contentType == "application/json" && !s.headersCommitted {
			s.writeJSONLocked(raw)
		} else {
			s.writeSSELocked(raw)
		}
		s.responseWritten = true
	case protocol.KindNotification, protocol.KindRequest:
		if s.contentType == "application/json" && !s.headersCommitted {
			s.contentType = "text/event-stream"
		}
		s.writeSSELocked(raw)
	}
}

func (s *modernRequestSink) writeJSONLocked(raw []byte) {
	if s.headersCommitted {
		return
	}
	s.headersCommitted = true
	s.w.Header().Set("Content-Type", "application/json")
	s.w.WriteHeader(http.StatusOK)
	_, _ = s.w.Write(raw)
}

func (s *modernRequestSink) writeSSELocked(raw []byte) {
	if !s.headersCommitted {
		stream, err := startSSE(s.w)
		if err != nil {
			s.headersCommitted = true
			s.clientGone = true
			return
		}
		s.sse = stream
		s.headersCommitted = true
	}
	if s.sse != nil {
		s.sse.WriteData(raw)
	}
}

func (s *modernRequestSink) Complete(err error) {
	s.completeOnce.Do(func() { s.complete(err) })
}

func (s *modernRequestSink) complete(err error) {
	s.mu.Lock()
	if err != nil && !s.responseWritten && !s.clientGone && !errors.Is(err, protocol.ErrRequestCancelled) {
		response := protocol.ErrorResponseFor(s.downstreamID, err)
		if raw, marshalErr := response.Bytes(); marshalErr == nil {
			if !s.headersCommitted && s.contentType == "application/json" {
				s.writeJSONLocked(raw)
			} else {
				s.writeSSELocked(raw)
			}
		}
	}
	if s.sse != nil {
		s.sse.Close()
	}
	s.finalized = true
	finalErr := s.finalError
	responseWritten := s.responseWritten
	clientGone := s.clientGone
	s.mu.Unlock()
	s.recordAudit(err, finalErr, responseWritten, clientGone)
	s.markDone()
}

func (s *modernRequestSink) CloseClient() {
	s.mu.Lock()
	s.clientGone = true
	if s.sse != nil {
		s.sse.Close()
	}
	s.mu.Unlock()
	s.markDone()
}

func (s *modernRequestSink) markDone() {
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *modernRequestSink) recordAudit(err error, finalErr *protocol.RPCError, responseWritten bool, clientGone bool) {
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
	case !responseWritten && clientGone:
		outcome = telemetry.OutcomeCancelled
	}
	s.handler.audit(s.server, "", s.method, s.started, outcome, code, s.params)
}
