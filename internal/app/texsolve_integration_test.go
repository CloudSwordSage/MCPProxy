package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shirou/gopsutil/v4/process"

	"mcpproxy/internal/config"
	"mcpproxy/internal/telemetry"
)

func texsolveBinaryPath() string {
	if path := os.Getenv("MCPPROXY_TEXSOLVE_MCP"); path != "" {
		return path
	}
	const defaultPath = `D:\TexSolve\bin\texsolve-mcp.exe`
	if _, err := os.Stat(defaultPath); err == nil {
		return defaultPath
	}
	return ""
}

func texsolveProcessPIDs(t *testing.T) []int32 {
	t.Helper()
	processes, err := process.ProcessesWithContext(context.Background())
	if err != nil {
		return nil
	}
	var pids []int32
	for _, proc := range processes {
		name, err := proc.Name()
		if err != nil {
			continue
		}
		if strings.HasPrefix(strings.ToLower(name), "texsolve-mcp") {
			pids = append(pids, proc.Pid)
		}
	}
	sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
	return pids
}

type instanceMonitor struct {
	t        *testing.T
	mu       sync.Mutex
	max      int
	pids     map[int32]struct{}
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once
}

func startInstanceMonitor(t *testing.T) *instanceMonitor {
	t.Helper()
	monitor := &instanceMonitor{t: t, pids: map[int32]struct{}{}, stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	monitor.sample()
	go func() {
		defer close(monitor.doneCh)
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-monitor.stopCh:
				return
			case <-ticker.C:
				monitor.sample()
			}
		}
	}()
	return monitor
}

func (m *instanceMonitor) sample() {
	pids := texsolveProcessPIDs(m.t)
	m.mu.Lock()
	if len(pids) > m.max {
		m.max = len(pids)
	}
	for _, pid := range pids {
		m.pids[pid] = struct{}{}
	}
	m.mu.Unlock()
}

func (m *instanceMonitor) stop() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
		<-m.doneCh
	})
	m.sample()
}

func (m *instanceMonitor) snapshot() (int, []int32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := make([]int32, 0, len(m.pids))
	for pid := range m.pids {
		seen = append(seen, pid)
	}
	sort.Slice(seen, func(i, j int) bool { return seen[i] < seen[j] })
	return m.max, seen
}

func connectTexsolveClient(endpoint string) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "texsolve-multi-client", Version: "1.0.0"}, &mcp.ClientOptions{})
	httpClient := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 4}}
	transport := &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: httpClient}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
}

func toolText(result *mcp.CallToolResult) string {
	if result == nil {
		return ""
	}
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func callTexsolve(session *mcp.ClientSession, name string, args map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", err
	}
	if result.IsError {
		return toolText(result), fmt.Errorf("tool returned isError: %s", toolText(result))
	}
	return toolText(result), nil
}

func TestTexSolveMCPSingleInstanceMultiSession(t *testing.T) {
	binary := texsolveBinaryPath()
	if binary == "" {
		t.Skip("texsolve-mcp.exe not found; set MCPPROXY_TEXSOLVE_MCP to run this test")
	}
	baseline := texsolveProcessPIDs(t)
	if len(baseline) != 0 {
		t.Fatalf("expected no pre-existing texsolve-mcp process, found %v", baseline)
	}
	cfg := config.DefaultConfig()
	cfg.Servers["texsolve-mcp"] = config.ServerConfig{
		Transport: "stdio",
		Protocol:  "2025-11-25",
		Command:   binary,
	}
	harness := newTestHarness(t, cfg)
	endpoint := endpointURL(harness.port, "texsolve-mcp")
	monitor := startInstanceMonitor(t)
	defer monitor.stop()

	// 12 independent clients connect concurrently against a lazy-started upstream.
	const clientCount = 12
	sessions := make([]*mcp.ClientSession, clientCount)
	connectErrs := make([]error, clientCount)
	var connectWG sync.WaitGroup
	startGate := make(chan struct{})
	for i := 0; i < clientCount; i++ {
		connectWG.Add(1)
		go func(index int) {
			defer connectWG.Done()
			<-startGate
			session, err := connectTexsolveClient(endpoint)
			if err != nil {
				connectErrs[index] = err
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			tools, listErr := session.ListTools(ctx, &mcp.ListToolsParams{})
			cancel()
			if listErr != nil {
				connectErrs[index] = listErr
				_ = session.Close()
				return
			}
			if len(tools.Tools) != 15 {
				connectErrs[index] = fmt.Errorf("expected 15 tools, got %d", len(tools.Tools))
				_ = session.Close()
				return
			}
			foundEvaluate := false
			for _, tool := range tools.Tools {
				if tool.Name == "texsolve_evaluate" {
					foundEvaluate = true
				}
			}
			if !foundEvaluate {
				connectErrs[index] = fmt.Errorf("texsolve_evaluate tool missing")
				_ = session.Close()
				return
			}
			sessions[index] = session
		}(i)
	}
	close(startGate)
	connectWG.Wait()
	for index, err := range connectErrs {
		if err != nil {
			t.Fatalf("client %d setup failed: %v", index, err)
		}
	}
	t.Cleanup(func() {
		for _, session := range sessions {
			if session != nil {
				_ = session.Close()
			}
		}
	})

	// Extra raw HTTP connections: independent GET SSE stream per Legacy session.
	rawSessions := make([]*rawLegacySession, 0, 4)
	sseBodies := make([]io.Closer, 0, 4)
	for i := 0; i < 4; i++ {
		raw := newRawLegacySession(t, endpoint, "2025-11-25")
		rawSessions = append(rawSessions, raw)
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Mcp-Session-Id", raw.sessionID)
		req.Header.Set("MCP-Protocol-Version", raw.version)
		resp, err := raw.client.Do(req)
		if err != nil {
			t.Fatalf("open raw SSE connection %d: %v", i, err)
		}
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			_ = resp.Body.Close()
			t.Fatalf("raw SSE connection %d: status=%d content-type=%q", i, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		sseBodies = append(sseBodies, resp.Body)
	}
	// Raw Legacy session call through standalone HTTP client.
	rawResult, status, rawBody := rawSessions[0].call(900, "tools/call", map[string]any{
		"name":      "texsolve_evaluate",
		"arguments": map[string]any{"expression": `\frac{1}{3}+\frac{1}{6}`},
	})
	if status != http.StatusOK || len(rawResult) == 0 || !strings.Contains(string(rawBody), `\frac{1}{2}`) {
		t.Fatalf("raw session call failed: status=%d messages=%v body=%s", status, rawResult, rawBody)
	}
	for _, body := range sseBodies {
		_ = body.Close()
	}

	// Persistent context created by one session is visible from other sessions:
	// proof that all downstream sessions share one upstream instance/state.
	if text, err := callTexsolve(sessions[0], "texsolve_context", map[string]any{"action": "create", "context_id": "proxy-shared"}); err != nil || !strings.Contains(text, "Created persistent context") {
		t.Fatalf("create shared context: %q err=%v", text, err)
	}
	if text, err := callTexsolve(sessions[1], "texsolve_define", map[string]any{"context_id": "proxy-shared", "expression": "f(x):=x^2+1"}); err != nil || !strings.Contains(text, "f(x):=x^2+1") {
		t.Fatalf("define in shared context: %q err=%v", text, err)
	}
	if text, err := callTexsolve(sessions[2], "texsolve_evaluate", map[string]any{"context_id": "proxy-shared", "expression": "f(3)"}); err != nil || !strings.Contains(text, "10") {
		t.Fatalf("evaluate shared context: %q err=%v", text, err)
	}

	// Concurrent multi-session requests: 12 sessions x 4 in-flight calls per wave,
	// repeated for several waves while the process monitor samples continuously.
	const callsPerSession = 4
	const rounds = 5
	for round := 0; round < rounds; round++ {
		var callWG sync.WaitGroup
		callErrs := make(chan error, clientCount*callsPerSession)
		waveStart := make(chan struct{})
		for i := 0; i < clientCount; i++ {
			for j := 0; j < callsPerSession; j++ {
				callWG.Add(1)
				go func(session *mcp.ClientSession, si, rj, wave int) {
					defer callWG.Done()
					<-waveStart
					expression := `\frac{1}{3}+\frac{1}{6}`
					expect := `\frac{1}{2}`
					if (si+rj+wave)%2 == 1 {
						expression = `\sqrt{144}`
						expect = "12"
					}
					text, err := callTexsolve(session, "texsolve_evaluate", map[string]any{"expression": expression})
					if err != nil {
						callErrs <- fmt.Errorf("round %d session %d call %d: %w", wave, si, rj, err)
						return
					}
					if !strings.Contains(text, expect) {
						callErrs <- fmt.Errorf("round %d session %d call %d unexpected result: %q", wave, si, rj, text)
					}
				}(sessions[i], i, j, round)
			}
		}
		close(waveStart)
		callWG.Wait()
		close(callErrs)
		for err := range callErrs {
			t.Fatalf("concurrent call failed: %v", err)
		}
	}

	// Verify instance state and process monitoring while everything is still running.
	monitor.sample()
	maxProcesses, seenPIDs := monitor.snapshot()
	if maxProcesses != 1 || len(seenPIDs) != 1 {
		t.Fatalf("expected exactly one texsolve-mcp process, max=%d pids=%v", maxProcesses, seenPIDs)
	}
	livePIDs := texsolveProcessPIDs(t)
	if len(livePIDs) != 1 || livePIDs[0] != seenPIDs[0] {
		t.Fatalf("live texsolve-mcp processes = %v, expected only %v", livePIDs, seenPIDs)
	}
	snapshot := harness.engine.Snapshot()
	if len(snapshot.Instances) != 1 {
		t.Fatalf("expected one instance snapshot, got %d", len(snapshot.Instances))
	}
	instance := snapshot.Instances[0]
	if instance.State != telemetry.StateRunning || instance.PID == nil || int32(*instance.PID) != seenPIDs[0] {
		t.Fatalf("unexpected instance snapshot: %+v (observed pid %d)", instance, seenPIDs[0])
	}
	if instance.Era != "legacy" || instance.NegotiatedVersion != "2025-11-25" {
		t.Fatalf("unexpected protocol lock: era=%q version=%q", instance.Era, instance.NegotiatedVersion)
	}
	if instance.Restarts != 0 || instance.TotalErrors != 0 {
		t.Fatalf("unexpected restarts/errors: %+v", instance)
	}
	if instance.ActiveSessions < clientCount+len(rawSessions) {
		t.Fatalf("active sessions = %d, expected at least %d", instance.ActiveSessions, clientCount+len(rawSessions))
	}
	if instance.TotalRequests < clientCount*callsPerSession*rounds {
		t.Fatalf("total requests = %d, expected at least %d", instance.TotalRequests, clientCount*callsPerSession*rounds)
	}
	if instance.InFlight != 0 {
		t.Fatalf("in-flight requests not drained: %d", instance.InFlight)
	}

	// Closing downstream sessions must keep the single shared upstream alive.
	for _, session := range sessions {
		_ = session.Close()
	}
	for _, raw := range rawSessions {
		status, body := raw.postRaw("", http.MethodDelete)
		if status != http.StatusNoContent {
			t.Fatalf("raw DELETE failed: status=%d body=%s", status, body)
		}
	}
	waitFor(t, 5*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].ActiveSessions == 0
	}, "downstream sessions closed")
	if live := texsolveProcessPIDs(t); len(live) != 1 || live[0] != seenPIDs[0] {
		t.Fatalf("upstream process should remain single after session closes: %v", live)
	}

	// Shutdown terminates the upstream process and releases the port.
	if err := harness.engine.Shutdown(context.Background()); err != nil {
		t.Fatalf("engine shutdown: %v", err)
	}
	monitor.stop()
	waitFor(t, 8*time.Second, func() bool { return len(texsolveProcessPIDs(t)) == 0 }, "texsolve-mcp process exited after shutdown")
	if maxProcesses, seenPIDs = monitor.snapshot(); maxProcesses != 1 || len(seenPIDs) != 1 {
		t.Fatalf("process monitor saw unexpected instances: max=%d pids=%v", maxProcesses, seenPIDs)
	}
}
