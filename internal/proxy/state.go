package proxy

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"mcpproxy/internal/protocol"
)

// Session is one Legacy downstream MCP session.
type Session struct {
	ID                 string
	Server             string
	NegotiatedVersion  string
	ClientInfo         map[string]any
	ClientCapabilities map[string]any
	CreatedAt          time.Time

	mu         sync.Mutex
	closed     bool
	mainStream *SSEStream
}

func (s *Session) replaceMainStream(stream *SSEStream) *SSEStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		stream.Close()
		return nil
	}
	old := s.mainStream
	s.mainStream = stream
	return old
}

func (s *Session) currentMainStream() *SSEStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.mainStream
}

func (s *Session) clearMainStream(stream *SSEStream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mainStream == stream {
		s.mainStream = nil
	}
}

func (s *Session) markClosed() *SSEStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	main := s.mainStream
	s.mainStream = nil
	return main
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *Session) hasCapability(name string) bool {
	if s.ClientCapabilities == nil {
		return false
	}
	value, ok := s.ClientCapabilities[name]
	return ok && value != nil
}

type pendingServerRequest struct {
	sessionID    string
	downstreamID json.RawMessage
	upstreamID   json.RawMessage
	method       string
	timer        *time.Timer
}

type serverState struct {
	name string

	mu             sync.Mutex
	sessions       map[string]*Session
	requestStreams map[string]*SSEStream
	serverRequests map[string]*pendingServerRequest

	subs      *protocol.SubscriptionIndex
	logLevels *protocol.LogLevelIndex
	opsMu     sync.Mutex

	serverReqSeq atomic.Uint64
}

func newServerState(name string) *serverState {
	return &serverState{
		name:           name,
		sessions:       make(map[string]*Session),
		requestStreams: make(map[string]*SSEStream),
		serverRequests: make(map[string]*pendingServerRequest),
		subs:           protocol.NewSubscriptionIndex(),
		logLevels:      protocol.NewLogLevelIndex(),
	}
}

func stateKey(sessionID string, idKey string) string {
	return sessionID + "\x00" + idKey
}

func (ss *serverState) addSession(session *Session) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.sessions[session.ID] = session
}

func (ss *serverState) getSession(id string) *Session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	session := ss.sessions[id]
	if session == nil || session.isClosed() {
		return nil
	}
	return session
}

func (ss *serverState) activeSessions() []*Session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	out := make([]*Session, 0, len(ss.sessions))
	for _, session := range ss.sessions {
		if !session.isClosed() {
			out = append(out, session)
		}
	}
	return out
}

func (ss *serverState) sessionCount() int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	count := 0
	for _, session := range ss.sessions {
		if !session.isClosed() {
			count++
		}
	}
	return count
}

func (ss *serverState) registerRequestStream(sessionID string, downstreamID json.RawMessage, stream *SSEStream) {
	key := stateKey(sessionID, protocol.CanonicalIDKey(downstreamID))
	ss.mu.Lock()
	ss.requestStreams[key] = stream
	ss.mu.Unlock()
}

func (ss *serverState) unregisterRequestStream(sessionID string, downstreamID json.RawMessage, stream *SSEStream) {
	key := stateKey(sessionID, protocol.CanonicalIDKey(downstreamID))
	ss.mu.Lock()
	if ss.requestStreams[key] == stream {
		delete(ss.requestStreams, key)
	}
	ss.mu.Unlock()
}

func (ss *serverState) requestStream(sessionID string, downstreamID json.RawMessage) *SSEStream {
	key := stateKey(sessionID, protocol.CanonicalIDKey(downstreamID))
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.requestStreams[key]
}

func (ss *serverState) putServerRequest(key string, req *pendingServerRequest) {
	ss.mu.Lock()
	ss.serverRequests[key] = req
	ss.mu.Unlock()
}

func (ss *serverState) setServerRequestTimer(key string, timer *time.Timer) {
	ss.mu.Lock()
	req := ss.serverRequests[key]
	if req != nil && req.timer == nil {
		req.timer = timer
		ss.mu.Unlock()
		return
	}
	ss.mu.Unlock()
	timer.Stop()
}

func (ss *serverState) takeServerRequest(sessionID string, downstreamID json.RawMessage) *pendingServerRequest {
	key := stateKey(sessionID, protocol.CanonicalIDKey(downstreamID))
	ss.mu.Lock()
	req := ss.serverRequests[key]
	if req != nil {
		delete(ss.serverRequests, key)
	}
	ss.mu.Unlock()
	if req != nil && req.timer != nil {
		req.timer.Stop()
	}
	return req
}

// takeServerRequestsForSession removes and returns all pending server requests
// of one session.
func (ss *serverState) takeServerRequestsForSession(sessionID string) []*pendingServerRequest {
	ss.mu.Lock()
	var removed []*pendingServerRequest
	for key, req := range ss.serverRequests {
		if req.sessionID != sessionID {
			continue
		}
		removed = append(removed, req)
		delete(ss.serverRequests, key)
	}
	ss.mu.Unlock()
	for _, req := range removed {
		if req.timer != nil {
			req.timer.Stop()
		}
	}
	return removed
}

func (ss *serverState) allServerRequests() []*pendingServerRequest {
	ss.mu.Lock()
	removed := make([]*pendingServerRequest, 0, len(ss.serverRequests))
	for key, req := range ss.serverRequests {
		removed = append(removed, req)
		delete(ss.serverRequests, key)
	}
	ss.mu.Unlock()
	for _, req := range removed {
		if req.timer != nil {
			req.timer.Stop()
		}
	}
	return removed
}
