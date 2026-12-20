package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
	"mcpproxy/internal/proxy"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/upstream"
)

// Engine is COMP-1: it wires configuration, upstream manager, telemetry and
// the HTTP proxy handler together.
type Engine struct {
	clientVersion string
	cfgManager    *config.Manager
	telemetry     *telemetry.Service
	upstream      *upstream.Manager
	handler       *proxy.Handler

	applyMu sync.Mutex

	mu              sync.RWMutex
	started         bool
	shuttingDown    bool
	configLoaded    bool
	configError     string
	template        config.Config
	effective       map[string]config.EffectiveServerConfig
	listenPort      int
	listenListening bool
	listenError     string
	httpServer      *http.Server
	listener        net.Listener
}

var (
	_ proxy.Backend        = (*Engine)(nil)
	_ upstream.Coordinator = (*Engine)(nil)
)

// NewEngine constructs an engine using opts.
func NewEngine(opts Options) (*Engine, error) {
	path, err := config.ResolvePath(opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	version := opts.ClientVersion
	if version == "" {
		version = DefaultAppVersion
	}
	engine := &Engine{
		clientVersion: version,
		cfgManager:    config.NewManager(path, opts.LookupEnv),
		telemetry:     telemetry.NewService(opts.Emitter),
		effective:     map[string]config.EffectiveServerConfig{},
	}
	engine.upstream = upstream.NewManager(engine, version)
	engine.handler = proxy.NewHandler(engine, config.DefaultListenPort)
	return engine, nil
}

// ConfigPath returns the resolved configuration file path.
func (e *Engine) ConfigPath() string { return e.cfgManager.Path() }

// Telemetry exposes the telemetry service for diagnostics and tests.
func (e *Engine) Telemetry() *telemetry.Service { return e.telemetry }

// Start loads configuration, creates runners and starts the loopback listener.
// A configuration or bind failure is reported through the returned error and
// events while keeping the engine operable for UI corrections.
func (e *Engine) Start(ctx context.Context) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	e.started = true
	e.mu.Unlock()
	e.telemetry.Start(e.buildInstanceSnapshots)

	template, effective, err := e.cfgManager.LoadOrCreate()
	if err != nil {
		message := err.Error()
		e.mu.Lock()
		e.configLoaded = false
		e.configError = message
		e.mu.Unlock()
		e.telemetry.PublishAppError(message, "CONFIG_LOAD_FAILED")
		return err
	}
	e.mu.Lock()
	e.template = config.CloneConfig(template)
	e.effective = copyEffectiveMap(effective)
	e.configLoaded = true
	e.configError = ""
	e.listenPort = template.Listen.Port
	e.mu.Unlock()
	e.handler.SetPort(template.Listen.Port)
	for _, eff := range effective {
		e.upstream.EnsureRunner(eff)
	}
	e.configureTelemetryServers(effective)
	if bindErr := e.bindAndServe(template.Listen.Port); bindErr != nil {
		e.mu.Lock()
		e.listenListening = false
		e.listenError = bindErr.Error()
		e.mu.Unlock()
		e.telemetry.PublishAppError(bindErr.Error(), "LISTEN_FAILED")
	}
	return nil
}

func listenServer(handler http.Handler, port int) (net.Listener, *http.Server, error) {
	address := fmt.Sprintf("127.0.0.1:%d", port)
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, nil, fmt.Errorf("listen on %s: %w", address, err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	return listener, server, nil
}

func (e *Engine) bindAndServe(port int) error {
	listener, server, err := listenServer(e.handler, port)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.listener = listener
	e.httpServer = server
	e.listenListening = true
	e.listenError = ""
	e.listenPort = port
	e.mu.Unlock()
	go e.serve(server, listener)
	return nil
}

func (e *Engine) serve(server *http.Server, listener net.Listener) {
	err := server.Serve(listener)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return
	}
	e.mu.Lock()
	current := e.httpServer == server
	if current {
		e.listenListening = false
		e.listenError = err.Error()
	}
	shuttingDown := e.shuttingDown
	e.mu.Unlock()
	if current && !shuttingDown {
		e.telemetry.PublishAppError(err.Error(), "LISTEN_FAILED")
	}
}

// Shutdown stops the listener, closes downstream sessions, awaits graceful
// upstream termination and stops telemetry.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	if e.shuttingDown {
		e.mu.Unlock()
		return nil
	}
	e.shuttingDown = true
	server := e.httpServer
	e.httpServer = nil
	e.listener = nil
	e.listenListening = false
	e.mu.Unlock()
	e.handler.CloseAllSessions()
	if server != nil {
		_ = server.Close()
	}
	e.telemetry.Stop()
	e.upstream.StopAll(context.Background())
	return nil
}

// Snapshot returns the complete UI-facing snapshot.
func (e *Engine) Snapshot() AppSnapshot {
	e.mu.RLock()
	template := config.CloneConfig(e.template)
	loaded := e.configLoaded
	port := e.listenPort
	listening := e.listenListening
	listenError := e.listenError
	configError := e.configError
	e.mu.RUnlock()
	listen := ListenStatus{Port: template.Listen.Port, Listening: listening, Error: listenError}
	if loaded {
		listen.Port = port
		listen.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	if configError != "" {
		listen.Error = configError
	}
	logs := e.telemetry.SnapshotLogs()
	audit := e.telemetry.SnapshotAudit()
	return AppSnapshot{
		Config:      template,
		Listen:      listen,
		Instances:   e.buildInstanceSnapshots(),
		Logs:        logs,
		Audit:       audit,
		Settings:    e.telemetry.Settings(),
		ConfigError: configError,
	}
}

// GetSnapshot is the Wails-facing alias for Snapshot.
func (e *Engine) GetSnapshot() AppSnapshot { return e.Snapshot() }

func (e *Engine) buildInstanceSnapshots() []telemetry.InstanceSnapshot {
	runners := e.upstream.Runners()
	out := make([]telemetry.InstanceSnapshot, 0, len(runners))
	for _, runner := range runners {
		out = append(out, e.snapshotForRunner(runner))
	}
	return out
}

func (e *Engine) snapshotForRunner(runner *upstream.InstanceRunner) telemetry.InstanceSnapshot {
	status := runner.Status()
	e.mu.RLock()
	eff, ok := e.effective[runner.Name()]
	e.mu.RUnlock()
	if !ok {
		eff = runner.Effective()
	}
	return telemetry.InstanceSnapshot{
		Name:              runner.Name(),
		Transport:         eff.Transport,
		ProtocolConfig:    eff.Protocol,
		Era:               status.Era,
		NegotiatedVersion: status.NegotiatedVersion,
		State:             status.State,
		ManualStop:        status.ManualStop,
		PID:               status.PID,
		StartedAt:         status.StartedAt,
		Restarts:          status.Restarts,
		ActiveSessions:    e.handler.SessionCount(runner.Name()),
		InFlight:          status.InFlight,
		TotalRequests:     status.TotalRequests,
		TotalErrors:       status.TotalErrors,
		LastError:         status.LastError,
	}
}

func (e *Engine) configureTelemetryServers(effective map[string]config.EffectiveServerConfig) {
	sanitizers := make(map[string]func(string) string, len(effective))
	for name, eff := range effective {
		value := eff
		sanitizers[name] = func(text string) string { return value.Sanitize(text) }
	}
	e.telemetry.ConfigureServers(sanitizers)
}

func sortedServerNames(effective map[string]config.EffectiveServerConfig) []string {
	names := make([]string, 0, len(effective))
	for name := range effective {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func copyEffectiveMap(in map[string]config.EffectiveServerConfig) map[string]config.EffectiveServerConfig {
	out := make(map[string]config.EffectiveServerConfig, len(in))
	for name, value := range in {
		out[name] = value
	}
	return out
}

func (e *Engine) serverRunner(name string) *upstream.InstanceRunner {
	runner, _ := e.upstream.Get(name)
	return runner
}

func (e *Engine) startServer(ctx context.Context, name string) error {
	runner := e.serverRunner(name)
	if runner == nil {
		return fmt.Errorf("unknown server %q", name)
	}
	if err := runner.Start(ctx); err != nil {
		return e.sanitizeServerError(name, err)
	}
	return nil
}

func (e *Engine) stopServer(ctx context.Context, name string) error {
	runner := e.serverRunner(name)
	if runner == nil {
		return fmt.Errorf("unknown server %q", name)
	}
	if err := runner.Stop(ctx); err != nil {
		return e.sanitizeServerError(name, err)
	}
	return nil
}

func (e *Engine) restartServer(ctx context.Context, name string) error {
	runner := e.serverRunner(name)
	if runner == nil {
		return fmt.Errorf("unknown server %q", name)
	}
	if err := runner.Restart(ctx); err != nil {
		return e.sanitizeServerError(name, err)
	}
	return nil
}

func (e *Engine) sanitizeServerError(name string, err error) error {
	if err == nil {
		return nil
	}
	e.mu.RLock()
	eff, ok := e.effective[name]
	e.mu.RUnlock()
	if !ok {
		return errors.New(err.Error())
	}
	sanitized := eff.Sanitize(err.Error())
	if sanitized == "" {
		return errors.New("operation failed")
	}
	return errors.New(sanitized)
}

// StartServer manually starts a stopped server.
func (e *Engine) StartServer(ctx context.Context, name string) error {
	return e.startServer(ctx, name)
}

// StopServer manually stops a server.
func (e *Engine) StopServer(ctx context.Context, name string) error {
	return e.stopServer(ctx, name)
}

// RestartServer manually restarts a server.
func (e *Engine) RestartServer(ctx context.Context, name string) error {
	return e.restartServer(ctx, name)
}

// ClearLogs clears logs for one server, or all servers when server is empty.
func (e *Engine) ClearLogs(server string) error {
	return e.telemetry.ClearLogs(server)
}

// ClearAudit clears request audits for one server or all servers.
func (e *Engine) ClearAudit(server string) error {
	return e.telemetry.ClearAudit(server)
}

// SetAuditEnabled toggles global request auditing.
func (e *Engine) SetAuditEnabled(enabled bool) {
	e.telemetry.SetAuditEnabled(enabled)
}

// AuditEnabled reports the global audit toggle.
func (e *Engine) AuditEnabled() bool { return e.telemetry.IsAuditEnabled() }

// --- proxy.Backend implementation ---

// EnabledServer reports whether name is configured, enabled and routable.
func (e *Engine) EnabledServer(name string) bool {
	e.mu.RLock()
	eff, ok := e.effective[name]
	e.mu.RUnlock()
	return ok && !eff.Disabled
}

// EnsureServer waits for the named upstream instance to become ready.
func (e *Engine) EnsureServer(ctx context.Context, name string) (*upstream.ReadyInfo, error) {
	runner := e.serverRunner(name)
	if runner == nil {
		return nil, protocol.ErrUpstreamUnavailable(name, errors.New("unknown server"))
	}
	eff := runner.Effective()
	totalMs := eff.StartTimeoutMs + eff.HandshakeTimeoutMs
	if totalMs <= 0 {
		totalMs = config.DefaultStartTimeoutMs + config.DefaultHandshakeTimeoutMs
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(totalMs)*time.Millisecond)
	defer cancel()
	return runner.Ensure(waitCtx)
}

// CurrentEra returns the locked era while running, or "" otherwise.
func (e *Engine) CurrentEra(name string) string {
	runner := e.serverRunner(name)
	if runner == nil {
		return ""
	}
	status := runner.Status()
	if status.State != telemetry.StateRunning {
		return ""
	}
	return status.Era
}

// ForwardRequest forwards a request through the server's runner.
func (e *Engine) ForwardRequest(ctx context.Context, name, sessionID string, kind upstream.ForwardKind, msg *protocol.Message, extraHeaders http.Header, sink upstream.ForwardSink) error {
	runner := e.serverRunner(name)
	if runner == nil {
		return protocol.ErrUpstreamUnavailable(name, errors.New("unknown server"))
	}
	return runner.ForwardRequest(ctx, sessionID, kind, msg, extraHeaders, sink)
}

// SendToUpstream sends a raw notification or response message to upstream.
func (e *Engine) SendToUpstream(ctx context.Context, name string, raw []byte, extraHeaders http.Header) error {
	runner := e.serverRunner(name)
	if runner == nil {
		return protocol.ErrUpstreamUnavailable(name, errors.New("unknown server"))
	}
	return runner.SendRaw(ctx, raw, extraHeaders)
}

// CallUpstream performs a synchronous proxy-internal upstream call.
func (e *Engine) CallUpstream(ctx context.Context, name, sessionID string, msg *protocol.Message) (*protocol.Message, error) {
	runner := e.serverRunner(name)
	if runner == nil {
		return nil, protocol.ErrUpstreamUnavailable(name, errors.New("unknown server"))
	}
	return runner.Call(ctx, sessionID, msg)
}

// CancelUpstreamRequest cancels a forwarded request by downstream id.
func (e *Engine) CancelUpstreamRequest(name, sessionID string, downstreamID json.RawMessage, reason string) bool {
	runner := e.serverRunner(name)
	if runner == nil {
		return false
	}
	return runner.CancelDownstreamRequest(sessionID, downstreamID, reason)
}

// CancelUpstreamSession cancels all pending requests of a downstream session.
func (e *Engine) CancelUpstreamSession(name, sessionID string) {
	if runner := e.serverRunner(name); runner != nil {
		runner.CancelSession(sessionID)
	}
}

// ExclusiveInFlight returns the unique in-flight forwarded request identity.
func (e *Engine) ExclusiveInFlight(name string) (string, json.RawMessage, bool) {
	runner := e.serverRunner(name)
	if runner == nil {
		return "", nil, false
	}
	return runner.ExclusiveForward()
}

// RequestTimeoutMs returns the effective request timeout for name.
func (e *Engine) RequestTimeoutMs(name string) int {
	e.mu.RLock()
	eff, ok := e.effective[name]
	e.mu.RUnlock()
	if !ok {
		return 0
	}
	return eff.RequestTimeoutMs
}

// HasCapability reports whether the running upstream declared capability.
func (e *Engine) HasCapability(name, capability string) bool {
	runner := e.serverRunner(name)
	if runner == nil {
		return false
	}
	ready := runner.Ready()
	return ready != nil && ready.HasCapability(capability)
}

// RecordLog records a log line in telemetry.
func (e *Engine) RecordLog(server, level, source, text string) {
	e.telemetry.RecordLog(server, level, source, text)
}

// RecordAudit records an audit entry in telemetry.
func (e *Engine) RecordAudit(entry telemetry.AuditEntry) {
	e.telemetry.RecordAudit(entry)
}

// SummarizeParams returns a redacted, truncated params summary.
func (e *Engine) SummarizeParams(server string, params json.RawMessage) string {
	return e.telemetry.SummarizeParams(server, params)
}

// --- upstream.Coordinator implementation ---

// OnInstanceState publishes the updated instance snapshot immediately.
func (e *Engine) OnInstanceState(runner *upstream.InstanceRunner) {
	snapshot := e.snapshotForRunner(runner)
	e.telemetry.PublishState(snapshot)
	switch snapshot.State {
	case telemetry.StateRestarting, telemetry.StateStopped, telemetry.StateStopping, telemetry.StateDisabled:
		e.handler.DropServerRequests(runner.Name())
	}
}

// OnUpstreamReady keeps Legacy sessions when the fingerprint is unchanged and
// closes them when the protocol era/version or capability fingerprint changes.
func (e *Engine) OnUpstreamReady(runner *upstream.InstanceRunner, previous *upstream.RuntimeHistory, current *upstream.ReadyInfo) {
	if previous == nil {
		return
	}
	sameEraVersion := previous.Era == current.Era && previous.NegotiatedVersion == current.NegotiatedVersion
	sameFingerprint := previous.LegacyCache != nil && current.InitCache != nil &&
		previous.LegacyCache.Fingerprint == current.InitCache.Fingerprint
	if current.Era == protocol.EraLegacy && previous.Era == protocol.EraLegacy && sameEraVersion && sameFingerprint {
		e.handler.ReplayUpstreamState(runner.Name())
		return
	}
	if previous.Era == protocol.EraLegacy || !sameEraVersion {
		e.handler.RemoveServer(runner.Name())
	}
}

// HandleNotification routes an asynchronous upstream notification.
func (e *Engine) HandleNotification(server string, raw []byte) {
	e.handler.HandleLegacyNotification(server, raw)
}

// HandleServerRequest routes an upstream server-initiated request.
func (e *Engine) HandleServerRequest(server string, raw []byte) {
	e.handler.HandleLegacyServerRequest(server, raw)
}
