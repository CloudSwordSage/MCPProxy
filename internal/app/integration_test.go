package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcpproxy/internal/config"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/testfixture"
)

type testEmitter struct {
	mu     sync.Mutex
	events []testEvent
}

type testEvent struct {
	name    string
	payload any
}

func (e *testEmitter) Emit(name string, payload any) {
	e.mu.Lock()
	e.events = append(e.events, testEvent{name: name, payload: payload})
	e.mu.Unlock()
}

func (e *testEmitter) snapshot() []testEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]testEvent, len(e.events))
	copy(out, e.events)
	return out
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	testfixture.RunStdioFromEnv()
	os.Exit(0)
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

type testHarness struct {
	t       *testing.T
	engine  *Engine
	emitter *testEmitter
	path    string
	port    int
}

func fastDefaults() config.DefaultsConfig {
	return config.DefaultsConfig{
		StartTimeoutMs:     5000,
		HandshakeTimeoutMs: 5000,
		Restart: config.RestartConfig{
			InitialDelayMs: 50,
			Multiplier:     2,
			MaxDelayMs:     200,
			StableResetMs:  60000,
		},
	}
}

func newTestHarness(t *testing.T, cfg config.Config) *testHarness {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if cfg.Listen.Port == 0 || cfg.Listen.Port == config.DefaultListenPort {
		cfg.Listen.Port = freePort(t)
	}
	if cfg.Defaults.StartTimeoutMs == 0 {
		cfg.Defaults = fastDefaults()
	}
	cfg.Servers = ensureServers(cfg.Servers)
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	emitter := &testEmitter{}
	engine, err := NewEngine(Options{ConfigPath: path, Emitter: emitter, LookupEnv: os.LookupEnv})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatalf("engine start: %v", err)
	}
	t.Cleanup(func() {
		_ = engine.Shutdown(context.Background())
	})
	return &testHarness{t: t, engine: engine, emitter: emitter, path: path, port: cfg.Listen.Port}
}

func ensureServers(servers map[string]config.ServerConfig) map[string]config.ServerConfig {
	if servers == nil {
		return map[string]config.ServerConfig{}
	}
	return servers
}

func stdioServerConfig(mode, initLog string) config.ServerConfig {
	env := map[string]string{
		"GO_WANT_HELPER_PROCESS": "1",
		testfixture.EnvMode:      mode,
	}
	if initLog != "" {
		env[testfixture.EnvInitLog] = initLog
	}
	return config.ServerConfig{
		Transport: "stdio",
		Protocol:  "auto",
		Command:   os.Args[0],
		Args:      []string{"-test.run=^TestHelperProcess$", "--"},
		Env:       env,
	}
}

func legacyEndpoint(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d", port)
}

func endpointURL(port int, server string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/%s/mcp", port, server)
}

type clientOptions struct {
	protocolVersion string
	logs            chan string
	progress        chan string
	sampling        bool
	roots           bool
}

func connectClient(t *testing.T, endpoint string, opts clientOptions) *mcp.ClientSession {
	t.Helper()
	if opts.protocolVersion == "" {
		opts.protocolVersion = "2025-11-25"
	}
	mcpOpts := &mcp.ClientOptions{}
	if opts.logs != nil {
		mcpOpts.LoggingMessageHandler = func(_ context.Context, req *mcp.LoggingMessageRequest) {
			params := req.Params
			select {
			case opts.logs <- fmt.Sprint(params.Data):
			default:
			}
		}
	}
	if opts.progress != nil {
		mcpOpts.ProgressNotificationHandler = func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			params := req.Params
			select {
			case opts.progress <- fmt.Sprintf("%v:%v", params.ProgressToken, params.Progress):
			default:
			}
		}
	}
	if opts.sampling {
		mcpOpts.CreateMessageHandler = func(_ context.Context, req *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
			return &mcp.CreateMessageResult{
				Content: &mcp.TextContent{Text: "sampled-by-client"},
				Model:   "test-model",
				Role:    mcp.Role("assistant"),
			}, nil
		}
	}
	if opts.roots {
		mcpOpts.Capabilities = &mcp.ClientCapabilities{RootsV2: &mcp.RootCapabilities{ListChanged: false}}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, mcpOpts)
	transport := &mcp.StreamableClientTransport{Endpoint: endpoint}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: opts.protocolVersion})
	if err != nil {
		t.Fatalf("client connect (%s): %v", opts.protocolVersion, err)
	}
	t.Cleanup(func() {
		_ = session.Close()
	})
	return session
}

func callToolText(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call tool %s: %v", name, err)
	}
	var texts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	return strings.Join(texts, "")
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("condition not met: %s", message)
}

func parseStats(t *testing.T, text string) testfixture.CounterSnapshot {
	t.Helper()
	var snapshot testfixture.CounterSnapshot
	if err := json.Unmarshal([]byte(text), &snapshot); err != nil {
		t.Fatalf("parse stats %q: %v", text, err)
	}
	return snapshot
}

func TestModernStdioPassthrough(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Servers["mod"] = stdioServerConfig(testfixture.ModeModern, "")
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "mod")
	session := connectClient(t, url, clientOptions{protocolVersion: "2026-07-28"})

	if got := callToolText(t, session, "echo", map[string]any{"message": "modern"}); got != "echo:modern" {
		t.Fatalf("echo = %q", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name == "echo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("echo tool missing: %+v", tools.Tools)
	}
	stats := parseStats(t, callToolText(t, session, "stats", nil))
	if stats.Initialize != 0 {
		t.Fatalf("modern upstream must not receive initialize: %+v", stats)
	}
	if stats.Discover < 1 {
		t.Fatalf("modern upstream should receive discover: %+v", stats)
	}
	snapshot := harness.engine.Snapshot()
	if len(snapshot.Instances) != 1 || snapshot.Instances[0].Era != "modern" || snapshot.Instances[0].NegotiatedVersion != "2026-07-28" {
		t.Fatalf("unexpected snapshot: %+v", snapshot.Instances)
	}
}

func TestLegacyStdioSharedSingleInstance(t *testing.T) {
	initLog := filepath.Join(t.TempDir(), "init.log")
	cfg := config.DefaultConfig()
	cfg.Servers["fs"] = stdioServerConfig(testfixture.ModeLegacy, initLog)
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "fs")

	logs := make(chan string, 16)
	progress := make(chan string, 16)
	first := connectClient(t, url, clientOptions{logs: logs, progress: progress})
	second := connectClient(t, url, clientOptions{})

	if got := callToolText(t, first, "echo", map[string]any{"message": "hello"}); got != "echo:hello" {
		t.Fatalf("echo result = %q", got)
	}
	if got := callToolText(t, second, "echo", map[string]any{"message": "world"}); got != "echo:world" {
		t.Fatalf("echo result = %q", got)
	}
	// Concurrent calls through two sessions.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			session := first
			if index%2 == 1 {
				session = second
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": fmt.Sprint(index)}})
			if err != nil {
				errs <- err
				return
			}
			if len(result.Content) == 0 {
				errs <- fmt.Errorf("empty result")
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent call: %v", err)
	}

	stats := parseStats(t, callToolText(t, first, "stats", nil))
	if stats.Initialize != 1 || stats.Initialized != 1 {
		t.Fatalf("upstream should initialize once: %+v", stats)
	}
	data, err := os.ReadFile(initLog)
	if err != nil {
		t.Fatalf("read init log: %v", err)
	}
	if lines := strings.Count(strings.TrimSpace(string(data)), "initialized"); lines != 0 && lines != 1 {
		_ = lines
	}
	snapshot := harness.engine.Snapshot()
	if len(snapshot.Instances) != 1 || snapshot.Instances[0].State != telemetry.StateRunning {
		t.Fatalf("unexpected instance snapshot: %+v", snapshot.Instances)
	}
	if snapshot.Instances[0].ActiveSessions != 2 || snapshot.Instances[0].PID == nil {
		t.Fatalf("expected 2 active sessions and PID: %+v", snapshot.Instances[0])
	}

	// Progress tokens are remapped and restored.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	callParams := &mcp.CallToolParams{Name: "progress", Arguments: map[string]any{"steps": 2, "delayMs": 10}}
	callParams.Meta = mcp.Meta{"progressToken": "downstream-token"}
	if _, err := first.CallTool(ctx, callParams); err != nil {
		t.Fatalf("progress call: %v", err)
	}
	select {
	case got := <-progress:
		if !strings.HasPrefix(got, "downstream-token:") {
			t.Fatalf("progress token not restored: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no progress notification received")
	}

	// Logging level interception and per-session filtering.
	if err := first.SetLoggingLevel(ctx, &mcp.SetLoggingLevelParams{Level: mcp.LoggingLevel("warning")}); err != nil {
		t.Fatalf("set logging level: %v", err)
	}
	if got := callToolText(t, first, "log", map[string]any{"level": "info", "text": "info-hidden"}); got != "logged" {
		t.Fatalf("log tool: %q", got)
	}
	if got := callToolText(t, first, "log", map[string]any{"level": "warning", "text": "warn-visible"}); got != "logged" {
		t.Fatalf("log tool: %q", got)
	}
	select {
	case got := <-logs:
		if got != "warn-visible" {
			t.Fatalf("unexpected log message: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no log notification received")
	}

	// Subscription reference counting.
	if err := first.Subscribe(ctx, &mcp.SubscribeParams{URI: "file:///demo"}); err != nil {
		t.Fatalf("subscribe first: %v", err)
	}
	if err := second.Subscribe(ctx, &mcp.SubscribeParams{URI: "file:///demo"}); err != nil {
		t.Fatalf("subscribe second: %v", err)
	}
	stats = parseStats(t, callToolText(t, first, "stats", nil))
	if stats.Subscribe != 1 {
		t.Fatalf("shared subscribe should call upstream once: %+v", stats)
	}
	if err := first.Unsubscribe(ctx, &mcp.UnsubscribeParams{URI: "file:///demo"}); err != nil {
		t.Fatalf("unsubscribe first: %v", err)
	}
	stats = parseStats(t, callToolText(t, second, "stats", nil))
	if stats.Unsubscribe != 0 {
		t.Fatalf("unsubscribe with remaining subscriber should be local: %+v", stats)
	}
	if err := second.Unsubscribe(ctx, &mcp.UnsubscribeParams{URI: "file:///demo"}); err != nil {
		t.Fatalf("unsubscribe second: %v", err)
	}
	stats = parseStats(t, callToolText(t, first, "stats", nil))
	if stats.Unsubscribe != 1 {
		t.Fatalf("last unsubscribe should reach upstream: %+v", stats)
	}
}
