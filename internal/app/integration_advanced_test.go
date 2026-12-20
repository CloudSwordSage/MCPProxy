package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/testfixture"
)

type rawLegacySession struct {
	t         *testing.T
	url       string
	sessionID string
	version   string
	client    *http.Client
}

func newRawLegacySession(t *testing.T, url, requestedVersion string) *rawLegacySession {
	t.Helper()
	resp, parsed, raw := rawLegacyInitialize(t, url, requestedVersion)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initialize status=%d body=%s", resp.StatusCode, raw)
	}
	result, ok := parsed["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize failed: %s", raw)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		t.Fatal("missing Mcp-Session-Id header")
	}
	version, _ := result["protocolVersion"].(string)
	session := &rawLegacySession{t: t, url: url, sessionID: sessionID, version: version, client: &http.Client{}}
	status, _ := session.postRaw(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, "")
	if status != http.StatusAccepted {
		t.Fatalf("initialized status = %d", status)
	}
	return session
}

func (s *rawLegacySession) postRaw(body, method string) (int, []byte) {
	s.t.Helper()
	req, err := http.NewRequest(methodOrPost(method), s.url, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", s.sessionID)
	if s.version != "" {
		req.Header.Set("MCP-Protocol-Version", s.version)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatalf("session post: %v", err)
	}
	data, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, data
}

func methodOrPost(method string) string {
	if method == "" {
		return http.MethodPost
	}
	return method
}

func (s *rawLegacySession) openRequest(id int, method string, params any) *http.Response {
	s.t.Helper()
	paramsRaw, _ := json.Marshal(params)
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, paramsRaw)
	req, err := http.NewRequest(http.MethodPost, s.url, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", s.sessionID)
	req.Header.Set("MCP-Protocol-Version", s.version)
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatalf("open request: %v", err)
	}
	return resp
}

func (s *rawLegacySession) call(id int, method string, params any) ([]map[string]any, int, []byte) {
	s.t.Helper()
	resp := s.openRequest(id, method, params)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, raw
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		var msg map[string]any
		_ = json.Unmarshal(raw, &msg)
		return []map[string]any{msg}, resp.StatusCode, raw
	}
	return parseSSEMessages(raw), resp.StatusCode, raw
}

func parseSSEMessages(raw []byte) []map[string]any {
	var out []map[string]any
	reader := protocol.NewSSEReader(bytes.NewReader(raw), 0)
	for {
		event, err := reader.Next()
		if err != nil {
			break
		}
		var msg map[string]any
		if json.Unmarshal([]byte(event.Data), &msg) == nil {
			out = append(out, msg)
		}
	}
	return out
}

type streamedEvent struct {
	msg map[string]any
	err error
	eof bool
}

func streamSSE(resp *http.Response) <-chan streamedEvent {
	events := make(chan streamedEvent, 16)
	go func() {
		defer close(events)
		defer resp.Body.Close()
		reader := protocol.NewSSEReader(resp.Body, 0)
		for {
			event, err := reader.Next()
			if err != nil {
				if err == io.EOF {
					events <- streamedEvent{eof: true}
					return
				}
				events <- streamedEvent{err: err}
				return
			}
			var msg map[string]any
			if json.Unmarshal([]byte(event.Data), &msg) == nil {
				events <- streamedEvent{msg: msg}
			}
		}
	}()
	return events
}

func rpcErrorCode(msg map[string]any) int {
	errObj, ok := msg["error"].(map[string]any)
	if !ok {
		return 0
	}
	code, _ := errObj["code"].(float64)
	return int(code)
}

func TestUpstreamServerInitiatedSampling(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Servers["fs"] = stdioServerConfig(testfixture.ModeLegacy, "")
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "fs")

	withSampling := connectClient(t, url, clientOptions{sampling: true})
	if got := callToolText(t, withSampling, "sample", nil); got != "sampled:sampled-by-client" {
		t.Fatalf("sampling result = %q", got)
	}
	withRoots := connectClient(t, url, clientOptions{roots: true})
	if got := callToolText(t, withRoots, "roots", nil); !strings.HasPrefix(got, "roots:") {
		t.Fatalf("roots result = %q", got)
	}

	withoutSampling := connectClient(t, url, clientOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := withoutSampling.CallTool(ctx, &mcp.CallToolParams{Name: "sample"}); err == nil {
		t.Fatal("sampling without client capability must fail")
	}
}

func TestLegacyRequestTimeout(t *testing.T) {
	timeoutMs := 100
	cfg := config.DefaultConfig()
	server := stdioServerConfig(testfixture.ModeLegacy, "")
	server.RequestTimeoutMs = &timeoutMs
	cfg.Servers["fs"] = server
	harness := newTestHarness(t, cfg)
	session := newRawLegacySession(t, endpointURL(harness.port, "fs"), "2025-11-25")
	start := time.Now()
	messages, status, raw := session.call(41, "tools/call", map[string]any{"name": "sleep", "arguments": map[string]any{"delayMs": 3000}})
	if status != http.StatusOK {
		t.Fatalf("status=%d body=%s", status, raw)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
	if len(messages) == 0 || rpcErrorCode(messages[len(messages)-1]) != protocol.CodeProxyRequestTimeout {
		t.Fatalf("expected REQUEST_TIMEOUT error, got %s", raw)
	}
	if !strings.Contains(string(raw), "REQUEST_TIMEOUT") {
		t.Fatalf("missing proxyCode in %s", raw)
	}
}

func TestLegacyCancellationNotification(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Servers["fs"] = stdioServerConfig(testfixture.ModeLegacy, "")
	harness := newTestHarness(t, cfg)
	session := newRawLegacySession(t, endpointURL(harness.port, "fs"), "2025-11-25")
	resp := session.openRequest(77, "tools/call", map[string]any{"name": "sleep", "arguments": map[string]any{"delayMs": 5000}})
	events := streamSSE(resp)
	waitFor(t, 3*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].InFlight == 1
	}, "request in flight")
	status, _ := session.postRaw(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":77,"reason":"user cancelled"}}`, "")
	if status != http.StatusAccepted {
		t.Fatalf("cancel notification status = %d", status)
	}
	waitFor(t, 3*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].InFlight == 0
	}, "request cancelled upstream")
	select {
	case event := <-events:
		if event.err != nil {
			t.Fatalf("stream error: %v", event.err)
		}
		if !event.eof && event.msg != nil {
			// A cancelled request may close without a final JSON-RPC error.
			if event.msg["error"] != nil && rpcErrorCode(event.msg) == 0 {
				t.Fatalf("unexpected error event: %+v", event.msg)
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not close after cancellation")
	}
	waitFor(t, 2*time.Second, func() bool {
		for _, entry := range harness.engine.Snapshot().Audit["fs"] {
			if entry.Method == "tools/call" && entry.Outcome == telemetry.OutcomeCancelled {
				return true
			}
		}
		return false
	}, "audit records cancelled outcome")
}

func TestLegacyCrashRecoveryFingerprintAndInflightFailure(t *testing.T) {
	versionFile := t.TempDir() + "/version.txt"
	if err := os.WriteFile(versionFile, []byte("1.0.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := stdioServerConfig(testfixture.ModeLegacy, "")
	server.Env[testfixture.EnvVersionFile] = versionFile
	cfg := config.DefaultConfig()
	cfg.Servers["fs"] = server
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "fs")
	session := newRawLegacySession(t, url, "2025-11-25")
	messages, _, raw := session.call(1, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"message": "before"}})
	if len(messages) == 0 || !strings.Contains(string(raw), "echo:before") {
		t.Fatalf("echo before crash: %s", raw)
	}

	// Start an in-flight request then kill the upstream process.
	resp := session.openRequest(2, "tools/call", map[string]any{"name": "sleep", "arguments": map[string]any{"delayMs": 5000}})
	events := streamSSE(resp)
	waitFor(t, 3*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].InFlight == 1
	}, "in-flight before crash")
	snapshot := harness.engine.Snapshot()
	firstPID := *snapshot.Instances[0].PID
	proc, err := os.FindProcess(firstPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Kill(); err != nil {
		t.Fatalf("kill fixture: %v", err)
	}
	// In-flight request fails with a clear proxy error and the process restarts.
	var errorCode int
	deadline := time.After(5 * time.Second)
readLoop:
	for {
		select {
		case event := <-events:
			if event.err != nil {
				break readLoop
			}
			if event.eof {
				break readLoop
			}
			if code := rpcErrorCode(event.msg); code != 0 {
				errorCode = code
			}
		case <-deadline:
			break readLoop
		}
		if errorCode != 0 {
			break readLoop
		}
	}
	if errorCode != protocol.CodeProxyUpstreamUnavailable && errorCode != protocol.CodeProxyProtocolError {
		t.Fatalf("expected upstream failure error, got code %d", errorCode)
	}
	waitFor(t, 5*time.Second, func() bool {
		snap := harness.engine.Snapshot()
		return snap.Instances[0].State == telemetry.StateRunning && snap.Instances[0].PID != nil && *snap.Instances[0].PID != firstPID
	}, "instance restarted with new PID")
	waitFor(t, 3*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].Restarts >= 1
	}, "restart counter incremented")
	// Same capability fingerprint keeps the existing downstream session.
	messages, _, raw = session.call(3, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"message": "after"}})
	if len(messages) == 0 || !strings.Contains(string(raw), "echo:after") {
		t.Fatalf("session should survive fingerprint-equal restart: %s", raw)
	}

	// Change serverInfo version so the capability fingerprint changes on the next restart.
	if err := os.WriteFile(versionFile, []byte("2.0.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	secondPID := *harness.engine.Snapshot().Instances[0].PID
	proc, _ = os.FindProcess(secondPID)
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool {
		snap := harness.engine.Snapshot()
		return snap.Instances[0].State == telemetry.StateRunning && snap.Instances[0].PID != nil && *snap.Instances[0].PID != secondPID
	}, "second restart with new PID")
	waitFor(t, 3*time.Second, func() bool {
		return harness.engine.Snapshot().Instances[0].ActiveSessions == 0
	}, "old sessions invalidated after fingerprint change")
	status, body := session.postRaw(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"echo","arguments":{"message":"stale"}}}`, "")
	if status != http.StatusNotFound {
		t.Fatalf("stale session should return 404 after fingerprint change, got %d body=%s", status, body)
	}
	fresh := newRawLegacySession(t, url, "2025-11-25")
	messages, _, raw = fresh.call(5, "tools/call", map[string]any{"name": "stats"})
	if len(messages) == 0 {
		t.Fatalf("fresh session failed: %s", raw)
	}
	freshInit, _, rawInit := rawLegacyInitialize(t, url, "2025-11-25")
	_ = freshInit
	if !strings.Contains(string(rawInit), `"result"`) {
		t.Fatalf("raw initialize after fingerprint change failed: %s", rawInit)
	}
}
