package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordingEmitter struct {
	mu     sync.Mutex
	events []recordedEvent
}

type recordedEvent struct {
	name    string
	payload any
}

func (r *recordingEmitter) Emit(name string, payload any) {
	r.mu.Lock()
	r.events = append(r.events, recordedEvent{name: name, payload: payload})
	r.mu.Unlock()
}

func (r *recordingEmitter) snapshot() []recordedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedEvent, len(r.events))
	copy(out, r.events)
	return out
}

func TestRingBufferOverwritesOldest(t *testing.T) {
	ring := NewRingBuffer[int](3)
	for i := 1; i <= 5; i++ {
		ring.Append(i)
	}
	got := ring.Snapshot()
	if len(got) != 3 || got[0] != 3 || got[1] != 4 || got[2] != 5 {
		t.Fatalf("snapshot = %v", got)
	}
	got[0] = 99
	if ring.Snapshot()[0] != 3 {
		t.Fatal("snapshot must be a copy")
	}
	ring.Clear()
	if ring.Len() != 0 {
		t.Fatal("clear failed")
	}
}

func TestRingBufferConcurrent(t *testing.T) {
	ring := NewRingBuffer[int](RingCapacity)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(base int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				ring.Append(base + i)
				_ = ring.Snapshot()
			}
		}(worker * 1000)
	}
	wg.Wait()
	if ring.Len() != RingCapacity {
		t.Fatalf("len = %d", ring.Len())
	}
}

func TestPendingQueueDropsOldest(t *testing.T) {
	queue := newPendingQueue[int](3)
	for i := 1; i <= 5; i++ {
		queue.push(i)
	}
	if queue.Dropped() != 2 {
		t.Fatalf("dropped = %d", queue.Dropped())
	}
	got := queue.drain()
	if len(got) != 3 || got[0] != 3 || got[2] != 5 {
		t.Fatalf("drained = %v", got)
	}
}

func TestRecordLogSanitizeAndTruncate(t *testing.T) {
	emitter := &recordingEmitter{}
	service := NewService(emitter)
	service.ConfigureServers(map[string]func(string) string{
		"srv": func(text string) string { return strings.ReplaceAll(text, "expanded-secret", "[REDACTED]") },
	})
	service.RecordLog("srv", "error", "stderr", "authorization=abc123 "+strings.Repeat("长", 2000))
	service.RecordLog("srv", "info", "proxy", "value expanded-secret here")
	service.Flush()
	entries := service.SnapshotLogs()["srv"]
	if len(entries) != 2 {
		t.Fatalf("entries = %d", len(entries))
	}
	if !strings.Contains(entries[0].Text, "[REDACTED]") || strings.Contains(entries[0].Text, "abc123") {
		t.Fatalf("log not redacted: %q", entries[0].Text[:80])
	}
	if len(entries[0].Text) > MaxLogBytes {
		t.Fatalf("log exceeds %d bytes: %d", MaxLogBytes, len(entries[0].Text))
	}
	if strings.Contains(entries[1].Text, "expanded-secret") {
		t.Fatalf("expanded secret leaked: %q", entries[1].Text)
	}
	events := emitter.snapshot()
	if len(events) != 1 || events[0].name != EventLogsAppend {
		t.Fatalf("events = %+v", events)
	}
	batch := events[0].payload.(LogBatch)
	if batch.Server != "srv" || len(batch.Entries) != 2 {
		t.Fatalf("batch = %+v", batch)
	}
}

func TestAuditToggleAndRedaction(t *testing.T) {
	emitter := &recordingEmitter{}
	service := NewService(emitter)
	service.ConfigureServers(map[string]func(string) string{"srv": nil})
	params := json.RawMessage(`{"token":"secret-token","nested":{"password":"p","list":[{"apiKey":"k1"},{"ok":"visible"}]},"note":"` + strings.Repeat("x", 600) + `"}`)
	summary := service.SummarizeParams("srv", params)
	if strings.Contains(summary, "secret-token") || strings.Contains(summary, `"p"`) || strings.Contains(summary, "k1") {
		t.Fatalf("sensitive values leaked: %s", summary)
	}
	if len([]rune(summary)) > MaxParamsSummaryRunes {
		t.Fatalf("summary too long: %d", len([]rune(summary)))
	}
	code := -32054
	service.RecordAudit(AuditEntry{Server: "srv", Session: "abc", Method: "tools/call", Outcome: OutcomeError, ErrorCode: &code, ParamsSummary: paramsSummaryRaw(params)})
	service.RecordAudit(AuditEntry{Server: "srv", Session: "abc", Method: "tools/list", Outcome: OutcomeOK})
	service.SetAuditEnabled(false)
	service.RecordAudit(AuditEntry{Server: "srv", Session: "abc", Method: "hidden", Outcome: OutcomeOK})
	service.Flush()
	entries := service.SnapshotAudit()["srv"]
	if len(entries) != 2 {
		t.Fatalf("audit entries = %d", len(entries))
	}
	if strings.Contains(entries[0].ParamsSummary, "secret-token") || len([]rune(entries[0].ParamsSummary)) > MaxParamsSummaryRunes {
		t.Fatalf("audit summary not sanitized: %s", entries[0].ParamsSummary)
	}
	if entries[0].ErrorCode == nil || *entries[0].ErrorCode != -32054 {
		t.Fatalf("error code lost: %+v", entries[0])
	}
	if service.IsAuditEnabled() {
		t.Fatal("audit should be disabled")
	}
	events := emitter.snapshot()
	if len(events) != 1 || events[0].name != EventAuditAppend {
		t.Fatalf("events = %+v", events)
	}
}

func paramsSummaryRaw(params json.RawMessage) string {
	var value any
	_ = json.Unmarshal(params, &value)
	return string(params)
}

func TestBatchMaxFiftyEntries(t *testing.T) {
	emitter := &recordingEmitter{}
	service := NewService(emitter)
	for i := 0; i < 120; i++ {
		service.RecordLog("srv", "info", "proxy", "line")
	}
	service.Flush()
	events := emitter.snapshot()
	if len(events) != 3 {
		t.Fatalf("expected 3 batches, got %d", len(events))
	}
	sizes := []int{50, 50, 20}
	for i, event := range events {
		batch := event.payload.(LogBatch)
		if len(batch.Entries) != sizes[i] {
			t.Fatalf("batch %d size = %d", i, len(batch.Entries))
		}
	}
}

func TestClearLogsAndAudit(t *testing.T) {
	service := NewService(nil)
	service.ConfigureServers(map[string]func(string) string{"a": nil, "b": nil})
	service.RecordLog("a", "info", "proxy", "a-log")
	service.RecordLog("b", "info", "proxy", "b-log")
	service.RecordAudit(AuditEntry{Server: "a", Method: "x"})
	service.RecordAudit(AuditEntry{Server: "b", Method: "y"})
	if err := service.ClearLogs("a"); err != nil {
		t.Fatal(err)
	}
	if len(service.SnapshotLogs()["a"]) != 0 || len(service.SnapshotLogs()["b"]) != 1 {
		t.Fatalf("clear logs wrong: %+v", service.SnapshotLogs())
	}
	if err := service.ClearAudit(""); err != nil {
		t.Fatal(err)
	}
	if len(service.SnapshotAudit()["a"]) != 0 || len(service.SnapshotAudit()["b"]) != 0 {
		t.Fatal("clear all audit failed")
	}
	if err := service.ClearLogs("missing"); !errors.Is(err, ErrUnknownServer) {
		t.Fatalf("expected unknown server error, got %v", err)
	}
	// Queued entries for other servers remain, while newly cleared/added logs stay ordered.
	service.RecordLog("b", "info", "proxy", "after")
	service.Flush()
	entries := service.SnapshotLogs()["b"]
	if len(entries) != 2 || entries[1].Text != "after" {
		t.Fatalf("expected b-log then after, got %+v", entries)
	}
	if err := service.ClearLogs(""); err != nil {
		t.Fatal(err)
	}
	if len(service.SnapshotLogs()["a"]) != 0 || len(service.SnapshotLogs()["b"]) != 0 {
		t.Fatal("clear all logs failed")
	}
}

func TestMetricsSampler(t *testing.T) {
	sampler := NewMetricsSampler()
	pid := os.Getpid()
	stoppedPID := pid
	instances := []InstanceSnapshot{
		{Name: "stdio", Transport: "stdio", State: StateRunning, PID: &pid},
		{Name: "http", Transport: "http", State: StateRunning, PID: &pid},
		{Name: "down", Transport: "stdio", State: StateStopped, PID: &stoppedPID},
		{Name: "nopid", Transport: "stdio", State: StateRunning},
	}
	first := sampler.Fill(instances)
	if first[0].MemoryBytes == nil || first[0].CPUPercent != nil {
		t.Fatalf("first sample: mem=%v cpu=%v", first[0].MemoryBytes, first[0].CPUPercent)
	}
	if first[1].CPUPercent != nil || first[1].MemoryBytes != nil {
		t.Fatal("http metrics must be nil")
	}
	if first[2].CPUPercent != nil || first[2].MemoryBytes != nil || first[3].CPUPercent != nil || first[3].MemoryBytes != nil {
		t.Fatal("non-running metrics must be nil")
	}
	time.Sleep(10 * time.Millisecond)
	second := sampler.Fill(instances)
	if second[0].CPUPercent == nil || second[0].MemoryBytes == nil {
		t.Fatalf("second sample should include cpu: %+v", second[0])
	}
	// Stopping the instance clears metrics.
	stopped := []InstanceSnapshot{{Name: "stdio", Transport: "stdio", State: StateRestarting, PID: nil}}
	third := sampler.Fill(stopped)
	if third[0].CPUPercent != nil || third[0].MemoryBytes != nil {
		t.Fatal("stopped instance metrics must be cleared")
	}
}

func TestServiceTickerFlushAndMetricsTick(t *testing.T) {
	emitter := &recordingEmitter{}
	service := NewService(emitter)
	service.flushInterval = 10 * time.Millisecond
	service.metricsInterval = 10 * time.Millisecond
	service.Start(func() []InstanceSnapshot {
		return []InstanceSnapshot{{Name: "s", Transport: "http", State: StateRunning}}
	})
	service.RecordLog("s", "info", "proxy", "tick")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		events := emitter.snapshot()
		hasLog, hasMetrics := false, false
		for _, event := range events {
			if event.name == EventLogsAppend {
				hasLog = true
			}
			if event.name == EventMetricsTick {
				ticks := event.payload.([]InstanceSnapshot)
				if len(ticks) != 1 || ticks[0].CPUPercent != nil {
					t.Fatalf("unexpected metrics payload: %+v", ticks)
				}
				hasMetrics = true
			}
		}
		if hasLog && hasMetrics {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	service.Stop()
	sawLog, sawMetrics := false, false
	for _, event := range emitter.snapshot() {
		sawLog = sawLog || event.name == EventLogsAppend
		sawMetrics = sawMetrics || event.name == EventMetricsTick
	}
	if !sawLog || !sawMetrics {
		t.Fatalf("expected log and metrics events: %+v", emitter.snapshot())
	}
}

func TestPublishEvents(t *testing.T) {
	emitter := &recordingEmitter{}
	service := NewService(emitter)
	service.PublishState(InstanceSnapshot{Name: "s", State: StateRunning})
	service.PublishConfigApplied(8765, []string{"a"})
	service.PublishAppError("token=secret failed", "APP")
	events := emitter.snapshot()
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	if events[0].name != EventInstanceState || events[1].name != EventConfigApplied || events[2].name != EventAppError {
		t.Fatalf("event order/names: %+v", events)
	}
	appErr := events[2].payload.(AppErrorEvent)
	if strings.Contains(appErr.Message, "secret") {
		t.Fatalf("app error leaked secret: %q", appErr.Message)
	}
}

func TestBackpressureDropsOldest(t *testing.T) {
	service := NewService(nil)
	service.ConfigureServers(map[string]func(string) string{"s": nil})
	for i := 0; i < defaultQueueCapacity+100; i++ {
		service.RecordLog("s", "info", "proxy", "x")
	}
	if service.DroppedLogs() != 100 {
		t.Fatalf("dropped = %d", service.DroppedLogs())
	}
	if len(service.SnapshotLogs()["s"]) != RingCapacity {
		t.Fatalf("ring len = %d", len(service.SnapshotLogs()["s"]))
	}
	service.Flush()
}
