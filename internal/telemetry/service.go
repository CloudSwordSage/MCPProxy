package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"mcpproxy/internal/redact"
)

// ErrUnknownServer is returned when clearing buffers of an unregistered server.
var ErrUnknownServer = errors.New("unknown server")

const (
	defaultFlushInterval   = 100 * time.Millisecond
	defaultMetricsInterval = time.Second
	maxBatchEntries        = 50
	defaultQueueCapacity   = 4096
)

type serverBuffers struct {
	logs     *RingBuffer[LogEntry]
	audits   *RingBuffer[AuditEntry]
	sanitize func(string) string
}

// Service maintains per-server bounded logs and audits and publishes batched
// events plus periodic metric snapshots. None of its data is persisted.
type Service struct {
	emitter Emitter

	mu           sync.RWMutex
	servers      map[string]*serverBuffers
	auditEnabled bool

	logQueue   *pendingQueue[LogEntry]
	auditQueue *pendingQueue[AuditEntry]

	startOnce       sync.Once
	stopOnce        sync.Once
	stopCh          chan struct{}
	wg              sync.WaitGroup
	flushMu         sync.Mutex
	provider        func() []InstanceSnapshot
	sampler         *MetricsSampler
	flushInterval   time.Duration
	metricsInterval time.Duration
}

// NewService creates a telemetry service. Requests audits are enabled by default.
func NewService(emitter Emitter) *Service {
	return &Service{
		emitter:         emitter,
		servers:         make(map[string]*serverBuffers),
		auditEnabled:    true,
		logQueue:        newPendingQueue[LogEntry](defaultQueueCapacity),
		auditQueue:      newPendingQueue[AuditEntry](defaultQueueCapacity),
		stopCh:          make(chan struct{}),
		sampler:         NewMetricsSampler(),
		flushInterval:   defaultFlushInterval,
		metricsInterval: defaultMetricsInterval,
	}
}

// ConfigureServers synchronizes registered servers and their sanitizers.
func (s *Service) ConfigureServers(sanitizers map[string]func(string) string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[string]*serverBuffers, len(sanitizers))
	for name, sanitizer := range sanitizers {
		if existing := s.servers[name]; existing != nil {
			existing.sanitize = sanitizer
			next[name] = existing
			continue
		}
		next[name] = &serverBuffers{
			logs:     NewRingBuffer[LogEntry](RingCapacity),
			audits:   NewRingBuffer[AuditEntry](RingCapacity),
			sanitize: sanitizer,
		}
	}
	s.servers = next
}

func (s *Service) serverHandle(name string) (*serverBuffers, func(string) string) {
	s.mu.RLock()
	if buffers := s.servers[name]; buffers != nil {
		sanitizer := buffers.sanitize
		s.mu.RUnlock()
		return buffers, sanitizer
	}
	s.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	buffers := s.servers[name]
	if buffers == nil {
		buffers = &serverBuffers{
			logs:   NewRingBuffer[LogEntry](RingCapacity),
			audits: NewRingBuffer[AuditEntry](RingCapacity),
		}
		s.servers[name] = buffers
	}
	return buffers, buffers.sanitize
}

func (s *Service) emit(name string, payload any) {
	if s.emitter != nil {
		s.emitter.Emit(name, payload)
	}
}

// RecordLog sanitizes, truncates and buffers one log line, then queues it for
// batched delivery.
func (s *Service) RecordLog(server, level, source, text string) {
	buffers, sanitizer := s.serverHandle(server)
	text = truncateBytes(sanitizeText(sanitizer, text), MaxLogBytes)
	entry := LogEntry{
		Timestamp: time.Now(),
		Server:    server,
		Level:     level,
		Source:    source,
		Text:      text,
	}
	buffers.logs.Append(entry)
	s.logQueue.push(entry)
}

// RecordAudit records one request audit entry when auditing is enabled.
func (s *Service) RecordAudit(entry AuditEntry) {
	if !s.IsAuditEnabled() {
		return
	}
	buffers, sanitizer := s.serverHandle(entry.Server)
	if entry.Timestamp.IsZero() {
		entry.Timestamp = time.Now()
	}
	entry.ParamsSummary = truncateRunes(sanitizeText(sanitizer, entry.ParamsSummary), MaxParamsSummaryRunes)
	buffers.audits.Append(entry)
	s.auditQueue.push(entry)
}

// SummarizeParams produces a redacted, truncated audit summary for params.
func (s *Service) SummarizeParams(server string, params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	_, sanitizer := s.serverHandle(server)
	summary := redact.JSON(params)
	if sanitizer != nil {
		summary = sanitizer(summary)
	}
	return truncateRunes(summary, MaxParamsSummaryRunes)
}

// IsAuditEnabled reports the global audit toggle.
func (s *Service) IsAuditEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.auditEnabled
}

// SetAuditEnabled changes the global audit toggle.
func (s *Service) SetAuditEnabled(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auditEnabled = enabled
}

// Settings returns the current mutable settings snapshot.
func (s *Service) Settings() Settings {
	return Settings{AuditEnabled: s.IsAuditEnabled()}
}

// SnapshotLogs returns a copy of all per-server log buffers.
func (s *Service) SnapshotLogs() map[string][]LogEntry {
	buffers := s.snapshotBuffers()
	out := make(map[string][]LogEntry, len(buffers))
	for name, buffer := range buffers {
		out[name] = buffer.logs.Snapshot()
	}
	return out
}

// SnapshotAudit returns a copy of all per-server audit buffers.
func (s *Service) SnapshotAudit() map[string][]AuditEntry {
	buffers := s.snapshotBuffers()
	out := make(map[string][]AuditEntry, len(buffers))
	for name, buffer := range buffers {
		out[name] = buffer.audits.Snapshot()
	}
	return out
}

func (s *Service) snapshotBuffers() map[string]*serverBuffers {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]*serverBuffers, len(s.servers))
	for name, buffer := range s.servers {
		out[name] = buffer
	}
	return out
}

// ClearLogs clears logs for server, or all servers when server is empty.
func (s *Service) ClearLogs(server string) error {
	if server == "" {
		for _, buffer := range s.snapshotBuffers() {
			buffer.logs.Clear()
		}
		s.logQueue.drain()
		return nil
	}
	buffer, ok := s.lookupServer(server)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownServer, server)
	}
	buffer.logs.Clear()
	s.logQueue.retain(func(entry LogEntry) bool { return entry.Server != server })
	return nil
}

// ClearAudit clears audits for server, or all servers when server is empty.
func (s *Service) ClearAudit(server string) error {
	if server == "" {
		for _, buffer := range s.snapshotBuffers() {
			buffer.audits.Clear()
		}
		s.auditQueue.drain()
		return nil
	}
	buffer, ok := s.lookupServer(server)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownServer, server)
	}
	buffer.audits.Clear()
	s.auditQueue.retain(func(entry AuditEntry) bool { return entry.Server != server })
	return nil
}

func (s *Service) lookupServer(name string) (*serverBuffers, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	buffer, ok := s.servers[name]
	return buffer, ok
}

// Start launches the batched flush loop and periodic metrics publisher.
func (s *Service) Start(provider func() []InstanceSnapshot) {
	s.startOnce.Do(func() {
		s.provider = provider
		s.wg.Add(1)
		go s.run()
	})
}

func (s *Service) run() {
	defer s.wg.Done()
	flushTicker := time.NewTicker(s.flushInterval)
	defer flushTicker.Stop()
	metricsTicker := time.NewTicker(s.metricsInterval)
	defer metricsTicker.Stop()
	for {
		select {
		case <-s.stopCh:
			s.Flush()
			return
		case <-flushTicker.C:
			s.Flush()
		case <-metricsTicker.C:
			s.TickMetrics()
		}
	}
}

// Stop terminates the background loops after a final flush.
func (s *Service) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
	s.wg.Wait()
}

// Flush drains queued log and audit entries into batched events.
func (s *Service) Flush() {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.flushLogs()
	s.flushAudits()
}

func (s *Service) flushLogs() {
	entries := s.logQueue.drain()
	order, groups := groupEntries(entries, func(entry LogEntry) string { return entry.Server })
	for _, server := range order {
		group := groups[server]
		for len(group) > 0 {
			size := min(maxBatchEntries, len(group))
			batch := append([]LogEntry(nil), group[:size]...)
			s.emit(EventLogsAppend, LogBatch{Server: server, Entries: batch})
			group = group[size:]
		}
	}
}

func (s *Service) flushAudits() {
	entries := s.auditQueue.drain()
	order, groups := groupEntries(entries, func(entry AuditEntry) string { return entry.Server })
	for _, server := range order {
		group := groups[server]
		for len(group) > 0 {
			size := min(maxBatchEntries, len(group))
			batch := append([]AuditEntry(nil), group[:size]...)
			s.emit(EventAuditAppend, AuditBatch{Server: server, Entries: batch})
			group = group[size:]
		}
	}
}

func groupEntries[T any](entries []T, serverOf func(T) string) ([]string, map[string][]T) {
	order := make([]string, 0)
	groups := make(map[string][]T)
	for _, entry := range entries {
		server := serverOf(entry)
		if _, exists := groups[server]; !exists {
			order = append(order, server)
		}
		groups[server] = append(groups[server], entry)
	}
	return order, groups
}

// TickMetrics samples metrics and emits one metrics:tick snapshot list.
func (s *Service) TickMetrics() {
	if s.provider == nil {
		return
	}
	instances := s.provider()
	if len(instances) > 0 {
		instances = s.sampler.Fill(instances)
	}
	s.emit(EventMetricsTick, instances)
}

// PublishState immediately emits an instance:state event.
func (s *Service) PublishState(snapshot InstanceSnapshot) {
	s.emit(EventInstanceState, snapshot)
}

// PublishConfigApplied emits a config:applied event.
func (s *Service) PublishConfigApplied(listenPort int, serverNames []string) {
	s.emit(EventConfigApplied, ConfigAppliedEvent{
		ListenPort:  listenPort,
		ServerNames: append([]string(nil), serverNames...),
	})
}

// PublishAppError emits a sanitized app:error event.
func (s *Service) PublishAppError(message, code string) {
	s.emit(EventAppError, AppErrorEvent{Message: redact.Text(message), Code: code})
}

// DroppedLogs reports how many log queue entries were dropped under backpressure.
func (s *Service) DroppedLogs() uint64 { return s.logQueue.Dropped() }

// DroppedAudits reports how many audit queue entries were dropped under backpressure.
func (s *Service) DroppedAudits() uint64 { return s.auditQueue.Dropped() }
