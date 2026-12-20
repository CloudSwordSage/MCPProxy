package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/upstream"
)

func marshalParams(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}

func responseWithID(response *protocol.Message, id json.RawMessage) *protocol.Message {
	if response == nil {
		return protocol.NewErrorResponse(id, protocol.CodeInternalError, "empty upstream response", nil)
	}
	out := response.Clone()
	out.SetID(id)
	return out
}

func (h *Handler) callControl(ctx context.Context, server, sessionID, method string, params any) (*protocol.Message, error) {
	request := protocol.NewRequest(json.RawMessage("0"), method, marshalParams(params))
	response, err := h.backend.CallUpstream(ctx, server, sessionID, request)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("empty upstream control response")
	}
	return response, nil
}

func (h *Handler) handleSubscriptionRequest(ctx context.Context, name string, ss *serverState, session *Session, msg *protocol.Message) *protocol.Message {
	uri, ok := msg.ParamString("uri")
	if !ok || uri == "" {
		return protocol.NewErrorResponse(msg.ID, protocol.CodeInvalidParams, "params.uri must be a non-empty string", nil)
	}
	ss.opsMu.Lock()
	defer ss.opsMu.Unlock()
	if msg.Method == "resources/subscribe" {
		return h.subscribeLocked(ctx, name, ss, session, msg, uri)
	}
	return h.unsubscribeLocked(ctx, name, ss, session, msg, uri)
}

func (h *Handler) subscribeLocked(ctx context.Context, name string, ss *serverState, session *Session, msg *protocol.Message, uri string) *protocol.Message {
	added, needUpstream := ss.subs.BeginSubscribe(session.ID, uri)
	if !added || !needUpstream {
		return protocol.NewResultResponse(msg.ID, json.RawMessage(`{}`))
	}
	response, err := h.callControl(ctx, name, session.ID, "resources/subscribe", map[string]any{"uri": uri})
	if err != nil {
		ss.subs.RollbackSubscribe(session.ID, uri)
		return protocol.ErrorResponseFor(msg.ID, err)
	}
	if response.Error != nil {
		ss.subs.RollbackSubscribe(session.ID, uri)
		return responseWithID(response, msg.ID)
	}
	return resultOrEmpty(msg.ID, response.Result)
}

func (h *Handler) unsubscribeLocked(ctx context.Context, name string, ss *serverState, session *Session, msg *protocol.Message, uri string) *protocol.Message {
	removed, needUpstream := ss.subs.BeginUnsubscribe(session.ID, uri)
	if !removed || !needUpstream {
		return protocol.NewResultResponse(msg.ID, json.RawMessage(`{}`))
	}
	response, err := h.callControl(ctx, name, session.ID, "resources/unsubscribe", map[string]any{"uri": uri})
	if err != nil {
		ss.subs.RollbackUnsubscribe(session.ID, uri)
		return protocol.ErrorResponseFor(msg.ID, err)
	}
	if response.Error != nil {
		ss.subs.RollbackUnsubscribe(session.ID, uri)
		return responseWithID(response, msg.ID)
	}
	return resultOrEmpty(msg.ID, response.Result)
}

func resultOrEmpty(id, result json.RawMessage) *protocol.Message {
	if len(result) == 0 {
		result = json.RawMessage(`{}`)
	}
	return protocol.NewResultResponse(id, result)
}

func (h *Handler) handleSetLevelRequest(ctx context.Context, name string, ss *serverState, session *Session, ready *upstream.ReadyInfo, msg *protocol.Message) *protocol.Message {
	level, ok := msg.ParamString("level")
	if !ok || !protocol.IsValidLogLevel(level) {
		return protocol.NewErrorResponse(msg.ID, protocol.CodeInvalidParams, "params.level must be a valid logging level", nil)
	}
	if !ready.HasCapability("logging") {
		return protocol.NewErrorResponse(msg.ID, protocol.CodeMethodNotFound, "upstream does not support logging", nil)
	}
	ss.opsMu.Lock()
	defer ss.opsMu.Unlock()
	aggregate, changed := ss.logLevels.PreviewSetLevel(session.ID, level)
	if !changed {
		ss.logLevels.CommitSetLevel(session.ID, level)
		return protocol.NewResultResponse(msg.ID, json.RawMessage(`{}`))
	}
	response, err := h.callControl(ctx, name, session.ID, "logging/setLevel", map[string]any{"level": aggregate})
	if err != nil {
		return protocol.ErrorResponseFor(msg.ID, err)
	}
	if response.Error != nil {
		return responseWithID(response, msg.ID)
	}
	ss.logLevels.CommitSetLevel(session.ID, level)
	return resultOrEmpty(msg.ID, response.Result)
}

func (h *Handler) closeSession(ss *serverState, session *Session, syncUpstream bool) {
	ss.mu.Lock()
	if ss.sessions[session.ID] == session {
		delete(ss.sessions, session.ID)
	}
	ss.mu.Unlock()
	if main := session.markClosed(); main != nil {
		main.Close()
	}
	h.backend.CancelUpstreamSession(ss.name, session.ID)
	for _, req := range ss.takeServerRequestsForSession(session.ID) {
		h.sendServerRequestError(ss.name, req.upstreamID, protocol.ErrNoUniqueClient(ss.name, "client session closed"))
	}
	emptied := ss.subs.RemoveSession(session.ID)
	ss.logLevels.RemoveSession(session.ID)
	if syncUpstream {
		h.asyncCleanupSubscriptions(ss, emptied)
		h.asyncSyncLogLevel(ss)
	}
}

func (h *Handler) asyncCleanupSubscriptions(ss *serverState, uris []string) {
	if len(uris) == 0 {
		return
	}
	go func() {
		for _, uri := range uris {
			ss.opsMu.Lock()
			if ss.subs.HasSubscribers(uri) {
				ss.opsMu.Unlock()
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			response, err := h.callControl(ctx, ss.name, "", "resources/unsubscribe", map[string]any{"uri": uri})
			cancel()
			ss.opsMu.Unlock()
			if err != nil || (response != nil && response.Error != nil) {
				h.log(ss.name, "warn", "failed to unsubscribe upstream for "+uri)
			}
		}
	}()
}

func (h *Handler) asyncSyncLogLevel(ss *serverState) {
	go func() {
		ss.opsMu.Lock()
		defer ss.opsMu.Unlock()
		aggregate := ss.logLevels.AggregateLevel()
		if aggregate == ss.logLevels.SyncedLevel() || !h.backend.HasCapability(ss.name, "logging") {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		response, err := h.callControl(ctx, ss.name, "", "logging/setLevel", map[string]any{"level": aggregate})
		if err != nil || (response != nil && response.Error != nil) {
			h.log(ss.name, "warn", "failed to synchronize upstream log level")
			return
		}
		ss.logLevels.SetSyncedLevel(aggregate)
	}()
}

// HandleLegacyNotification routes an async upstream notification to Legacy
// downstream sessions according to subscriptions, log thresholds and broadcasts.
func (h *Handler) HandleLegacyNotification(server string, raw []byte) {
	ss := h.existingServerState(server)
	if ss == nil {
		return
	}
	msg, err := protocol.ParseMessage(raw)
	if err != nil || msg.Kind != protocol.KindNotification {
		return
	}
	switch msg.Method {
	case protocol.MethodProgress:
		h.log(server, "debug", "dropped progress notification without matching request")
	case protocol.MethodResourcesUpdated:
		uri, ok := msg.ParamString("uri")
		if !ok {
			return
		}
		for _, sessionID := range ss.subs.SessionsForURI(uri) {
			h.writeSessionMain(ss, sessionID, raw)
		}
	case protocol.MethodMessage:
		level := protocol.ExtractLogMessageLevel(msg)
		for _, session := range ss.activeSessions() {
			if ss.logLevels.ShouldDeliver(session.ID, level) {
				h.writeSessionMain(ss, session.ID, raw)
			}
		}
	default:
		for _, session := range ss.activeSessions() {
			h.writeSessionMain(ss, session.ID, raw)
		}
	}
}

func (h *Handler) writeSessionMain(ss *serverState, sessionID string, raw []byte) {
	session := ss.getSession(sessionID)
	if session == nil {
		return
	}
	stream := session.currentMainStream()
	if stream == nil || !stream.WriteData(raw) {
		h.log(ss.name, "debug", "dropped notification for session without active independent stream")
	}
}

// HandleLegacyServerRequest processes an upstream server-initiated request
// arriving on an asynchronous stream (stdio or Legacy HTTP GET SSE).
func (h *Handler) HandleLegacyServerRequest(server string, raw []byte) {
	ss := h.existingServerState(server)
	if ss == nil {
		return
	}
	msg, err := protocol.ParseMessage(raw)
	if err != nil || msg.Kind != protocol.KindRequest {
		return
	}
	h.forwardUpstreamServerRequest(ss, nil, raw, nil)
}

func capabilityForMethod(method string) string {
	switch method {
	case protocol.MethodSamplingCreate:
		return "sampling"
	case protocol.MethodRootsList:
		return "roots"
	case protocol.MethodElicitation:
		return "elicitation"
	default:
		return ""
	}
}

func (h *Handler) forwardUpstreamServerRequest(ss *serverState, preferredSession *Session, raw []byte, preferredStream *SSEStream) {
	msg, err := protocol.ParseMessage(raw)
	if err != nil || msg.Kind != protocol.KindRequest {
		return
	}
	name := ss.name
	upstreamID := append(json.RawMessage(nil), msg.ID...)
	capName := capabilityForMethod(msg.Method)
	if capName == "" {
		h.sendRawUpstreamResponse(name, protocol.NewErrorResponse(upstreamID, protocol.CodeMethodNotFound, "upstream request method is not supported by the proxy", nil))
		return
	}
	sessionID, downstreamID, ok := h.backend.ExclusiveInFlight(name)
	if !ok {
		h.sendServerRequestError(name, upstreamID, protocol.ErrNoUniqueClient(name, "no unique in-flight downstream request"))
		return
	}
	if preferredSession != nil && preferredSession.ID != sessionID {
		h.sendServerRequestError(name, upstreamID, protocol.ErrNoUniqueClient(name, "in-flight request does not match the active stream"))
		return
	}
	session := ss.getSession(sessionID)
	if session == nil {
		h.sendServerRequestError(name, upstreamID, protocol.ErrNoUniqueClient(name, "in-flight client session is closed"))
		return
	}
	if !session.hasCapability(capName) {
		h.sendServerRequestError(name, upstreamID, protocol.ErrNoUniqueClient(name, "in-flight client lacks the required capability"))
		return
	}
	stream := h.pickServerRequestStream(ss, session, sessionID, downstreamID, preferredStream)
	if stream == nil {
		h.sendServerRequestError(name, upstreamID, protocol.ErrNoUniqueClient(name, "no active downstream stream for the in-flight request"))
		return
	}
	seq := ss.serverReqSeq.Add(1)
	downstreamIDRaw, _ := json.Marshal(fmt.Sprintf("proxy-%d", seq))
	key := stateKey(sessionID, protocol.CanonicalIDKey(downstreamIDRaw))
	pending := &pendingServerRequest{sessionID: sessionID, downstreamID: downstreamIDRaw, upstreamID: upstreamID, method: msg.Method}
	ss.putServerRequest(key, pending)
	if timeoutMs := h.backend.RequestTimeoutMs(name); timeoutMs > 0 {
		timer := time.AfterFunc(time.Duration(timeoutMs)*time.Millisecond, func() {
			if taken := ss.takeServerRequest(sessionID, downstreamIDRaw); taken != nil {
				h.sendServerRequestError(name, taken.upstreamID, protocol.ErrRequestTimeout(name))
			}
		})
		ss.setServerRequestTimer(key, timer)
	}
	forward := msg.Clone()
	forward.SetID(downstreamIDRaw)
	out, err := forward.Bytes()
	if err != nil || !stream.WriteData(out) {
		ss.takeServerRequest(sessionID, downstreamIDRaw)
		h.sendServerRequestError(name, upstreamID, protocol.ErrNoUniqueClient(name, "failed to deliver upstream request to the client stream"))
	}
}

func (h *Handler) pickServerRequestStream(ss *serverState, session *Session, sessionID string, downstreamID json.RawMessage, preferred *SSEStream) *SSEStream {
	if preferred != nil && !preferred.IsClosed() {
		return preferred
	}
	if stream := ss.requestStream(sessionID, downstreamID); stream != nil && !stream.IsClosed() {
		return stream
	}
	if main := session.currentMainStream(); main != nil && !main.IsClosed() {
		return main
	}
	return nil
}

func (h *Handler) sendServerRequestError(server string, upstreamID json.RawMessage, proxyErr *protocol.ProxyError) {
	h.sendRawUpstreamResponse(server, proxyErr.Response(upstreamID))
}

func (h *Handler) sendRawUpstreamResponse(server string, msg *protocol.Message) {
	raw, err := msg.Bytes()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.backend.SendToUpstream(ctx, server, raw, nil); err != nil {
		h.log(server, "debug", "failed to send response to upstream: "+err.Error())
	}
}

// DropServerRequests clears pending server requests without replying upstream.
func (h *Handler) DropServerRequests(server string) {
	ss := h.existingServerState(server)
	if ss == nil {
		return
	}
	for _, req := range ss.allServerRequests() {
		_ = req
	}
}

// RemoveServer closes all sessions for server and discards its routing state.
func (h *Handler) RemoveServer(server string) {
	h.mu.Lock()
	ss := h.servers[server]
	delete(h.servers, server)
	h.mu.Unlock()
	if ss == nil {
		return
	}
	ss.mu.Lock()
	sessions := make([]*Session, 0, len(ss.sessions))
	for _, session := range ss.sessions {
		sessions = append(sessions, session)
	}
	ss.mu.Unlock()
	for _, session := range sessions {
		h.closeSessionDetached(ss, session)
	}
	ss.mu.Lock()
	streams := make([]*SSEStream, 0, len(ss.requestStreams))
	for _, stream := range ss.requestStreams {
		streams = append(streams, stream)
	}
	ss.requestStreams = make(map[string]*SSEStream)
	ss.mu.Unlock()
	for _, stream := range streams {
		stream.Close()
	}
	for _, req := range ss.allServerRequests() {
		_ = req
	}
}

func (h *Handler) closeSessionDetached(ss *serverState, session *Session) {
	if main := session.markClosed(); main != nil {
		main.Close()
	}
	h.backend.CancelUpstreamSession(ss.name, session.ID)
	for _, req := range ss.takeServerRequestsForSession(session.ID) {
		h.sendServerRequestError(ss.name, req.upstreamID, protocol.ErrNoUniqueClient(ss.name, "server is disabled or removed"))
	}
	ss.subs.RemoveSession(session.ID)
	ss.logLevels.RemoveSession(session.ID)
}

// CloseAllSessions closes every downstream Legacy session (for port changes)
// while leaving upstream instances running.
func (h *Handler) CloseAllSessions() {
	h.mu.RLock()
	states := make([]*serverState, 0, len(h.servers))
	for _, ss := range h.servers {
		states = append(states, ss)
	}
	h.mu.RUnlock()
	for _, ss := range states {
		ss.mu.Lock()
		sessions := make([]*Session, 0, len(ss.sessions))
		for _, session := range ss.sessions {
			sessions = append(sessions, session)
		}
		ss.mu.Unlock()
		for _, session := range sessions {
			h.closeSession(ss, session, true)
		}
		ss.mu.Lock()
		streams := make([]*SSEStream, 0, len(ss.requestStreams))
		for _, stream := range ss.requestStreams {
			streams = append(streams, stream)
		}
		ss.mu.Unlock()
		for _, stream := range streams {
			stream.Close()
		}
	}
}

// SessionCount returns the number of active Legacy sessions for server.
func (h *Handler) SessionCount(server string) int {
	ss := h.existingServerState(server)
	if ss == nil {
		return 0
	}
	return ss.sessionCount()
}

// ReplayUpstreamState restores shared subscriptions and aggregate log level on
// a restarted upstream whose capability fingerprint stayed unchanged.
func (h *Handler) ReplayUpstreamState(server string) {
	ss := h.existingServerState(server)
	if ss == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, uri := range ss.subs.ActiveURIs() {
		response, err := h.callControl(ctx, server, "", "resources/subscribe", map[string]any{"uri": uri})
		if err != nil || (response != nil && response.Error != nil) {
			h.log(server, "warn", "failed to replay upstream subscription for "+uri)
		}
	}
	ss.opsMu.Lock()
	defer ss.opsMu.Unlock()
	if ss.sessionCount() == 0 || !h.backend.HasCapability(server, "logging") {
		return
	}
	aggregate := ss.logLevels.AggregateLevel()
	response, err := h.callControl(ctx, server, "", "logging/setLevel", map[string]any{"level": aggregate})
	if err != nil || (response != nil && response.Error != nil) {
		h.log(server, "warn", "failed to replay upstream logging level")
		return
	}
	ss.logLevels.SetSyncedLevel(aggregate)
}
