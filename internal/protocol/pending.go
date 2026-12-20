package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// UpstreamRequestID is the globally unique id assigned on the shared upstream.
type UpstreamRequestID uint64

// PendingKind distinguishes forwarded downstream requests from proxy-internal
// control requests.
type PendingKind int

const (
	// PendingForward is a request forwarded on behalf of a downstream client.
	PendingForward PendingKind = iota
	// PendingInternal is a proxy-generated upstream control request.
	PendingInternal
)

// PendingRequest records one upstream request awaiting a response.
type PendingRequest struct {
	UpstreamID            UpstreamRequestID
	SessionID             string
	DownstreamID          json.RawMessage
	Method                string
	ProgressToken         json.RawMessage
	UpstreamProgressToken string
	StartedAt             time.Time
	Kind                  PendingKind
	// Opaque is caller-owned state associated with the request.
	Opaque any
}

// PendingTable is the per-instance request mapping table. It is safe for
// concurrent use; all methods hold the lock only for map operations.
type PendingTable struct {
	mu           sync.Mutex
	nextID       UpstreamRequestID
	byUpstream   map[UpstreamRequestID]*PendingRequest
	byProgress   map[string]*PendingRequest
	byDownstream map[string]*PendingRequest
}

// NewPendingTable creates an empty pending table.
func NewPendingTable() *PendingTable {
	return &PendingTable{
		byUpstream:   make(map[UpstreamRequestID]*PendingRequest),
		byProgress:   make(map[string]*PendingRequest),
		byDownstream: make(map[string]*PendingRequest),
	}
}

func downstreamIndexKey(sessionID string, downstreamID json.RawMessage) string {
	return sessionID + "\x00" + CanonicalIDKey(downstreamID)
}

// Allocate registers a request and returns its pending record plus the message
// rewritten with the upstream id and (when present) a remapped progressToken.
func (t *PendingTable) Allocate(sessionID string, kind PendingKind, opaque any, downstream *Message) (*PendingRequest, *Message, error) {
	if downstream == nil || downstream.Kind != KindRequest {
		return nil, nil, errors.New("only JSON-RPC requests can be allocated")
	}
	t.mu.Lock()
	t.nextID++
	id := t.nextID
	token, hasToken := downstream.GetProgressToken()
	pending := &PendingRequest{
		UpstreamID:   id,
		SessionID:    sessionID,
		DownstreamID: cloneRaw(downstream.ID),
		Method:       downstream.Method,
		StartedAt:    time.Now(),
		Kind:         kind,
		Opaque:       opaque,
	}
	if hasToken {
		pending.ProgressToken = token
		pending.UpstreamProgressToken = fmt.Sprintf("mcpproxy-%d", id)
		t.byProgress[pending.UpstreamProgressToken] = pending
	}
	t.byUpstream[id] = pending
	if sessionID != "" {
		t.byDownstream[downstreamIndexKey(sessionID, downstream.ID)] = pending
	}
	t.mu.Unlock()

	out := downstream.Clone()
	out.SetID(mustMarshal(uint64(id)))
	if hasToken {
		if err := out.SetProgressToken(mustMarshal(pending.UpstreamProgressToken)); err != nil {
			t.Finish(id)
			return nil, nil, fmt.Errorf("rewrite progress token: %w", err)
		}
	}
	return pending, out, nil
}

// LookupByDownstream finds a pending request by session and original id.
func (t *PendingTable) LookupByDownstream(sessionID string, downstreamID json.RawMessage) (PendingRequest, bool) {
	if sessionID == "" {
		return PendingRequest{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	pending, ok := t.byDownstream[downstreamIndexKey(sessionID, downstreamID)]
	if !ok {
		return PendingRequest{}, false
	}
	return *pending, true
}

// Lookup returns a copy of the pending record for upstreamID.
func (t *PendingTable) Lookup(upstreamID UpstreamRequestID) (PendingRequest, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pending, ok := t.byUpstream[upstreamID]
	if !ok {
		return PendingRequest{}, false
	}
	return *pending, true
}

// LookupByProgress resolves an upstream progressToken to its request.
func (t *PendingTable) LookupByProgress(token string) (PendingRequest, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pending, ok := t.byProgress[token]
	if !ok {
		return PendingRequest{}, false
	}
	return *pending, true
}

// Finish removes and returns the pending record. It reports false if the id
// was already completed or cancelled.
func (t *PendingTable) Finish(upstreamID UpstreamRequestID) (PendingRequest, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.removeLocked(upstreamID)
}

func (t *PendingTable) removeLocked(upstreamID UpstreamRequestID) (PendingRequest, bool) {
	pending, ok := t.byUpstream[upstreamID]
	if !ok {
		return PendingRequest{}, false
	}
	delete(t.byUpstream, upstreamID)
	if pending.UpstreamProgressToken != "" {
		delete(t.byProgress, pending.UpstreamProgressToken)
	}
	if pending.SessionID != "" {
		delete(t.byDownstream, downstreamIndexKey(pending.SessionID, pending.DownstreamID))
	}
	return *pending, true
}

// RemoveSession removes all pending requests belonging to sessionID.
func (t *PendingTable) RemoveSession(sessionID string) []PendingRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	var removed []PendingRequest
	for id, pending := range t.byUpstream {
		if pending.SessionID != sessionID {
			continue
		}
		removed = append(removed, *pending)
		delete(t.byUpstream, id)
		if pending.UpstreamProgressToken != "" {
			delete(t.byProgress, pending.UpstreamProgressToken)
		}
		delete(t.byDownstream, downstreamIndexKey(pending.SessionID, pending.DownstreamID))
	}
	return removed
}

// Clear removes every pending request and returns the removed records.
func (t *PendingTable) Clear() []PendingRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	removed := make([]PendingRequest, 0, len(t.byUpstream))
	for _, pending := range t.byUpstream {
		removed = append(removed, *pending)
	}
	t.byUpstream = make(map[UpstreamRequestID]*PendingRequest)
	t.byProgress = make(map[string]*PendingRequest)
	t.byDownstream = make(map[string]*PendingRequest)
	return removed
}

// Count returns the number of pending requests of all kinds.
func (t *PendingTable) Count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.byUpstream)
}

// CountForward returns the number of in-flight forwarded requests.
func (t *PendingTable) CountForward() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := 0
	for _, pending := range t.byUpstream {
		if pending.Kind == PendingForward {
			count++
		}
	}
	return count
}

// ExclusiveForward returns the single in-flight forwarded downstream request
// when it is the only one, implementing the unique-in-flight policy check.
func (t *PendingTable) ExclusiveForward() (PendingRequest, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var found *PendingRequest
	for _, pending := range t.byUpstream {
		if pending.Kind != PendingForward {
			continue
		}
		if found != nil {
			return PendingRequest{}, false
		}
		found = pending
	}
	if found == nil {
		return PendingRequest{}, false
	}
	return *found, true
}

// RestoreResponse restores the downstream request id on an upstream response.
func RestoreResponse(pending PendingRequest, upstream *Message) *Message {
	out := upstream.Clone()
	out.SetID(pending.DownstreamID)
	return out
}

// RestoreProgressNotification restores the original downstream progressToken
// on a notifications/progress message (top-level params.progressToken).
func RestoreProgressNotification(pending PendingRequest, notification *Message) (*Message, error) {
	out := notification.Clone()
	if len(pending.ProgressToken) == 0 {
		return out, nil
	}
	if err := out.SetParamRaw("progressToken", pending.ProgressToken); err != nil {
		return nil, fmt.Errorf("restore progress token: %w", err)
	}
	return out, nil
}

// NewCancelledNotification builds notifications/cancelled for an upstream id.
func NewCancelledNotification(upstreamID UpstreamRequestID, reason string) *Message {
	params := map[string]any{"requestId": uint64(upstreamID)}
	if reason != "" {
		params["reason"] = reason
	}
	return NewNotification(MethodCancelled, mustMarshal(params))
}

// ClonePending returns an independent copy of the pending request metadata
// including its opaque state reference.
func ClonePending(in PendingRequest) PendingRequest {
	out := in
	out.DownstreamID = cloneRaw(in.DownstreamID)
	out.ProgressToken = cloneRaw(in.ProgressToken)
	return out
}
