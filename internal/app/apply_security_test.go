package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/shirou/gopsutil/v4/process"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/testfixture"
)

func noCORSHeaders(headers http.Header) bool {
	for name := range headers {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			return false
		}
	}
	return true
}

func doRequest(t *testing.T, method, url, body string, mutate func(*http.Request)) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if mutate != nil {
		mutate(req)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp
}

func drainClose(resp *http.Response) string {
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return string(raw)
}

func TestSecurityBoundaries(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Servers["srv"] = stdioServerConfig(testfixture.ModeLegacy, "")
	disabled := stdioServerConfig(testfixture.ModeLegacy, "")
	disabled.Disabled = true
	cfg.Servers["disabled"] = disabled
	harness := newTestHarness(t, cfg)
	base := fmt.Sprintf("http://127.0.0.1:%d", harness.port)
	url := endpointURL(harness.port, "srv")

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`
	legacyHeaders := func(req *http.Request) {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
	}

	// Host validation.
	resp := doRequest(t, http.MethodPost, url, initBody, func(req *http.Request) {
		req.Host = fmt.Sprintf("evil.example:%d", harness.port)
		legacyHeaders(req)
	})
	if resp.StatusCode != http.StatusForbidden || !noCORSHeaders(resp.Header) {
		t.Fatalf("bad Host: status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	drainClose(resp)

	// Origin validation.
	for _, origin := range []string{"http://evil.example", fmt.Sprintf("https://127.0.0.1:%d", harness.port), "null"} {
		resp = doRequest(t, http.MethodPost, url, initBody, func(req *http.Request) {
			legacyHeaders(req)
			req.Header.Set("Origin", origin)
		})
		if resp.StatusCode != http.StatusForbidden || !noCORSHeaders(resp.Header) {
			t.Fatalf("bad Origin %q: status=%d", origin, resp.StatusCode)
		}
		drainClose(resp)
	}
	// Allowed Origin is accepted without CORS response headers. Use a request
	// that fails later validation so the upstream instance is not started.
	resp = doRequest(t, http.MethodPost, url, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, func(req *http.Request) {
		legacyHeaders(req)
		req.Header.Set("Origin", fmt.Sprintf("http://localhost:%d", harness.port))
	})
	if resp.StatusCode != http.StatusBadRequest || !noCORSHeaders(resp.Header) {
		t.Fatalf("allowed Origin: status=%d headers=%v body=%s", resp.StatusCode, resp.Header, drainClose(resp))
	}
	drainClose(resp)

	// Unknown paths and routes.
	for _, path := range []string{"/", "/api/config", "/srv/other", "/nope/mcp", "/disabled/mcp", "/bad%20name/mcp"} {
		resp = doRequest(t, http.MethodGet, base+path, "", nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("path %s: status=%d", path, resp.StatusCode)
		}
		drainClose(resp)
	}

	// Method not allowed with Allow header.
	resp = doRequest(t, http.MethodPut, url, "", nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(resp.Header.Get("Allow"), "DELETE") {
		t.Fatalf("PUT: status=%d allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	drainClose(resp)
	resp = doRequest(t, http.MethodPatch, url, "", func(req *http.Request) {
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	})
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
		t.Fatalf("Modern PATCH: status=%d allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	drainClose(resp)

	// Content-Type, Accept, batch, invalid JSON, oversized body, missing/unknown session.
	resp = doRequest(t, http.MethodPost, url, `{}`, func(req *http.Request) {
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Accept", "application/json, text/event-stream")
	})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("content-type: status=%d", resp.StatusCode)
	}
	drainClose(resp)

	resp = doRequest(t, http.MethodPost, url, initBody, func(req *http.Request) {
		req.Header.Set("Content-Type", "application/json")
	})
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Fatalf("missing Accept: status=%d", resp.StatusCode)
	}
	drainClose(resp)

	resp = doRequest(t, http.MethodPost, url, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, legacyHeaders)
	body := drainClose(resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32600") {
		t.Fatalf("batch: status=%d body=%s", resp.StatusCode, body)
	}

	resp = doRequest(t, http.MethodPost, url, `{invalid`, legacyHeaders)
	body = drainClose(resp)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32") {
		t.Fatalf("invalid json: status=%d body=%s", resp.StatusCode, body)
	}

	big := bytes.Repeat([]byte("a"), maxBodyForTest+1)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(big))
	req.ContentLength = int64(len(big))
	legacyHeaders(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: status=%d", resp.StatusCode)
	}
	drainClose(resp)

	resp = doRequest(t, http.MethodPost, url, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, legacyHeaders)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing session: status=%d", resp.StatusCode)
	}
	drainClose(resp)

	resp = doRequest(t, http.MethodPost, url, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, func(req *http.Request) {
		legacyHeaders(req)
		req.Header.Set("Mcp-Session-Id", "does-not-exist")
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session: status=%d", resp.StatusCode)
	}
	drainClose(resp)

	resp = doRequest(t, http.MethodGet, url, "", func(req *http.Request) {
		req.Header.Set("Accept", "text/event-stream")
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET missing session: status=%d", resp.StatusCode)
	}
	drainClose(resp)
	resp = doRequest(t, http.MethodGet, url, "", func(req *http.Request) {
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Mcp-Session-Id", "nope")
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET unknown session: status=%d", resp.StatusCode)
	}
	drainClose(resp)
	resp = doRequest(t, http.MethodDelete, url, "", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("DELETE missing session: status=%d", resp.StatusCode)
	}
	drainClose(resp)

	// None of the rejected requests may have started the upstream instance.
	for _, instance := range harness.engine.Snapshot().Instances {
		if instance.Name == "srv" && instance.State != telemetry.StateStopped {
			t.Fatalf("rejected requests triggered upstream start: %s", instance.State)
		}
	}

	// Version mismatch and GET Accept validation on a real session.
	session := newRawLegacySession(t, url, "2025-11-25")
	resp = doRequest(t, http.MethodPost, url, `{"jsonrpc":"2.0","id":3,"method":"ping"}`, func(req *http.Request) {
		legacyHeaders(req)
		req.Header.Set("Mcp-Session-Id", session.sessionID)
		req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("version mismatch: status=%d", resp.StatusCode)
	}
	drainClose(resp)
	resp = doRequest(t, http.MethodGet, url, "", func(req *http.Request) {
		req.Header.Set("Mcp-Session-Id", session.sessionID)
		req.Header.Set("Accept", "application/json")
	})
	if resp.StatusCode != http.StatusNotAcceptable {
		t.Fatalf("GET bad Accept: status=%d", resp.StatusCode)
	}
	drainClose(resp)
}

const maxBodyForTest = 4 << 20

func TestModernHeaderValidationHTTP(t *testing.T) {
	_, upstreamServer := startHTTPFixture(t, testfixture.ModeModern, modernFixtureOptions(false))
	cfg := config.DefaultConfig()
	cfg.Servers["mod"] = config.ServerConfig{Transport: "http", Protocol: "auto", URL: upstreamServer.URL}
	harness := newTestHarness(t, cfg)
	url := endpointURL(harness.port, "mod")

	post := func(body string, headers map[string]string) (*http.Response, string) {
		resp := doRequest(t, http.MethodPost, url, body, func(req *http.Request) {
			req.Header.Set("Content-Type", "application/json")
			for key, value := range headers {
				req.Header.Set(key, value)
			}
		})
		return resp, drainClose(resp)
	}
	callBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"message":"x"},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	resp, body := post(callBody, map[string]string{"Mcp-Method": "tools/call", "Mcp-Name": "echo"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32020") {
		t.Fatalf("missing protocol header: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = post(callBody, map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Name": "echo"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32020") {
		t.Fatalf("missing Mcp-Method: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = post(callBody, map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32020") {
		t.Fatalf("missing Mcp-Name: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = post(callBody, map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": "wrong"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32020") {
		t.Fatalf("name mismatch: status=%d body=%s", resp.StatusCode, body)
	}
	unsupportedBody := `{"jsonrpc":"2.0","id":2,"method":"ping","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2099-01-01","io.modelcontextprotocol/clientCapabilities":{}}}}`
	resp, body = post(unsupportedBody, map[string]string{"MCP-Protocol-Version": "2099-01-01", "Mcp-Method": "ping"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32022") || !strings.Contains(body, `"supported":["2026-07-28"]`) {
		t.Fatalf("unsupported version: status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = post(`{"jsonrpc":"2.0","id":3,"result":{}}`, map[string]string{"MCP-Protocol-Version": "2026-07-28"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "-32600") {
		t.Fatalf("client response: status=%d body=%s", resp.StatusCode, body)
	}
	// Valid modern request with base64-encoded name.
	encoded := protocol.EncodeHeaderValue("echo")
	resp, body = post(callBody, map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call", "Mcp-Name": encoded})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "echo:x") {
		t.Fatalf("valid modern request failed: status=%d body=%s", resp.StatusCode, body)
	}
}

func TestAuditRedactionLogsAndClear(t *testing.T) {
	server := stdioServerConfig(testfixture.ModeLegacy, "")
	server.Env[testfixture.EnvStderr] = "password=hunter2 ready"
	cfg := config.DefaultConfig()
	cfg.Servers["fs"] = server
	harness := newTestHarness(t, cfg)
	session := connectClient(t, endpointURL(harness.port, "fs"), clientOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "hi", "api_key": "super-secret-key"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		for _, entry := range harness.engine.Snapshot().Audit["fs"] {
			if entry.Method == "tools/call" {
				return true
			}
		}
		return false
	}, "audit entry recorded")
	snapshot := harness.engine.Snapshot()
	for _, entry := range snapshot.Audit["fs"] {
		if strings.Contains(entry.ParamsSummary, "super-secret-key") {
			t.Fatalf("audit leaked secret: %+v", entry)
		}
	}
	if !strings.Contains(snapshot.Audit["fs"][len(snapshot.Audit["fs"])-1].ParamsSummary, "[REDACTED]") {
		t.Fatalf("audit params were not redacted: %+v", snapshot.Audit["fs"])
	}
	foundStderr := false
	for _, entry := range snapshot.Logs["fs"] {
		if strings.Contains(entry.Text, "hunter2") {
			t.Fatalf("log leaked password: %+v", entry)
		}
		if entry.Source == "stderr" && strings.Contains(entry.Text, "ready") {
			foundStderr = true
		}
	}
	if !foundStderr {
		t.Fatalf("stderr log not captured: %+v", snapshot.Logs["fs"])
	}
	if err := harness.engine.ClearLogs("fs"); err != nil {
		t.Fatal(err)
	}
	if err := harness.engine.ClearAudit(""); err != nil {
		t.Fatal(err)
	}
	if len(harness.engine.Snapshot().Logs["fs"]) != 0 || len(harness.engine.Snapshot().Audit["fs"]) != 0 {
		t.Fatal("clear buffers failed")
	}
	harness.engine.SetAuditEnabled(false)
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"message": "no-audit"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if len(harness.engine.Snapshot().Audit["fs"]) != 0 {
		t.Fatal("audit recorded while disabled")
	}
	if harness.engine.Snapshot().Settings.AuditEnabled {
		t.Fatal("settings should report audit disabled")
	}
}

func TestHotApplyConfigLifecycle(t *testing.T) {
	cfg := config.DefaultConfig()
	harness := newTestHarness(t, cfg)
	engine := harness.engine
	endpoint := func(name string) string { return endpointURL(engine.Snapshot().Listen.Port, name) }

	// 1. Add a disabled server.
	candidate := config.CloneConfig(engine.Snapshot().Config)
	candidate.Servers["fs"] = stdioServerConfig(testfixture.ModeLegacy, "")
	srv := candidate.Servers["fs"]
	srv.Disabled = true
	candidate.Servers["fs"] = srv
	result := engine.ApplyConfig(context.Background(), candidate)
	if !result.OK || !result.Applied {
		t.Fatalf("add disabled server failed: %+v", result)
	}
	snapshot := engine.Snapshot()
	if len(snapshot.Instances) != 1 || snapshot.Instances[0].State != telemetry.StateDisabled {
		t.Fatalf("expected disabled instance: %+v", snapshot.Instances)
	}
	resp := doRequest(t, http.MethodPost, endpoint("fs"), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, func(req *http.Request) {
		req.Header.Set("Accept", "application/json, text/event-stream")
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled route should 404, got %d", resp.StatusCode)
	}
	drainClose(resp)

	// 2. Enable it: remains stopped until first request (lazy start).
	candidate = config.CloneConfig(engine.Snapshot().Config)
	srv = candidate.Servers["fs"]
	srv.Disabled = false
	candidate.Servers["fs"] = srv
	if result = engine.ApplyConfig(context.Background(), candidate); !result.OK {
		t.Fatalf("enable server failed: %+v", result)
	}
	if state := engine.Snapshot().Instances[0].State; state != telemetry.StateStopped {
		t.Fatalf("enabled server should be lazy stopped, got %s", state)
	}
	session := newRawLegacySession(t, endpoint("fs"), "2025-11-25")
	if state := engine.Snapshot().Instances[0].State; state != telemetry.StateRunning {
		t.Fatalf("lazy start failed: %s", state)
	}
	firstPID := *engine.Snapshot().Instances[0].PID

	// 3. Invalid config leaves file, listener and process untouched.
	fileBefore, _ := os.ReadFile(harness.path)
	invalid := config.CloneConfig(engine.Snapshot().Config)
	badServer := invalid.Servers["fs"]
	badServer.Headers = map[string]string{"Host": "evil"}
	badServer.URL = "http://example.com"
	badServer.Transport = "http"
	invalid.Servers["fs"] = badServer
	result = engine.ApplyConfig(context.Background(), invalid)
	if result.OK || result.Applied || len(result.Errors) == 0 {
		t.Fatalf("invalid config accepted: %+v", result)
	}
	fileAfter, _ := os.ReadFile(harness.path)
	if !bytes.Equal(fileBefore, fileAfter) {
		t.Fatal("invalid config modified the file")
	}
	if *engine.Snapshot().Instances[0].PID != firstPID {
		t.Fatal("invalid config restarted the process")
	}

	// 4. Port pre-bind failure leaves everything unchanged.
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	occupied := blocker.Addr().(*net.TCPAddr).Port
	candidate = config.CloneConfig(engine.Snapshot().Config)
	candidate.Listen.Port = occupied
	result = engine.ApplyConfig(context.Background(), candidate)
	_ = blocker.Close()
	if result.OK || len(result.Errors) == 0 || result.Errors[0].Code != "port_unavailable" {
		t.Fatalf("port conflict not rejected: %+v", result)
	}
	if engine.Snapshot().Listen.Port != harness.port || *engine.Snapshot().Instances[0].PID != firstPID {
		t.Fatal("port conflict changed runtime state")
	}
	// Old port still serves.
	messages, _, raw := session.call(9, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"message": "still"}})
	if len(messages) == 0 || !strings.Contains(string(raw), "echo:still") {
		t.Fatalf("old listener broken after rejected port change: %s", raw)
	}

	// 5. Modify a running server: restart with new env.
	candidate = config.CloneConfig(engine.Snapshot().Config)
	srv = candidate.Servers["fs"]
	srv.Env = map[string]string{}
	for key, value := range engine.Snapshot().Config.Servers["fs"].Env {
		srv.Env[key] = value
	}
	srv.Env[testfixture.EnvStderr] = "config-changed-stderr"
	candidate.Servers["fs"] = srv
	if result = engine.ApplyConfig(context.Background(), candidate); !result.OK {
		t.Fatalf("modify running server failed: %+v", result)
	}
	waitFor(t, 5*time.Second, func() bool {
		snap := engine.Snapshot()
		return snap.Instances[0].State == telemetry.StateRunning && snap.Instances[0].PID != nil && *snap.Instances[0].PID != firstPID
	}, "modified running server restarted")
	waitFor(t, 3*time.Second, func() bool {
		for _, entry := range engine.Snapshot().Logs["fs"] {
			if strings.Contains(entry.Text, "config-changed-stderr") {
				return true
			}
		}
		return false
	}, "new config applied to restarted process")
	secondPID := *engine.Snapshot().Instances[0].PID

	// 6. Port change keeps the upstream instance but invalidates downstream sessions.
	oldPort := engine.Snapshot().Listen.Port
	newPort := freePort(t)
	candidate = config.CloneConfig(engine.Snapshot().Config)
	candidate.Listen.Port = newPort
	if result = engine.ApplyConfig(context.Background(), candidate); !result.OK {
		t.Fatalf("port change failed: %+v", result)
	}
	if engine.Snapshot().Listen.Port != newPort || *engine.Snapshot().Instances[0].PID != secondPID {
		t.Fatalf("port change altered upstream or port: %+v", engine.Snapshot().Instances)
	}
	oldClient := &http.Client{Timeout: 500 * time.Millisecond}
	oldResp, oldErr := oldClient.Get(fmt.Sprintf("http://127.0.0.1:%d/fs/mcp", oldPort))
	if oldErr == nil {
		_ = oldResp.Body.Close()
		t.Fatal("old listener should be closed")
	}
	// Old session ID is invalid on the new listener.
	req, _ := http.NewRequest(http.MethodPost, endpoint("fs"), strings.NewReader(`{"jsonrpc":"2.0","id":10,"method":"ping"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", session.sessionID)
	req.Header.Set("MCP-Protocol-Version", session.version)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("old session should be invalid after port change: %d", resp.StatusCode)
	}
	drainClose(resp)
	newSession := newRawLegacySession(t, endpoint("fs"), "2025-11-25")
	if _, _, raw = newSession.call(11, "tools/call", map[string]any{"name": "echo", "arguments": map[string]any{"message": "new-port"}}); !strings.Contains(string(raw), "echo:new-port") {
		t.Fatalf("new port failed: %s", raw)
	}

	// 7. Disable running server stops it and removes route.
	candidate = config.CloneConfig(engine.Snapshot().Config)
	srv = candidate.Servers["fs"]
	srv.Disabled = true
	candidate.Servers["fs"] = srv
	if result = engine.ApplyConfig(context.Background(), candidate); !result.OK {
		t.Fatalf("disable failed: %+v", result)
	}
	snapshot = engine.Snapshot()
	if snapshot.Instances[0].State != telemetry.StateDisabled {
		t.Fatalf("disabled state = %s", snapshot.Instances[0].State)
	}
	waitFor(t, 5*time.Second, func() bool {
		exists, _ := process.PidExistsWithContext(context.Background(), int32(secondPID))
		return !exists
	}, "disabled process terminated")
	resp = doRequest(t, http.MethodPost, endpoint("fs"), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, func(req *http.Request) {
		req.Header.Set("Accept", "application/json, text/event-stream")
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled route should 404: %d", resp.StatusCode)
	}
	drainClose(resp)

	// 8. Delete server removes it from snapshot and file.
	removed := config.CloneConfig(engine.Snapshot().Config)
	delete(removed.Servers, "fs")
	if result = engine.ApplyConfig(context.Background(), removed); !result.OK {
		t.Fatalf("delete failed: %+v", result)
	}
	if len(engine.Snapshot().Instances) != 0 {
		t.Fatalf("instance remained after delete: %+v", engine.Snapshot().Instances)
	}
	fileData, _ := os.ReadFile(harness.path)
	if strings.Contains(string(fileData), `"fs"`) {
		t.Fatalf("deleted server still on disk: %s", fileData)
	}
	// config:applied events were emitted.
	applied := 0
	for _, event := range harness.emitter.snapshot() {
		if event.name == telemetry.EventConfigApplied {
			applied++
		}
	}
	if applied != 6 {
		t.Fatalf("expected 6 config:applied events, got %d", applied)
	}
}
