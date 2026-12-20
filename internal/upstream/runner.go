package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
)

// Coordinator receives lifecycle and routing callbacks from a runner.
type Coordinator interface {
	OnInstanceState(run *InstanceRunner)
	OnUpstreamReady(run *InstanceRunner, previous *RuntimeHistory, current *ReadyInfo)
	HandleNotification(server string, raw []byte)
	HandleServerRequest(server string, raw []byte)
	RecordLog(server, level, source, text string)
}

// RuntimeHistory stores the last successful handshake state for fingerprint
// comparison across restarts.
type RuntimeHistory struct {
	Era               protocol.Era
	NegotiatedVersion string
	LegacyCache       *protocol.InitCache
}

// ReadyInfo is the immutable readiness view of a running upstream instance.
type ReadyInfo struct {
	Era               protocol.Era
	NegotiatedVersion string
	InitCache         *protocol.InitCache
	Discover          *protocol.DiscoverCache
	Capabilities      map[string]json.RawMessage
}

// HasCapability reports whether the upstream declared a capability object.
func (r *ReadyInfo) HasCapability(name string) bool {
	if r == nil {
		return false
	}
	raw, ok := r.Capabilities[name]
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null" && trimmed != "false"
}

// Failure categories used to map errors to proxy error codes.
type failureKind int

const (
	failureNone failureKind = iota
	failureStart
	failureHandshake
	failureRuntime
	failureProtocol
	failureSessionLost
)

type startAttempt struct {
	generation uint64
	done       chan struct{}
	finishOnce sync.Once
	err        error
	kind       failureKind
	cancel     context.CancelFunc

	causeMu   sync.Mutex
	causeKind failureKind
	causeErr  error
}

func (a *startAttempt) finish(err error, kind failureKind) {
	a.finishOnce.Do(func() {
		a.err = err
		a.kind = kind
		close(a.done)
	})
}

func (a *startAttempt) setCause(kind failureKind, err error) {
	a.causeMu.Lock()
	defer a.causeMu.Unlock()
	if a.causeErr == nil {
		a.causeKind = kind
		a.causeErr = err
	}
}

func (a *startAttempt) cause() (failureKind, error) {
	a.causeMu.Lock()
	defer a.causeMu.Unlock()
	return a.causeKind, a.causeErr
}

type instanceRun struct {
	runner     *InstanceRunner
	conn       Conn
	pending    *protocol.PendingTable
	ctx        context.Context
	cancel     context.CancelFunc
	ready      *ReadyInfo
	startedAt  time.Time
	pid        *int
	generation uint64
}

// RunnerStatus is the mutable runtime status of one runner.
type RunnerStatus struct {
	State             telemetry.InstanceState
	ManualStop        bool
	Era               string
	NegotiatedVersion string
	PID               *int
	StartedAt         *time.Time
	Restarts          int
	InFlight          int
	TotalRequests     uint64
	TotalErrors       uint64
	LastError         string
}

// InstanceRunner owns one configured server's single upstream instance.
type InstanceRunner struct {
	name          string
	hooks         Coordinator
	clientVersion string

	lifecycleMu sync.Mutex

	mu              sync.Mutex
	effective       config.EffectiveServerConfig
	state           telemetry.InstanceState
	manualStop      bool
	shuttingDown    bool
	generation      uint64
	run             *instanceRun
	ready           *ReadyInfo
	history         *RuntimeHistory
	attempt         *startAttempt
	attemptCount    int
	restarts        int
	totalRequests   uint64
	totalErrors     uint64
	lastError       string
	lastFailureKind failureKind
	lastFailureSeq  uint64
	backoff         time.Duration
	retryCancel     context.CancelFunc
	changeCh        chan struct{}
}

// NewRunner creates a stopped (or disabled) runner for effective.
func NewRunner(effective config.EffectiveServerConfig, hooks Coordinator, clientVersion string) *InstanceRunner {
	state := telemetry.StateStopped
	if effective.Disabled {
		state = telemetry.StateDisabled
	}
	return &InstanceRunner{
		name:          effective.Name,
		hooks:         hooks,
		clientVersion: clientVersion,
		effective:     cloneEffective(effective),
		state:         state,
		backoff:       initialBackoff(effective),
		changeCh:      make(chan struct{}),
	}
}

func initialBackoff(effective config.EffectiveServerConfig) time.Duration {
	ms := effective.Restart.InitialDelayMs
	if ms <= 0 {
		ms = config.DefaultRestartInitialDelay
	}
	return time.Duration(ms) * time.Millisecond
}

func cloneEffective(in config.EffectiveServerConfig) config.EffectiveServerConfig {
	out := in
	out.Args = append([]string(nil), in.Args...)
	out.Env = cloneStringMap(in.Env)
	out.Headers = cloneStringMap(in.Headers)
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// Name returns the configured server name.
func (r *InstanceRunner) Name() string { return r.name }

// Effective returns a copy of the current effective configuration.
func (r *InstanceRunner) Effective() config.EffectiveServerConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneEffective(r.effective)
}

// State returns the current instance state.
func (r *InstanceRunner) State() telemetry.InstanceState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// Status returns a consistent copy of runtime counters.
func (r *InstanceRunner) Status() RunnerStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := RunnerStatus{
		State:         r.state,
		ManualStop:    r.manualStop,
		Restarts:      r.restarts,
		TotalRequests: r.totalRequests,
		TotalErrors:   r.totalErrors,
		LastError:     r.lastError,
	}
	if r.run != nil {
		if r.run.ready != nil {
			status.Era = string(r.run.ready.Era)
			status.NegotiatedVersion = r.run.ready.NegotiatedVersion
		}
		status.PID = copyIntPtr(r.run.pid)
		started := r.run.startedAt
		status.StartedAt = &started
		status.InFlight = r.run.pending.CountForward()
	}
	return status
}

func copyIntPtr(in *int) *int {
	if in == nil {
		return nil
	}
	value := *in
	return &value
}

func (r *InstanceRunner) notifyLocked() {
	close(r.changeCh)
	r.changeCh = make(chan struct{})
}

func (r *InstanceRunner) publishState() {
	if r.hooks != nil {
		r.hooks.OnInstanceState(r)
	}
}

func (r *InstanceRunner) log(level, source, text string) {
	if r.hooks != nil {
		r.hooks.RecordLog(r.name, level, source, text)
	}
}

func (r *InstanceRunner) sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	r.mu.Lock()
	effective := r.effective
	r.mu.Unlock()
	return effective.Sanitize(err.Error())
}

func (r *InstanceRunner) cancelRetryLocked() {
	if r.retryCancel != nil {
		r.retryCancel()
		r.retryCancel = nil
	}
}

// Ensure returns the ready runtime, triggering a lazy start when allowed and
// waiting up to ctx's deadline while starting or restarting.
func (r *InstanceRunner) Ensure(ctx context.Context) (*ReadyInfo, error) {
	for {
		r.mu.Lock()
		if r.state == telemetry.StateDisabled {
			r.mu.Unlock()
			return nil, protocol.ErrUpstreamUnavailable(r.name, errors.New("server is disabled"))
		}
		if r.state == telemetry.StateRunning && r.run != nil {
			ready := r.run.ready
			r.mu.Unlock()
			return ready, nil
		}
		if r.shuttingDown || (r.manualStop && (r.state == telemetry.StateStopped || r.state == telemetry.StateStopping)) {
			r.mu.Unlock()
			return nil, protocol.ErrInstanceStopped(r.name)
		}
		if r.state == telemetry.StateStopped && !r.manualStop {
			r.beginAttemptLocked()
		}
		attempt := r.attempt
		change := r.changeCh
		seq := r.lastFailureSeq
		r.mu.Unlock()

		if attempt != nil {
			select {
			case <-attempt.done:
				if attempt.err != nil {
					return nil, r.failureError(attempt.err, attempt.kind)
				}
				continue
			case <-change:
				continue
			case <-ctx.Done():
				return nil, r.timeoutError()
			}
		}
		select {
		case <-change:
			r.mu.Lock()
			failureChanged := r.lastFailureSeq != seq
			kind := r.lastFailureKind
			manual := r.manualStop
			shuttingDown := r.shuttingDown
			r.mu.Unlock()
			if failureChanged {
				return nil, r.failureFromKind(kind)
			}
			if manual || shuttingDown {
				return nil, protocol.ErrInstanceStopped(r.name)
			}
		case <-ctx.Done():
			return nil, r.timeoutError()
		}
	}
}

func (r *InstanceRunner) failureError(err error, kind failureKind) error {
	var proxyErr *protocol.ProxyError
	if errors.As(err, &proxyErr) {
		return proxyErr
	}
	switch kind {
	case failureHandshake:
		return protocol.ErrHandshakeFailed(r.name, err)
	case failureProtocol:
		return protocol.ErrProtocolError(r.name, err)
	case failureSessionLost:
		return protocol.ErrSessionLost(r.name)
	default:
		return protocol.ErrUpstreamUnavailable(r.name, err)
	}
}

func (r *InstanceRunner) failureFromKind(kind failureKind) error {
	switch kind {
	case failureHandshake:
		return protocol.ErrHandshakeFailed(r.name, errors.New("upstream handshake failed"))
	case failureProtocol:
		return protocol.ErrProtocolError(r.name, errors.New("upstream protocol error"))
	default:
		return protocol.ErrUpstreamUnavailable(r.name, errors.New("upstream start failed"))
	}
}

func (r *InstanceRunner) timeoutError() error {
	r.mu.Lock()
	kind := r.lastFailureKind
	r.mu.Unlock()
	if kind == failureHandshake {
		return protocol.ErrHandshakeFailed(r.name, context.DeadlineExceeded)
	}
	return protocol.ErrUpstreamUnavailable(r.name, context.DeadlineExceeded)
}

func (r *InstanceRunner) beginAttemptLocked() *startAttempt {
	r.cancelRetryLocked()
	r.generation++
	gen := r.generation
	ctx, cancel := context.WithCancel(context.Background())
	attempt := &startAttempt{generation: gen, done: make(chan struct{}), cancel: cancel}
	r.attempt = attempt
	r.state = telemetry.StateStarting
	r.attemptCount++
	if r.attemptCount > 1 {
		r.restarts++
	}
	eff := cloneEffective(r.effective)
	r.notifyLocked()
	go r.runAttempt(attempt, gen, ctx, eff)
	return attempt
}

func (r *InstanceRunner) runAttempt(attempt *startAttempt, gen uint64, attemptCtx context.Context, eff config.EffectiveServerConfig) {
	run, conn, err := r.startRun(attempt, attemptCtx, eff)
	if err != nil {
		r.finishFailedAttempt(attempt, gen, err, failureStart)
		return
	}
	ready, err := r.handshake(attemptCtx, run, eff)
	if err != nil {
		_ = conn.Close(context.Background())
		run.cancel()
		kind := failureHandshake
		if causeKind, causeErr := attempt.cause(); causeErr != nil {
			err = causeErr
			kind = causeKind
		}
		r.finishFailedAttempt(attempt, gen, err, kind)
		return
	}
	r.finishSuccessfulAttempt(attempt, gen, run, ready)
}

func (r *InstanceRunner) startRun(attempt *startAttempt, ctx context.Context, eff config.EffectiveServerConfig) (*instanceRun, Conn, error) {
	runCtx, runCancel := context.WithCancel(context.Background())
	run := &instanceRun{
		runner:     r,
		pending:    protocol.NewPendingTable(),
		ctx:        runCtx,
		cancel:     runCancel,
		generation: attempt.generation,
	}
	callbacks := ConnCallbacks{
		OnMessage: run.handleMessage,
		OnRequestStreamError: func(id protocol.UpstreamRequestID, err error) {
			r.handleStreamError(run, id, err)
		},
		OnResponseContentType: func(id protocol.UpstreamRequestID, contentType string) {
			r.handleResponseContentType(run, id, contentType)
		},
		OnProtocolError: func(err error) {
			r.handleRunProblem(run, failureProtocol, err)
		},
		OnProcessExit: func(err error) {
			r.handleProcessExit(run, err)
		},
		OnStderr: func(line string) {
			r.log("info", "stderr", line)
		},
	}
	connector := newConnector(eff)
	startTimeout := time.Duration(eff.StartTimeoutMs) * time.Millisecond
	if startTimeout <= 0 {
		startTimeout = time.Duration(config.DefaultStartTimeoutMs) * time.Millisecond
	}
	startCtx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	conn, err := connector.Start(startCtx, eff, callbacks)
	if err != nil {
		runCancel()
		return nil, nil, err
	}
	run.conn = conn
	return run, conn, nil
}

func (r *InstanceRunner) finishFailedAttempt(attempt *startAttempt, gen uint64, err error, kind failureKind) {
	r.mu.Lock()
	if r.attempt != attempt || r.generation != gen || r.shuttingDown {
		r.mu.Unlock()
		attempt.finish(err, kind)
		return
	}
	r.lastError = r.sanitizeErrorLocked(err)
	r.lastFailureKind = kind
	r.lastFailureSeq++
	r.state = telemetry.StateRestarting
	r.attempt = nil
	r.notifyLocked()
	r.mu.Unlock()
	attempt.finish(err, kind)
	r.publishState()
	r.scheduleRetry(gen)
}

func (r *InstanceRunner) sanitizeErrorLocked(err error) string {
	if err == nil {
		return ""
	}
	return r.effective.Sanitize(err.Error())
}

func (r *InstanceRunner) finishSuccessfulAttempt(attempt *startAttempt, gen uint64, run *instanceRun, ready *ReadyInfo) {
	run.ready = ready
	run.startedAt = time.Now()
	run.pid = run.conn.PID()
	r.mu.Lock()
	if r.attempt != attempt || r.generation != gen || r.shuttingDown {
		r.mu.Unlock()
		run.cancel()
		_ = run.conn.Close(context.Background())
		attempt.finish(errors.New("start attempt superseded"), failureRuntime)
		return
	}
	previous := r.history
	r.run = run
	r.ready = ready
	r.state = telemetry.StateRunning
	r.attempt = nil
	r.history = &RuntimeHistory{
		Era:               ready.Era,
		NegotiatedVersion: ready.NegotiatedVersion,
		LegacyCache:       ready.InitCache,
	}
	r.notifyLocked()
	r.mu.Unlock()
	attempt.finish(nil, failureNone)
	run.conn.StartListener(run.ctx)
	if r.hooks != nil {
		r.hooks.OnUpstreamReady(r, previous, ready)
	}
	r.publishState()
}

func (r *InstanceRunner) scheduleRetry(gen uint64) {
	r.mu.Lock()
	if r.generation != gen || r.state != telemetry.StateRestarting || r.manualStop || r.shuttingDown || r.attempt != nil {
		r.mu.Unlock()
		return
	}
	delay := r.backoff
	if delay <= 0 {
		delay = initialBackoff(r.effective)
	}
	maxDelay := time.Duration(r.effective.Restart.MaxDelayMs) * time.Millisecond
	if maxDelay <= 0 {
		maxDelay = delay
	}
	multiplier := r.effective.Restart.Multiplier
	if multiplier < 1 {
		multiplier = 1
	}
	next := time.Duration(float64(delay) * multiplier)
	if next > maxDelay {
		next = maxDelay
	}
	r.backoff = next
	retryCtx, cancel := context.WithCancel(context.Background())
	r.retryCancel = cancel
	r.mu.Unlock()

	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-retryCtx.Done():
			return
		}
		r.mu.Lock()
		if r.generation != gen || r.state != telemetry.StateRestarting || r.manualStop || r.shuttingDown || r.attempt != nil {
			r.mu.Unlock()
			return
		}
		r.retryCancel = nil
		r.beginAttemptLocked()
		r.mu.Unlock()
	}()
}
