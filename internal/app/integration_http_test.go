package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcpproxy/internal/config"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/testfixture"
)

func legacyFixtureOptions() testfixture.Options {
	return testfixture.Options{SupportedVersions: []string{"2025-11-25", "2025-06-18", "2025-03-26"}}
}

func modernFixtureOptions(jsonResponse bool) testfixture.Options {
	return testfixture.Options{SupportedVersions: []string{"2026-07-28"}, JSONResponse: jsonResponse}
}

func startHTTPFixture(t *testing.T, mode string, opts testfixture.Options) (*testfixture.Fixture, *httptest.Server) {
	t.Helper()
	fixture := testfixture.New(opts)
	server := httptest.NewServer(fixture.Handler(mode))
	t.Cleanup(server.Close)
	return fixture, server
}

func TestModernStdioSubscriptionsListen(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Servers["mod"] = stdioServerConfig(testfixture.ModeModern, "")
	harness := newTestHarness(t, cfg)
	notified := make(chan struct{}, 4)
	client := mcp.NewClient(&mcp.Implementation{Name: "modern-client", Version: "1.0.0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case notified <- struct{}{}:
			default:
			}
		},
	})
	transport := &mcp.StreamableClientTransport{Endpoint: endpointURL(harness.port, "mod")}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatalf("connect modern: %v", err)
	}
	defer session.Close()
	if got := callToolText(t, session, "echo", map[string]any{"message": "listen"}); got != "echo:listen" {
		t.Fatalf("echo = %q", got)
	}
	if got := callToolText(t, session, "notify", map[string]any{"kind": "tools"}); got != "notified" {
		t.Fatalf("notify = %q", got)
	}
	select {
	case <-notified:
	case <-time.After(5 * time.Second):
		t.Fatal("modern subscriptions/listen notification not received")
	}
}

func TestModernHTTPJSONPassthrough(t *testing.T) {
	fixture, upstreamServer := startHTTPFixture(t, testfixture.ModeModern, modernFixtureOptions(true))
	cfg := config.DefaultConfig()
	cfg.Servers["remote"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)

	body := `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"echo","arguments":{"message":"json-mode"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err := http.NewRequest(http.MethodPost, endpointURL(harness.port, "remote"), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "echo")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("raw modern request: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, raw)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected JSON passthrough, got content-type %q body=%s", ct, raw)
	}
	if !strings.Contains(string(raw), "echo:json-mode") {
		t.Fatalf("unexpected body: %s", raw)
	}
	if fixture.Counters.Discover.Load() < 1 {
		t.Fatal("expected discover probes on upstream")
	}
}

func TestModernHTTPSSEPassthrough(t *testing.T) {
	_, upstreamServer := startHTTPFixture(t, testfixture.ModeModern, modernFixtureOptions(false))
	cfg := config.DefaultConfig()
	cfg.Servers["remote"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)
	session := connectClient(t, endpointURL(harness.port, "remote"), clientOptions{protocolVersion: "2026-07-28"})
	if got := callToolText(t, session, "echo", map[string]any{"message": "sse"}); got != "echo:sse" {
		t.Fatalf("echo = %q", got)
	}
	// Modern downstream GET/DELETE must be 405 with Allow: POST.
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, _ := http.NewRequest(method, endpointURL(harness.port, "remote"), nil)
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
			t.Fatalf("%s: status=%d allow=%q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

func TestLegacyHTTPStatefulShared(t *testing.T) {
	fixture, upstreamServer := startHTTPFixture(t, testfixture.ModeLegacy, legacyFixtureOptions())
	cfg := config.DefaultConfig()
	cfg.Servers["legacy"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "legacy")
	first := connectClient(t, url, clientOptions{})
	second := connectClient(t, url, clientOptions{})
	if got := callToolText(t, first, "echo", map[string]any{"message": "one"}); got != "echo:one" {
		t.Fatalf("first echo = %q", got)
	}
	if got := callToolText(t, second, "echo", map[string]any{"message": "two"}); got != "echo:two" {
		t.Fatalf("second echo = %q", got)
	}
	stats := parseStats(t, callToolText(t, first, "stats", nil))
	if stats.Initialize != 1 {
		t.Fatalf("legacy HTTP upstream should initialize once: %+v", stats)
	}
	if fixture.Counters.Initialize.Load() != 1 {
		t.Fatalf("fixture initialize counter = %d", fixture.Counters.Initialize.Load())
	}
}

func TestLegacyHTTPUpstreamGET405Tolerated(t *testing.T) {
	fixture := testfixture.New(legacyFixtureOptions())
	inner := fixture.Handler(testfixture.ModeLegacy)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cfg := config.DefaultConfig()
	cfg.Servers["legacy"] = config.ServerConfig{Transport: "http", Protocol: "2025-11-25", URL: server.URL}
	harness := newTestHarness(t, cfg)
	session := connectClient(t, endpointURL(harness.port, "legacy"), clientOptions{})
	if got := callToolText(t, session, "echo", map[string]any{"message": "no-get"}); got != "echo:no-get" {
		t.Fatalf("echo = %q", got)
	}
	// Give the GET listener a moment to receive 405; the instance must remain running.
	time.Sleep(50 * time.Millisecond)
	snapshot := harness.engine.Snapshot()
	if snapshot.Instances[0].State != telemetry.StateRunning {
		t.Fatalf("instance should stay running after GET 405: %+v", snapshot.Instances[0])
	}
}

func TestHTTPUpstreamCustomHeadersAndExpansion(t *testing.T) {
	fixture := testfixture.New(modernFixtureOptions(false))
	inner := fixture.Handler(testfixture.ModeModern)
	var authOK atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Fixture-Auth") != "Bearer expanded-secret" {
			http.Error(w, "missing auth header", http.StatusUnauthorized)
			return
		}
		authOK.Add(1)
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cfg := config.DefaultConfig()
	cfg.Listen.Port = freePort(t)
	cfg.Defaults = fastDefaults()
	cfg.Servers["remote"] = config.ServerConfig{
		Transport: "http", Protocol: "auto", URL: server.URL,
		Headers: map[string]string{"X-Fixture-Auth": "Bearer ${REMOTE_SECRET}"},
	}
	path := t.TempDir() + "/config.json"
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	emitter := &testEmitter{}
	engine, err := NewEngine(Options{
		ConfigPath: path, Emitter: emitter,
		LookupEnv: func(name string) (string, bool) {
			if name == "REMOTE_SECRET" {
				return "expanded-secret", true
			}
			return "", false
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Shutdown(context.Background()) })
	session := connectClient(t, endpointURL(cfg.Listen.Port, "remote"), clientOptions{protocolVersion: "2026-07-28"})
	if got := callToolText(t, session, "echo", map[string]any{"message": "authed"}); got != "echo:authed" {
		t.Fatalf("echo = %q", got)
	}
	if authOK.Load() == 0 {
		t.Fatal("custom header was not injected")
	}
	rawConfig, _ := os.ReadFile(path)
	if strings.Contains(string(rawConfig), "expanded-secret") || !strings.Contains(string(rawConfig), "${REMOTE_SECRET}") {
		t.Fatalf("expanded secret leaked to file: %s", rawConfig)
	}
}

func TestLegacyHTTPUpstreamSessionLostRecovery(t *testing.T) {
	fixture := testfixture.New(legacyFixtureOptions())
	inner := fixture.Handler(testfixture.ModeLegacy)
	var force404 atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && force404.CompareAndSwap(true, false) {
			http.Error(w, "session lost", http.StatusNotFound)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	cfg := config.DefaultConfig()
	cfg.Servers["legacy"] = config.ServerConfig{Transport: "http", Protocol: "2025-11-25", URL: server.URL}
	harness := newTestHarness(t, cfg)
	session := connectClient(t, endpointURL(harness.port, "legacy"), clientOptions{})
	if got := callToolText(t, session, "echo", map[string]any{"message": "before"}); got != "echo:before" {
		t.Fatalf("echo before = %q", got)
	}
	beforeInit := fixture.Counters.Initialize.Load()
	force404.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "lost"}})
	cancel()
	if err == nil {
		t.Fatal("expected session-lost call to fail")
	}
	// Auto re-initialization happens after the backoff delay; fingerprint unchanged keeps the session.
	waitFor(t, 5*time.Second, func() bool {
		return fixture.Counters.Initialize.Load() > beforeInit
	}, "upstream session re-initialized")
	waitFor(t, 5*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].State == "running"
	}, "instance running after session re-init")
	if got := callToolText(t, session, "echo", map[string]any{"message": "after"}); got != "echo:after" {
		t.Fatalf("echo after recovery = %q", got)
	}
}

func rawLegacyInitialize(t *testing.T, endpoint, protocolVersion string) (*http.Response, map[string]any, string) {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"raw","version":"1.0"}}}`, protocolVersion)
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var parsed map[string]any
	_ = json.Unmarshal(raw, &parsed)
	return resp, parsed, string(raw)
}

func TestLegacyDownstreamAgainstModernUpstream(t *testing.T) {
	_, upstreamServer := startHTTPFixture(t, testfixture.ModeModern, modernFixtureOptions(false))
	cfg := config.DefaultConfig()
	cfg.Servers["modern-only"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)
	resp, parsed, raw := rawLegacyInitialize(t, endpointURL(harness.port, "modern-only"), "2025-11-25")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body=%s", resp.StatusCode, raw)
	}
	errObj, ok := parsed["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected JSON-RPC error, got %s", raw)
	}
	if int(errObj["code"].(float64)) != -32050 {
		t.Fatalf("error code = %v", errObj["code"])
	}
	data := errObj["data"].(map[string]any)
	if data["proxyCode"] != "PROTOCOL_MISMATCH" {
		t.Fatalf("proxyCode = %v", data["proxyCode"])
	}
	versions, _ := data["supported"].([]any)
	if len(versions) != 1 || versions[0] != "2026-07-28" {
		t.Fatalf("supported = %v", data["supported"])
	}
}

func TestModernDownstreamFallsBackToLegacyLockedUpstream(t *testing.T) {
	_, upstreamServer := startHTTPFixture(t, testfixture.ModeLegacy, legacyFixtureOptions())
	cfg := config.DefaultConfig()
	cfg.Servers["legacy-only"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)
	// Raw modern POST must get HTTP 400 plain text (not a recognizable Modern JSON-RPC error).
	body := `{"jsonrpc":"2.0","id":5,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, _ := http.NewRequest(http.MethodPost, endpointURL(harness.port, "legacy-only"), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/list")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", resp.StatusCode, rawBody)
	}
	if strings.HasPrefix(strings.TrimSpace(string(rawBody)), "{") {
		t.Fatalf("modern-legacy boundary must not return JSON-RPC error body: %s", rawBody)
	}
	// Official dual-era SDK client falls back to Legacy initialize and works.
	session := connectClient(t, endpointURL(harness.port, "legacy-only"), clientOptions{protocolVersion: "2026-07-28"})
	if got := callToolText(t, session, "echo", map[string]any{"message": "fallback"}); got != "echo:fallback" {
		t.Fatalf("echo = %q", got)
	}
}

func TestModernRequestTimeout(t *testing.T) {
	_, upstreamServer := startHTTPFixture(t, testfixture.ModeModern, modernFixtureOptions(false))
	cfg := config.DefaultConfig()
	timeoutMs := 80
	cfg.Servers["slow"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL, RequestTimeoutMs: &timeoutMs}
	harness := newTestHarness(t, cfg)
	body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"sleep","arguments":{"delayMs":2000},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, _ := http.NewRequest(http.MethodPost, endpointURL(harness.port, "slow"), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "sleep")
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	elapsed := time.Since(start)
	if elapsed > time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
	if !strings.Contains(string(raw), "-32054") || !strings.Contains(string(raw), "REQUEST_TIMEOUT") {
		t.Fatalf("expected REQUEST_TIMEOUT error, got status=%d body=%s", resp.StatusCode, raw)
	}
}

func TestRequestStreamClosureCancelsModernUpstream(t *testing.T) {
	_, upstreamServer := startHTTPFixture(t, testfixture.ModeModern, modernFixtureOptions(false))
	cfg := config.DefaultConfig()
	cfg.Servers["slow"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)
	body := `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"sleep","arguments":{"delayMs":5000},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL(harness.port, "slow"), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "sleep")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	waitFor(t, 3*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].InFlight == 0
	}, "in-flight request cleaned after stream closure")
}
