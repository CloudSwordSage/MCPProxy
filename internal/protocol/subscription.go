package protocol

import (
	"encoding/json"
	"sort"
	"sync"
)

// SubscriptionIndex maintains per-session resource subscriptions and the
// shared upstream reference counts.
type SubscriptionIndex struct {
	mu        sync.Mutex
	bySession map[string]map[string]struct{}
	byURI     map[string]map[string]struct{}
}

// NewSubscriptionIndex creates an empty subscription index.
func NewSubscriptionIndex() *SubscriptionIndex {
	return &SubscriptionIndex{
		bySession: make(map[string]map[string]struct{}),
		byURI:     make(map[string]map[string]struct{}),
	}
}

// BeginSubscribe adds uri to sessionID. needUpstream is true when the shared
// refcount transitions 0 -> 1.
func (s *SubscriptionIndex) BeginSubscribe(sessionID, uri string) (added, needUpstream bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions := s.bySession[sessionID]
	if sessions == nil {
		sessions = make(map[string]struct{})
		s.bySession[sessionID] = sessions
	}
	if _, exists := sessions[uri]; exists {
		return false, false
	}
	sessions[uri] = struct{}{}
	uris := s.byURI[uri]
	if uris == nil {
		uris = make(map[string]struct{})
		s.byURI[uri] = uris
	}
	needUpstream = len(uris) == 0
	uris[sessionID] = struct{}{}
	return true, needUpstream
}

// RollbackSubscribe reverts an earlier BeginSubscribe after upstream failure.
func (s *SubscriptionIndex) RollbackSubscribe(sessionID, uri string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(sessionID, uri)
}

// BeginUnsubscribe removes uri from sessionID. needUpstream is true when the
// shared refcount transitions 1 -> 0.
func (s *SubscriptionIndex) BeginUnsubscribe(sessionID, uri string) (removed, needUpstream bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions := s.bySession[sessionID]
	if _, exists := sessions[uri]; !exists {
		return false, false
	}
	uris := s.byURI[uri]
	needUpstream = len(uris) == 1
	s.removeLocked(sessionID, uri)
	return true, needUpstream
}

// RollbackUnsubscribe restores a subscription after upstream failure.
func (s *SubscriptionIndex) RollbackUnsubscribe(sessionID, uri string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions := s.bySession[sessionID]
	if sessions == nil {
		sessions = make(map[string]struct{})
		s.bySession[sessionID] = sessions
	}
	sessions[uri] = struct{}{}
	uris := s.byURI[uri]
	if uris == nil {
		uris = make(map[string]struct{})
		s.byURI[uri] = uris
	}
	uris[sessionID] = struct{}{}
}

func (s *SubscriptionIndex) removeLocked(sessionID, uri string) {
	if sessions := s.bySession[sessionID]; sessions != nil {
		delete(sessions, uri)
		if len(sessions) == 0 {
			delete(s.bySession, sessionID)
		}
	}
	if uris := s.byURI[uri]; uris != nil {
		delete(uris, sessionID)
		if len(uris) == 0 {
			delete(s.byURI, uri)
		}
	}
}

// RemoveSession drops all subscriptions of sessionID and returns URIs whose
// shared refcount reached zero.
func (s *SubscriptionIndex) RemoveSession(sessionID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions := s.bySession[sessionID]
	if len(sessions) == 0 {
		return nil
	}
	var emptied []string
	for uri := range sessions {
		if uris := s.byURI[uri]; uris != nil {
			delete(uris, sessionID)
			if len(uris) == 0 {
				delete(s.byURI, uri)
				emptied = append(emptied, uri)
			}
		}
	}
	delete(s.bySession, sessionID)
	sort.Strings(emptied)
	return emptied
}

// SessionsForURI returns the sessions subscribed to uri.
func (s *SubscriptionIndex) SessionsForURI(uri string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	uris := s.byURI[uri]
	out := make([]string, 0, len(uris))
	for sessionID := range uris {
		out = append(out, sessionID)
	}
	sort.Strings(out)
	return out
}

// IsSubscribed reports whether sessionID subscribed to uri.
func (s *SubscriptionIndex) IsSubscribed(sessionID, uri string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.bySession[sessionID][uri]
	return ok
}

// HasSubscribers reports whether uri currently has at least one subscriber.
func (s *SubscriptionIndex) HasSubscribers(uri string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byURI[uri]) > 0
}

// ActiveURIs returns all URIs with at least one subscriber.
func (s *SubscriptionIndex) ActiveURIs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.byURI))
	for uri := range s.byURI {
		out = append(out, uri)
	}
	sort.Strings(out)
	return out
}

var logLevelSeverity = map[string]int{
	"debug": 0, "info": 1, "notice": 2, "warning": 3,
	"error": 4, "critical": 5, "alert": 6, "emergency": 7,
}

var severityNames = []string{"debug", "info", "notice", "warning", "error", "critical", "alert", "emergency"}

// IsValidLogLevel reports whether level is an MCP logging level.
func IsValidLogLevel(level string) bool {
	_, ok := logLevelSeverity[level]
	return ok
}

// LogLevelIndex tracks per-session logging thresholds and the aggregate level
// currently synchronized to the shared upstream.
type LogLevelIndex struct {
	mu            sync.Mutex
	sessionLevels map[string]string
	syncedLevel   string
}

// NewLogLevelIndex creates an empty log level index.
func NewLogLevelIndex() *LogLevelIndex {
	return &LogLevelIndex{
		sessionLevels: make(map[string]string),
		syncedLevel:   "debug",
	}
}

// PreviewSetLevel computes the aggregate upstream level if sessionID were set
// to level, and whether it differs from the currently synced level.
func (l *LogLevelIndex) PreviewSetLevel(sessionID, level string) (aggregate string, changed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	aggregate = l.aggregateLocked(sessionID, level)
	return aggregate, aggregate != l.syncedLevel
}

// CommitSetLevel records the session level after the upstream synchronization
// succeeded or was unnecessary, updating the synced aggregate.
func (l *LogLevelIndex) CommitSetLevel(sessionID, level string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if level == "" {
		delete(l.sessionLevels, sessionID)
	} else {
		l.sessionLevels[sessionID] = level
	}
	l.syncedLevel = l.aggregateLocked("", "")
}

// RemoveSession drops a closed session's level.
func (l *LogLevelIndex) RemoveSession(sessionID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.sessionLevels, sessionID)
}

// AggregateLevel returns the current desired aggregate threshold.
func (l *LogLevelIndex) AggregateLevel() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.aggregateLocked("", "")
}

// SyncedLevel returns the threshold currently known to be synced upstream.
func (l *LogLevelIndex) SyncedLevel() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.syncedLevel
}

// SetSyncedLevel records a successfully synchronized aggregate threshold.
func (l *LogLevelIndex) SetSyncedLevel(level string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if level == "" {
		level = "debug"
	}
	l.syncedLevel = level
}

// SessionLevel returns the threshold configured for sessionID ("" if unset).
func (l *LogLevelIndex) SessionLevel(sessionID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sessionLevels[sessionID]
}

// ShouldDeliver reports whether a log message at messageLevel passes the
// session's threshold. Unset sessions receive everything.
func (l *LogLevelIndex) ShouldDeliver(sessionID, messageLevel string) bool {
	l.mu.Lock()
	threshold := l.sessionLevels[sessionID]
	l.mu.Unlock()
	if threshold == "" {
		return true
	}
	messageSeverity, ok := logLevelSeverity[messageLevel]
	if !ok {
		return true
	}
	return messageSeverity >= logLevelSeverity[threshold]
}

func (l *LogLevelIndex) aggregateLocked(overrideID, overrideLevel string) string {
	hasUnset := false
	minSeverity := len(severityNames)
	hasSession := false
	for sessionID, level := range l.sessionLevels {
		if sessionID == overrideID && overrideID != "" {
			continue
		}
		hasSession = true
		if level == "" {
			hasUnset = true
			continue
		}
		if severity, ok := logLevelSeverity[level]; ok && severity < minSeverity {
			minSeverity = severity
		}
	}
	if overrideID != "" {
		hasSession = true
		if overrideLevel == "" {
			hasUnset = true
		} else if severity, ok := logLevelSeverity[overrideLevel]; ok && severity < minSeverity {
			minSeverity = severity
		}
	}
	if !hasSession || hasUnset || minSeverity >= len(severityNames) {
		return "debug"
	}
	return severityNames[minSeverity]
}

// ExtractLogMessageLevel reads params.level from a notifications/message body.
func ExtractLogMessageLevel(notification *Message) string {
	var params struct {
		Level string `json:"level"`
	}
	if err := json.Unmarshal(notification.Params, &params); err != nil {
		return ""
	}
	return params.Level
}
