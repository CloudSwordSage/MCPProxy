package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/testfixture"
)

func TestAutoPrefersModernAndExplicitLegacyLock(t *testing.T) {
	fixture := testfixture.New(testfixture.Options{
		SupportedVersions: []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26"},
	})
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return fixture.Server }, &mcp.StreamableHTTPOptions{Stateless: true})
	upstreamServer := httptest.NewServer(inner)
	t.Cleanup(upstreamServer.Close)

	// auto must lock Modern because the upstream supports 2026-07-28.
	autoCfg := config.DefaultConfig()
	autoCfg.Servers["both"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	autoHarness := newTestHarness(t, autoCfg)
	modernClient := connectClient(t, endpointURL(autoHarness.port, "both"), clientOptions{protocolVersion: "2026-07-28"})
	if got := callToolText(t, modernClient, "echo", map[string]any{"message": "auto-modern"}); got != "echo:auto-modern" {
		t.Fatalf("echo = %q", got)
	}
	snapshot := autoHarness.engine.Snapshot()
	if snapshot.Instances[0].Era != "modern" || snapshot.Instances[0].NegotiatedVersion != "2026-07-28" {
		t.Fatalf("auto should lock modern: %+v", snapshot.Instances[0])
	}
	_, parsed, raw := rawLegacyInitialize(t, endpointURL(autoHarness.port, "both"), "2025-11-25")
	errObj, ok := parsed["error"].(map[string]any)
	if !ok || int(errObj["code"].(float64)) != protocol.CodeProxyProtocolMismatch {
		t.Fatalf("legacy downstream should get PROTOCOL_MISMATCH: %s", raw)
	}
	data := errObj["data"].(map[string]any)
	versions, _ := data["supported"].([]any)
	if len(versions) != 1 || versions[0] != "2026-07-28" {
		t.Fatalf("supported versions = %v", data["supported"])
	}

	// Explicit legacy lock skips Modern probing and rejects Modern downstream with non-JSON-RPC 400.
	discoverBaseline := fixture.Counters.Discover.Load()
	legacyCfg := config.DefaultConfig()
	legacyCfg.Servers["both"] = config.ServerConfig{Transport: "http", Protocol: "2025-11-25", URL: upstreamServer.URL}
	legacyHarness := newTestHarness(t, legacyCfg)
	legacySession := newRawLegacySession(t, endpointURL(legacyHarness.port, "both"), "2025-11-25")
	if legacySession.version != "2025-11-25" {
		t.Fatalf("negotiated version = %q", legacySession.version)
	}
	if _, _, raw := legacySession.call(2, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"message": "locked-legacy"}}); !strings.Contains(string(raw), "echo:locked-legacy") {
		t.Fatalf("legacy call failed: %s", raw)
	}
	legacySnapshot := legacyHarness.engine.Snapshot()
	if legacySnapshot.Instances[0].Era != "legacy" || legacySnapshot.Instances[0].NegotiatedVersion != "2025-11-25" {
		t.Fatalf("explicit legacy lock failed: %+v", legacySnapshot.Instances[0])
	}
	if fixture.Counters.Discover.Load() != discoverBaseline {
		t.Fatalf("explicit legacy lock must not send server/discover, delta=%d", fixture.Counters.Discover.Load()-discoverBaseline)
	}
}

func concurrentRawPost(url, sessionID, version string, id int, message string) error {
	params, _ := json.Marshal(map[string]any{
		"name":      "echo",
		"arguments": map[string]any{"message": message},
	})
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":%s}`, id, params)
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", sessionID)
	req.Header.Set("MCP-Protocol-Version", version)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		return readErr
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %s", resp.StatusCode, raw)
	}
	messages := parseSSEMessages(raw)
	if len(messages) == 0 {
		return fmt.Errorf("no messages in response: %s", raw)
	}
	last := messages[len(messages)-1]
	if last["error"] != nil {
		return fmt.Errorf("json-rpc error: %s", raw)
	}
	if !strings.Contains(string(raw), "echo:"+message) {
		return fmt.Errorf("unexpected response: %s", raw)
	}
	return nil
}

func TestConcurrentSessionsAndInFlightRequests(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping stress test in short mode")
	}
	initLog := t.TempDir() + "/init.log"
	cfg := config.DefaultConfig()
	cfg.Servers["fs"] = stdioServerConfig(testfixture.ModeLegacy, initLog)
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "fs")

	const sessionCount = 32
	const perSession = 4
	sessions := make([]*rawLegacySession, 0, sessionCount)
	for i := 0; i < sessionCount; i++ {
		sessions = append(sessions, newRawLegacySession(t, url, "2025-11-25"))
	}
	var wg sync.WaitGroup
	errs := make(chan error, sessionCount*perSession)
	start := make(chan struct{})
	for i := 0; i < sessionCount; i++ {
		for j := 0; j < perSession; j++ {
			wg.Add(1)
			go func(session *rawLegacySession, si, rj int) {
				defer wg.Done()
				<-start
				if err := concurrentRawPost(url, session.sessionID, session.version, si*100+rj+1, fmt.Sprintf("s%d-r%d", si, rj)); err != nil {
					errs <- err
				}
			}(sessions[i], i, j)
		}
	}
	startTime := time.Now()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent request failed: %v", err)
	}
	if elapsed := time.Since(startTime); elapsed > 30*time.Second {
		t.Fatalf("concurrent load took too long: %v", elapsed)
	}

	snapshot := harness.engine.Snapshot()
	if len(snapshot.Instances) != 1 {
		t.Fatalf("expected one instance, got %d", len(snapshot.Instances))
	}
	instance := snapshot.Instances[0]
	if instance.ActiveSessions != sessionCount {
		t.Fatalf("active sessions = %d", instance.ActiveSessions)
	}
	if instance.PID == nil || instance.State != telemetry.StateRunning {
		t.Fatalf("unexpected instance status: %+v", instance)
	}
	if instance.TotalRequests < sessionCount*perSession {
		t.Fatalf("total requests = %d", instance.TotalRequests)
	}
	if instance.InFlight != 0 {
		t.Fatalf("in-flight leaked: %d", instance.InFlight)
	}
	if harness.engine.Snapshot().Audit["fs"] == nil {
		t.Fatal("audit entries missing")
	}
	// The upstream initialized exactly once for all 32 sessions.
	stats := parseStats(t, callToolText(t, connectClient(t, url, clientOptions{}), "stats", nil))
	if stats.Initialize != 1 {
		t.Fatalf("upstream initialized %d times", stats.Initialize)
	}
	data, err := readFileString(initLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(data, "initialized") != 1 {
		t.Fatalf("notifications/initialized count = %d (%q)", strings.Count(data, "initialized"), data)
	}
}

func readFileString(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}
