package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
)

// ForwardKind selects request cancellation and timeout semantics.
type ForwardKind int

const (
	// ForwardLegacyRequest follows Legacy rules: POST disconnect does not
	// cancel, explicit notifications/cancelled or session close do.
	ForwardLegacyRequest ForwardKind = iota
	// ForwardModernRequest cancels when ctx closes (downstream stream closes).
	ForwardModernRequest
	// ForwardModernListen is a long-lived Modern subscriptions/listen stream;
	// it is never subject to requestTimeoutMs.
	ForwardModernListen
)

// ForwardSink receives messages related to one forwarded request.
type ForwardSink interface {
	// DeliverRaw receives raw JSON-RPC notifications, server requests, or the
	// final response (with ids and progress tokens restored).
	DeliverRaw(raw []byte)
	// Complete is called exactly once when the request finishes. err is nil
	// when a final response was delivered via DeliverRaw.
	Complete(err error)
}

type forwardState struct {
	mu        sync.Mutex
	stopped   bool
	timer     *time.Timer
	cancelReq context.CancelFunc
}

func (s *forwardState) stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	timer := s.timer
	s.timer = nil
	s.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if s.cancelReq != nil {
		s.cancelReq()
	}
}

func (s *forwardState) setTimer(timer *time.Timer) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		timer.Stop()
		return
	}
	s.timer = timer
	s.mu.Unlock()
}

type forwardOwner struct {
	state *forwardState
	sink  ForwardSink
}

func ownerOf(pending protocol.PendingRequest) *forwardOwner {
	owner, _ := pending.Opaque.(*forwardOwner)
	return owner
}

func (r *InstanceRunner) currentRun() *instanceRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != telemetry.StateRunning {
		return nil
	}
	return r.run
}

// Ready returns the current ready info while the instance is running.
func (r *InstanceRunner) Ready() *ReadyInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != telemetry.StateRunning || r.run == nil {
		return nil
	}
	return r.run.ready
}

// ExclusiveForward returns the single in-flight forwarded downstream request,
// if exactly one exists.
func (r *InstanceRunner) ExclusiveForward() (string, json.RawMessage, bool) {
	run := r.currentRun()
	if run == nil {
		return "", nil, false
	}
	pending, ok := run.pending.ExclusiveForward()
	if !ok {
		return "", nil, false
	}
	return pending.SessionID, append(json.RawMessage(nil), pending.DownstreamID...), true
}

func (r *InstanceRunner) incErrors() {
	r.mu.Lock()
	r.totalErrors++
	r.mu.Unlock()
}

// ForwardRequest forwards one downstream request using the current upstream run.
func (r *InstanceRunner) ForwardRequest(ctx context.Context, sessionID string, kind ForwardKind, msg *protocol.Message, extraHeaders http.Header, sink ForwardSink) error {
	run := r.currentRun()
	if run == nil {
		return protocol.ErrUpstreamUnavailable(r.name, errors.New("upstream is not running"))
	}
	reqCtx, cancel := context.WithCancel(run.ctx)
	state := &forwardState{cancelReq: cancel}
	owner := &forwardOwner{state: state, sink: sink}
	pending, upstreamMsg, err := run.pending.Allocate(sessionID, protocol.PendingForward, owner, msg)
	if err != nil {
		cancel()
		return protocol.ErrProtocolError(r.name, err)
	}
	r.armRequestTimeout(run, pending.UpstreamID, kind)
	r.mu.Lock()
	r.totalRequests++
	r.mu.Unlock()
	raw, err := upstreamMsg.Bytes()
	if err != nil {
		r.completeWithError(run, pending.UpstreamID, protocol.ErrProtocolError(r.name, err), true, false, "")
		return nil
	}
	watchCtx := ctx
	if kind == ForwardLegacyRequest {
		watchCtx = nil
	}
	if watchCtx != nil {
		go r.watchDownstreamContext(run, pending.UpstreamID, watchCtx)
	}
	sendErr := run.conn.Send(reqCtx, raw, SendMeta{
		Message:      upstreamMsg,
		IsRequest:    true,
		UpstreamID:   pending.UpstreamID,
		ExtraHeaders: extraHeaders,
	})
	if sendErr != nil {
		r.handleForwardSendError(run, pending.UpstreamID, sendErr)
	}
	return nil
}

func (r *InstanceRunner) armRequestTimeout(run *instanceRun, id protocol.UpstreamRequestID, kind ForwardKind) {
	if kind == ForwardModernListen {
		return
	}
	eff := r.Effective()
	if eff.RequestTimeoutMs <= 0 {
		return
	}
	timeout := time.Duration(eff.RequestTimeoutMs) * time.Millisecond
	var state *forwardState
	if pending, ok := run.pending.Lookup(id); ok {
		if owner := ownerOf(pending); owner != nil {
			state = owner.state
		}
	}
	timer := time.AfterFunc(timeout, func() {
		r.timeoutPending(run, id)
	})
	if state != nil {
		state.setTimer(timer)
	}
}

func (r *InstanceRunner) watchDownstreamContext(run *instanceRun, id protocol.UpstreamRequestID, ctx context.Context) {
	select {
	case <-ctx.Done():
		r.cancelPending(run, id, "downstream closed request stream")
	case <-run.ctx.Done():
	}
}

func (r *InstanceRunner) timeoutPending(run *instanceRun, id protocol.UpstreamRequestID) {
	pending, ok := run.pending.Finish(id)
	if !ok {
		return
	}
	proxyErr := protocol.ErrRequestTimeout(r.name)
	owner := r.stopOwner(pending)
	if pending.Kind == protocol.PendingForward {
		r.notifyUpstreamCancel(run, pending, "request timeout")
		r.incErrors()
	}
	if owner != nil && owner.sink != nil {
		owner.sink.Complete(proxyErr)
	}
}

func (r *InstanceRunner) completeWithError(run *instanceRun, id protocol.UpstreamRequestID, err error, countError bool, cancelUpstream bool, reason string) {
	pending, ok := run.pending.Finish(id)
	if !ok {
		return
	}
	owner := r.stopOwner(pending)
	if cancelUpstream {
		r.notifyUpstreamCancel(run, pending, reason)
	}
	if countError && pending.Kind == protocol.PendingForward {
		r.incErrors()
	}
	if owner != nil && owner.sink != nil {
		owner.sink.Complete(err)
	}
}

func (r *InstanceRunner) stopOwner(pending protocol.PendingRequest) *forwardOwner {
	owner := ownerOf(pending)
	if owner != nil && owner.state != nil {
		owner.state.stop()
	}
	return owner
}

func (r *InstanceRunner) handleForwardSendError(run *instanceRun, id protocol.UpstreamRequestID, sendErr error) {
	if IsSessionLost(sendErr) {
		r.handleRunProblem(run, failureSessionLost, sendErr)
		return
	}
	r.completeWithError(run, id, protocol.ErrUpstreamUnavailable(r.name, sendErr), true, false, "")
}

func (r *InstanceRunner) handleStreamError(run *instanceRun, id protocol.UpstreamRequestID, err error) {
	r.completeWithError(run, id, protocol.ErrUpstreamUnavailable(r.name, err), true, false, "")
}

type contentTypeSink interface {
	SetUpstreamContentType(contentType string)
}

func (r *InstanceRunner) handleResponseContentType(run *instanceRun, id protocol.UpstreamRequestID, contentType string) {
	pending, ok := run.pending.Lookup(id)
	if !ok {
		return
	}
	owner := ownerOf(pending)
	if owner == nil || owner.sink == nil {
		return
	}
	if sink, ok := owner.sink.(contentTypeSink); ok {
		sink.SetUpstreamContentType(contentType)
	}
}

func (r *InstanceRunner) failAllPending(run *instanceRun, err error) {
	list := run.pending.Clear()
	for _, pending := range list {
		owner := r.stopOwner(pending)
		if pending.Kind == protocol.PendingForward && err != nil {
			r.incErrors()
		}
		if owner == nil || owner.sink == nil {
			continue
		}
		if err != nil {
			owner.sink.Complete(err)
		} else {
			owner.sink.Complete(protocol.ErrUpstreamUnavailable(r.name, nil))
		}
	}
}

func (r *InstanceRunner) notifyUpstreamCancel(run *instanceRun, pending protocol.PendingRequest, reason string) {
	if run.conn == nil || pending.Kind != protocol.PendingForward {
		return
	}
	if r.isHTTP() && run.ready != nil && run.ready.Era == protocol.EraModern {
		return
	}
	note := protocol.NewCancelledNotification(pending.UpstreamID, reason)
	raw, err := note.Bytes()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = run.conn.Send(ctx, raw, SendMeta{Message: note, IsRequest: false})
}

func (r *InstanceRunner) isHTTP() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.effective.Transport == "http"
}

// SendRaw sends a notification or JSON-RPC response to the current upstream.
func (r *InstanceRunner) SendRaw(ctx context.Context, raw []byte, extraHeaders http.Header) error {
	run := r.currentRun()
	if run == nil {
		return protocol.ErrUpstreamUnavailable(r.name, errors.New("upstream is not running"))
	}
	msg, err := protocol.ParseMessage(raw)
	if err != nil {
		return protocol.ErrProtocolError(r.name, err)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return run.conn.Send(ctx, raw, SendMeta{Message: msg, IsRequest: false, ExtraHeaders: extraHeaders})
}

// CancelDownstreamRequest cancels the pending request mapped from a downstream
// session id and original request id.
func (r *InstanceRunner) CancelDownstreamRequest(sessionID string, downstreamID json.RawMessage, reason string) bool {
	run := r.currentRun()
	if run == nil {
		return false
	}
	pending, ok := run.pending.LookupByDownstream(sessionID, downstreamID)
	if !ok {
		return false
	}
	return r.cancelPending(run, pending.UpstreamID, reason)
}

// CancelSession cancels every pending request belonging to a downstream session.
func (r *InstanceRunner) CancelSession(sessionID string) {
	run := r.currentRun()
	if run == nil {
		return
	}
	for _, pending := range run.pending.RemoveSession(sessionID) {
		owner := r.stopOwner(pending)
		r.notifyUpstreamCancel(run, pending, "session closed")
		if owner != nil && owner.sink != nil {
			owner.sink.Complete(protocol.ErrRequestCancelled)
		}
	}
}

func (r *InstanceRunner) cancelPending(run *instanceRun, id protocol.UpstreamRequestID, reason string) bool {
	pending, ok := run.pending.Finish(id)
	if !ok {
		return false
	}
	owner := r.stopOwner(pending)
	r.notifyUpstreamCancel(run, pending, reason)
	if owner != nil && owner.sink != nil {
		owner.sink.Complete(protocol.ErrRequestCancelled)
	}
	return true
}

type callResult struct {
	message *protocol.Message
	err     error
}

type callSink struct {
	results chan callResult
}

func (c *callSink) DeliverRaw(raw []byte) {
	msg, err := protocol.ParseMessage(raw)
	c.push(callResult{message: msg, err: err})
}

func (c *callSink) Complete(err error) {
	if err == nil {
		return
	}
	c.push(callResult{err: err})
}

func (c *callSink) push(result callResult) {
	select {
	case c.results <- result:
	default:
	}
}

// Call performs a synchronous proxy-internal request on the current upstream.
func (r *InstanceRunner) Call(ctx context.Context, sessionID string, msg *protocol.Message) (*protocol.Message, error) {
	run := r.currentRun()
	if run == nil {
		return nil, protocol.ErrUpstreamUnavailable(r.name, errors.New("upstream is not running"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sink := &callSink{results: make(chan callResult, 1)}
	reqCtx, cancel := context.WithCancel(run.ctx)
	state := &forwardState{cancelReq: cancel}
	owner := &forwardOwner{state: state, sink: sink}
	pending, upstreamMsg, err := run.pending.Allocate(sessionID, protocol.PendingInternal, owner, msg)
	if err != nil {
		cancel()
		return nil, protocol.ErrProtocolError(r.name, err)
	}
	raw, err := upstreamMsg.Bytes()
	if err != nil {
		r.cancelPending(run, pending.UpstreamID, "encode request")
		return nil, protocol.ErrProtocolError(r.name, err)
	}
	sendErr := run.conn.Send(reqCtx, raw, SendMeta{Message: upstreamMsg, IsRequest: true, UpstreamID: pending.UpstreamID})
	if sendErr != nil {
		if IsSessionLost(sendErr) {
			r.handleRunProblem(run, failureSessionLost, sendErr)
			return nil, protocol.ErrSessionLost(r.name)
		}
		r.cancelPending(run, pending.UpstreamID, "send failed")
		return nil, protocol.ErrUpstreamUnavailable(r.name, sendErr)
	}
	select {
	case result := <-sink.results:
		if result.err != nil {
			var proxyErr *protocol.ProxyError
			if errors.As(result.err, &proxyErr) {
				return nil, proxyErr
			}
			return nil, result.err
		}
		return result.message, nil
	case <-ctx.Done():
		r.cancelPending(run, pending.UpstreamID, "caller cancelled")
		return nil, ctx.Err()
	}
}

func (run *instanceRun) handleMessage(raw []byte) {
	msg, err := protocol.ParseMessage(raw)
	if err != nil {
		run.runner.handleRunProblem(run, failureProtocol, fmt.Errorf("invalid upstream JSON-RPC: %w", err))
		return
	}
	run.routeMessage(msg, raw)
}

func (run *instanceRun) routeMessage(msg *protocol.Message, raw []byte) {
	switch msg.Kind {
	case protocol.KindResponse:
		run.routeResponse(msg)
	case protocol.KindRequest:
		if run.ready != nil && run.ready.Era == protocol.EraLegacy && run.runner.hooks != nil {
			run.runner.hooks.HandleServerRequest(run.runner.name, raw)
		}
	case protocol.KindNotification:
		run.routeNotification(msg, raw)
	}
}

func (run *instanceRun) routeResponse(msg *protocol.Message) {
	id, ok := parseUpstreamID(msg.ID)
	if !ok {
		return
	}
	pending, ok := run.pending.Finish(id)
	if !ok {
		return
	}
	owner := run.runner.stopOwner(pending)
	restored := protocol.RestoreResponse(pending, msg)
	out, err := restored.Bytes()
	if owner == nil || owner.sink == nil {
		return
	}
	if err == nil {
		owner.sink.DeliverRaw(out)
	}
	owner.sink.Complete(nil)
}

func (run *instanceRun) routeNotification(msg *protocol.Message, raw []byte) {
	if token, ok := notificationProgressToken(msg); ok {
		if pending, found := run.pending.LookupByProgress(token); found {
			restored, err := protocol.RestoreProgressNotification(pending, msg)
			if err == nil {
				if out, err := restored.Bytes(); err == nil {
					deliverToPending(pending, out)
				}
			}
		}
		return
	}
	if meta, ok := msg.MetaObject(); ok {
		if rawSub, has := meta[protocol.MetaKeySubscriptionID]; has {
			run.routeSubscriptionNotification(msg, rawSub)
			return
		}
	}
	if run.ready != nil && run.ready.Era == protocol.EraModern {
		run.runner.log("debug", "proxy", "dropped modern upstream notification without subscription mapping")
		return
	}
	if run.runner.hooks != nil {
		run.runner.hooks.HandleNotification(run.runner.name, raw)
	}
}

func (run *instanceRun) routeSubscriptionNotification(msg *protocol.Message, rawSub json.RawMessage) {
	id, ok := parseUpstreamID(rawSub)
	if !ok {
		return
	}
	pending, found := run.pending.Lookup(id)
	if !found {
		return
	}
	rewritten := msg.Clone()
	if err := rewritten.SetMetaRaw(protocol.MetaKeySubscriptionID, pending.DownstreamID); err != nil {
		return
	}
	out, err := rewritten.Bytes()
	if err != nil {
		return
	}
	deliverToPending(pending, out)
}

func deliverToPending(pending protocol.PendingRequest, raw []byte) {
	owner := ownerOf(pending)
	if owner != nil && owner.sink != nil {
		owner.sink.DeliverRaw(raw)
	}
}

func notificationProgressToken(msg *protocol.Message) (string, bool) {
	params, err := msg.ParamsObject()
	if err != nil {
		return "", false
	}
	raw, ok := params["progressToken"]
	if !ok {
		return "", false
	}
	var token string
	if err := json.Unmarshal(raw, &token); err != nil {
		return "", false
	}
	return token, true
}

func parseUpstreamID(raw json.RawMessage) (protocol.UpstreamRequestID, bool) {
	var id uint64
	if err := json.Unmarshal(raw, &id); err != nil || id == 0 {
		return 0, false
	}
	return protocol.UpstreamRequestID(id), true
}
