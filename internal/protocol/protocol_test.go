package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestParseMessageKindsAndPreservation(t *testing.T) {
	reqRaw := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echo","_meta":{"progressToken":"p1"},"extra":true},"extension":{"x":1}}`)
	msg, err := ParseMessage(reqRaw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if msg.Kind != KindRequest || msg.Method != "tools/call" || msg.IDKey() != "7" {
		t.Fatalf("unexpected message: %+v", msg)
	}
	token, ok := msg.GetProgressToken()
	if !ok || string(token) != `"p1"` {
		t.Fatalf("progress token = %s ok=%v", token, ok)
	}
	out, err := msg.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"extension":{"x":1}`) {
		t.Fatalf("unknown fields lost: %s", out)
	}

	notif, err := ParseMessage([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"7"}}`))
	if err != nil || notif.Kind != KindNotification || notif.HasID {
		t.Fatalf("notification parse: %+v %v", notif, err)
	}

	resp, err := ParseMessage([]byte(`{"jsonrpc":"2.0","id":"a","result":{"content":[]}}`))
	if err != nil || resp.Kind != KindResponse || resp.IDKey() != `"a"` {
		t.Fatalf("response parse: %+v %v", resp, err)
	}

	errResp, err := ParseMessage([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32051,"message":"bad","data":{"proxyCode":"X","nested":[1,2]}}}`))
	if err != nil || errResp.Error == nil || errResp.Error.Code != -32051 {
		t.Fatalf("error response parse: %+v %v", errResp, err)
	}
	if !strings.Contains(string(errResp.Error.Data), `"nested":[1,2]`) {
		t.Fatalf("error data lost: %s", errResp.Error.Data)
	}
}

func TestParseMessageRejectsInvalid(t *testing.T) {
	cases := [][]byte{
		[]byte(`[]`),
		[]byte(`[{"jsonrpc":"2.0","id":1,"method":"x"}]`),
		[]byte(`{"id":1,"method":"x"}`),
		[]byte(`{"jsonrpc":"1.0","id":1,"method":"x"}`),
		[]byte(`{"jsonrpc":"2.0","id":{},"method":"x"}`),
		[]byte(`{"jsonrpc":"2.0","id":1}`),
		[]byte(`{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":1,"message":"x"}}`),
		[]byte(`{"jsonrpc":"2.0","id":1,"error":{"message":"x"}}`),
		[]byte(`not json`),
	}
	for _, raw := range cases {
		if _, err := ParseMessage(raw); err == nil {
			t.Fatalf("expected error for %s", raw)
		}
	}
}

func TestVersionNegotiation(t *testing.T) {
	if NegotiateLegacyVersion("2025-06-18") != "2025-06-18" {
		t.Fatal("supported legacy version should be echoed")
	}
	if NegotiateLegacyVersion("2024-11-05") != VersionLegacyLatest {
		t.Fatal("unknown version should negotiate to latest legacy")
	}
	if NegotiateLegacyVersion("") != VersionLegacyLatest {
		t.Fatal("empty version should negotiate to latest legacy")
	}
	if IsSupportedLegacy("2024-11-05") {
		t.Fatal("2024-11-05 must not be supported")
	}
	if era, ok := EraForVersion(VersionModern); !ok || era != EraModern {
		t.Fatal("modern era classification failed")
	}
	if !IsModernOrNewer("2099-01-01") || IsModernOrNewer("2025-11-25") {
		t.Fatal("modern version ordering failed")
	}
}

func TestProxyErrorSerialization(t *testing.T) {
	err := ErrUpstreamUnavailable("fs", nil)
	resp := err.Response(json.RawMessage("12"))
	if resp.Error == nil || resp.Error.Code != CodeProxyUpstreamUnavailable {
		t.Fatalf("unexpected response: %+v", resp.Error)
	}
	var data ProxyErrorData
	if jsonErr := json.Unmarshal(resp.Error.Data, &data); jsonErr != nil {
		t.Fatal(jsonErr)
	}
	if data.ProxyCode != ProxyCodeUpstreamUnavailable || data.Server != "fs" {
		t.Fatalf("unexpected data: %+v", data)
	}
	mismatch := ErrProtocolMismatch("fs", "mismatch", []string{VersionModern}, "2025-11-25")
	var md ProxyErrorData
	_ = json.Unmarshal(mismatch.RPCError().Data, &md)
	if len(md.Supported) != 1 || md.Supported[0] != VersionModern || md.Requested != "2025-11-25" {
		t.Fatalf("unexpected mismatch data: %+v", md)
	}
	unsupported := NewUnsupportedVersionError("2099-01-01")
	var ud UnsupportedProtocolVersionData
	_ = json.Unmarshal(unsupported.Data, &ud)
	if unsupported.Code != CodeUnsupportedProtocolVersion || len(ud.Supported) != 1 || ud.Requested != "2099-01-01" {
		t.Fatalf("unexpected unsupported error: %+v %+v", unsupported, ud)
	}
}

func modernRequest(t *testing.T, method string, params string) *Message {
	t.Helper()
	if params == "" {
		params = `{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`
	}
	msg, err := ParseMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestValidateModernRequest(t *testing.T) {
	call := modernRequest(t, "tools/call", `{"name":"echo","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`)
	headers := http.Header{}
	headers.Set(HeaderProtocolVersion, VersionModern)
	headers.Set(HeaderMethod, "tools/call")
	headers.Set(HeaderName, "echo")
	if reqErr := ValidateModernRequest(headers, call); reqErr != nil {
		t.Fatalf("valid request rejected: %+v", reqErr)
	}

	missingHeader := http.Header{}
	missingHeader.Set(HeaderMethod, "tools/call")
	missingHeader.Set(HeaderName, "echo")
	if reqErr := ValidateModernRequest(missingHeader, call); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("missing protocol header: %+v", reqErr)
	}

	missingMeta := modernRequest(t, "tools/call", `{"name":"echo"}`)
	headersNoMeta := http.Header{}
	headersNoMeta.Set(HeaderProtocolVersion, VersionModern)
	headersNoMeta.Set(HeaderMethod, "tools/call")
	headersNoMeta.Set(HeaderName, "echo")
	if reqErr := ValidateModernRequest(headersNoMeta, missingMeta); reqErr == nil || reqErr.Code != CodeInvalidParams {
		t.Fatalf("missing meta version: %+v", reqErr)
	}

	mismatch := http.Header{}
	mismatch.Set(HeaderProtocolVersion, "2026-08-01")
	mismatch.Set(HeaderMethod, "tools/call")
	mismatch.Set(HeaderName, "echo")
	if reqErr := ValidateModernRequest(mismatch, call); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("mismatched protocol header: %+v", reqErr)
	}

	unsupportedMsg := modernRequest(t, "tools/call", `{"name":"echo","_meta":{"io.modelcontextprotocol/protocolVersion":"2099-01-01"}}`)
	unsupportedHeaders := http.Header{}
	unsupportedHeaders.Set(HeaderProtocolVersion, "2099-01-01")
	unsupportedHeaders.Set(HeaderMethod, "tools/call")
	unsupportedHeaders.Set(HeaderName, "echo")
	reqErr := ValidateModernRequest(unsupportedHeaders, unsupportedMsg)
	if reqErr == nil || reqErr.Code != CodeUnsupportedProtocolVersion {
		t.Fatalf("unsupported version: %+v", reqErr)
	}
	var data UnsupportedProtocolVersionData
	_ = json.Unmarshal(reqErr.Data, &data)
	if len(data.Supported) != 1 || data.Supported[0] != VersionModern || data.Requested != "2099-01-01" {
		t.Fatalf("unsupported version data: %+v", data)
	}

	noMethod := http.Header{}
	noMethod.Set(HeaderProtocolVersion, VersionModern)
	noMethod.Set(HeaderName, "echo")
	if reqErr := ValidateModernRequest(noMethod, call); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("missing Mcp-Method: %+v", reqErr)
	}

	badMethod := http.Header{}
	badMethod.Set(HeaderProtocolVersion, VersionModern)
	badMethod.Set(HeaderMethod, "tools/list")
	badMethod.Set(HeaderName, "echo")
	if reqErr := ValidateModernRequest(badMethod, call); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("mismatched Mcp-Method: %+v", reqErr)
	}

	noName := http.Header{}
	noName.Set(HeaderProtocolVersion, VersionModern)
	noName.Set(HeaderMethod, "tools/call")
	if reqErr := ValidateModernRequest(noName, call); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("missing Mcp-Name: %+v", reqErr)
	}

	wrongName := http.Header{}
	wrongName.Set(HeaderProtocolVersion, VersionModern)
	wrongName.Set(HeaderMethod, "tools/call")
	wrongName.Set(HeaderName, "other")
	if reqErr := ValidateModernRequest(wrongName, call); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("mismatched Mcp-Name: %+v", reqErr)
	}
}

func TestValidateModernRequestBase64Name(t *testing.T) {
	name := "工具/测试"
	encoded := base64.StdEncoding.EncodeToString([]byte(name))
	msg := modernRequest(t, "resources/read", `{"uri":"`+name+`","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`)
	headers := http.Header{}
	headers.Set(HeaderProtocolVersion, VersionModern)
	headers.Set(HeaderMethod, "resources/read")
	headers.Set(HeaderName, "=?base64?"+encoded+"?=")
	if reqErr := ValidateModernRequest(headers, msg); reqErr != nil {
		t.Fatalf("base64 name rejected: %+v", reqErr)
	}
	if EncodeHeaderValue(name) != "=?base64?"+encoded+"?=" {
		t.Fatalf("encode mismatch: %s", EncodeHeaderValue(name))
	}
	if decoded, ok := DecodeHeaderValue("=?base64?%%%?="); ok || decoded != "" {
		t.Fatal("invalid base64 sentinel should fail")
	}
	headers.Set(HeaderName, "=?base64?%%%?=")
	if reqErr := ValidateModernRequest(headers, msg); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("invalid base64 should reject: %+v", reqErr)
	}
}

func TestValidateModernNotification(t *testing.T) {
	notif, err := ParseMessage([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if reqErr := ValidateModernRequest(http.Header{}, notif); reqErr != nil {
		t.Fatalf("notification without headers should pass: %+v", reqErr)
	}
	headers := http.Header{}
	headers.Set(HeaderProtocolVersion, VersionModern)
	headers.Set(HeaderMethod, "notifications/cancelled")
	if reqErr := ValidateModernRequest(headers, notif); reqErr != nil {
		t.Fatalf("valid notification rejected: %+v", reqErr)
	}
	headers.Set(HeaderMethod, "other/method")
	if reqErr := ValidateModernRequest(headers, notif); reqErr == nil || reqErr.Code != CodeHeaderMismatch {
		t.Fatalf("notification method mismatch: %+v", reqErr)
	}
}

func TestInitCacheFingerprintAndRewrite(t *testing.T) {
	resultA := json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{"listChanged":true},"logging":{}},"serverInfo":{"name":"srv","version":"1"},"instructions":"hi","extra":{"b":2,"a":1}}`)
	resultB := json.RawMessage(`{"extra":{"a":1,"b":2},"instructions":"hi","serverInfo":{"version":"1","name":"srv"},"capabilities":{"logging":{},"tools":{"listChanged":true}},"protocolVersion":"2025-11-25"}`)
	cacheA, err := BuildInitCache(resultA, VersionLegacyLatest)
	if err != nil {
		t.Fatal(err)
	}
	cacheB, err := BuildInitCache(resultB, VersionLegacyLatest)
	if err != nil {
		t.Fatal(err)
	}
	if cacheA.Fingerprint != cacheB.Fingerprint {
		t.Fatal("fingerprint should be stable across key order and whitespace")
	}
	changed, err := BuildInitCache([]byte(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{"listChanged":false}},"serverInfo":{"name":"srv","version":"1"},"instructions":"hi"}`), VersionLegacyLatest)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Fingerprint == cacheA.Fingerprint {
		t.Fatal("fingerprint should change when capabilities change")
	}
	if !cacheA.HasCapability("logging") || cacheA.HasCapability("prompts") {
		t.Fatal("capability detection failed")
	}

	response, err := RewriteInitializeResponse(cacheA, json.RawMessage(`"down-1"`), "2025-03-26")
	if err != nil {
		t.Fatal(err)
	}
	if response.IDKey() != `"down-1"` {
		t.Fatalf("response id = %s", response.ID)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if string(result["protocolVersion"]) != `"2025-03-26"` {
		t.Fatalf("negotiated protocolVersion = %s", result["protocolVersion"])
	}
	if !strings.Contains(string(result["instructions"]), "hi") || !strings.Contains(string(result["extra"]), `"a":1`) {
		t.Fatalf("cached fields lost: %s", response.Result)
	}
	fallback, _ := RewriteInitializeResponse(cacheA, json.RawMessage("1"), "2024-11-05")
	var fb map[string]json.RawMessage
	_ = json.Unmarshal(fallback.Result, &fb)
	if string(fb["protocolVersion"]) != `"2025-11-25"` {
		t.Fatalf("fallback negotiated version = %s", fb["protocolVersion"])
	}
	if _, err := BuildInitCache([]byte(`{"protocolVersion":"2024-11-05"}`), VersionLegacyLatest); err == nil {
		t.Fatal("2024-11-05 init cache must be rejected")
	}
}

func TestLegacyInitializeParamsFixedCapabilities(t *testing.T) {
	params := BuildLegacyInitializeParams("2025-11-25", "9.9.9")
	var decoded map[string]any
	if err := json.Unmarshal(params, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["protocolVersion"] != "2025-11-25" {
		t.Fatalf("protocolVersion: %v", decoded["protocolVersion"])
	}
	info := decoded["clientInfo"].(map[string]any)
	if info["name"] != "MCPProxy" || info["version"] != "9.9.9" {
		t.Fatalf("clientInfo: %v", info)
	}
	caps := decoded["capabilities"].(map[string]any)
	roots := caps["roots"].(map[string]any)
	if roots["listChanged"] != false {
		t.Fatalf("roots listChanged: %v", roots)
	}
	if _, ok := caps["sampling"]; !ok {
		t.Fatal("sampling capability missing")
	}
	if _, ok := caps["elicitation"]; !ok {
		t.Fatal("elicitation capability missing")
	}
}

func TestDiscoverResult(t *testing.T) {
	discover, err := ParseDiscoverResult([]byte(`{"supportedVersions":["2026-07-28","2025-11-25"],"capabilities":{"tools":{}},"instructions":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !discover.SupportsModern() || !discover.SupportsVersion("2025-11-25") || discover.SupportsVersion("2025-03-26") {
		t.Fatal("discover version checks failed")
	}
	if _, err := ParseDiscoverResult([]byte(`{"capabilities":{}}`)); err == nil {
		t.Fatal("missing supportedVersions should error")
	}
}

func TestPendingTableMapping(t *testing.T) {
	table := NewPendingTable()
	downstream := NewRequest(json.RawMessage(`"req-1"`), "tools/call", json.RawMessage(`{"name":"echo","_meta":{"progressToken":"tok-original"}}`))
	pending, upstreamMsg, err := table.Allocate("sess1", PendingForward, "opaque", downstream)
	if err != nil {
		t.Fatal(err)
	}
	if pending.UpstreamID != 1 || pending.UpstreamProgressToken == "" {
		t.Fatalf("pending: %+v", pending)
	}
	if string(upstreamMsg.ID) != "1" {
		t.Fatalf("upstream id = %s", upstreamMsg.ID)
	}
	upToken, ok := upstreamMsg.GetProgressToken()
	if !ok || string(upToken) != `"`+pending.UpstreamProgressToken+`"` {
		t.Fatalf("upstream progress token = %s", upToken)
	}
	if found, ok := table.LookupByProgress(pending.UpstreamProgressToken); !ok || found.UpstreamID != 1 {
		t.Fatal("progress lookup failed")
	}
	if found, ok := table.LookupByDownstream("sess1", json.RawMessage(`"req-1"`)); !ok || found.UpstreamID != 1 {
		t.Fatal("downstream lookup failed")
	}
	if _, ok := table.LookupByDownstream("sess2", json.RawMessage(`"req-1"`)); ok {
		t.Fatal("downstream lookup must be scoped by session")
	}
	if single, ok := table.ExclusiveForward(); !ok || single.SessionID != "sess1" {
		t.Fatal("exclusive forward failed")
	}
	// A second forwarded request breaks exclusivity; internal requests are ignored.
	second, _, err := table.Allocate("sess1", PendingForward, nil, NewRequest(json.RawMessage("2"), "tools/list", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := table.ExclusiveForward(); ok {
		t.Fatal("two in-flight requests must not be exclusive")
	}
	if _, _, err := table.Allocate("", PendingInternal, nil, NewRequest(json.RawMessage("9"), "ping", nil)); err != nil {
		t.Fatal(err)
	}
	statusResp, err := ParseMessage([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	restored := RestoreResponse(*pending, statusResp)
	if restored.IDKey() != `"req-1"` || !strings.Contains(string(restored.Result), `"ok":true`) {
		t.Fatalf("restored response: %s", restored.Result)
	}
	progress, _ := ParseMessage([]byte(`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"` + pending.UpstreamProgressToken + `","progress":1}}`))
	restoredProgress, err := RestoreProgressNotification(*pending, progress)
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]json.RawMessage
	_ = json.Unmarshal(restoredProgress.Params, &params)
	if string(params["progressToken"]) != `"tok-original"` {
		t.Fatalf("progress token not restored: %s", restoredProgress.Params)
	}
	if _, ok := table.Finish(second.UpstreamID); !ok {
		t.Fatal("finish failed")
	}
	removed := table.RemoveSession("sess1")
	if len(removed) != 1 || removed[0].UpstreamID != 1 {
		t.Fatalf("remove session: %+v", removed)
	}
	if _, ok := table.LookupByProgress(pending.UpstreamProgressToken); ok {
		t.Fatal("progress mapping leaked after session removal")
	}
	if table.Count() != 1 {
		t.Fatalf("internal pending should remain, count=%d", table.Count())
	}
}

func TestSubscriptionIndex(t *testing.T) {
	index := NewSubscriptionIndex()
	added, need := index.BeginSubscribe("s1", "file:///a")
	if !added || !need {
		t.Fatal("first subscribe should need upstream")
	}
	added, need = index.BeginSubscribe("s2", "file:///a")
	if !added || need {
		t.Fatal("second subscribe should not need upstream")
	}
	added, need = index.BeginSubscribe("s2", "file:///a")
	if added || need {
		t.Fatal("duplicate subscribe should be local no-op")
	}
	if got := index.SessionsForURI("file:///a"); len(got) != 2 || got[0] != "s1" {
		t.Fatalf("sessions = %v", got)
	}
	removed, need := index.BeginUnsubscribe("s1", "file:///a")
	if !removed || need {
		t.Fatal("unsubscribe with remaining subscriber should not need upstream")
	}
	index.RollbackUnsubscribe("s1", "file:///a")
	if !index.IsSubscribed("s1", "file:///a") {
		t.Fatal("rollback unsubscribe failed")
	}
	if emptied := index.RemoveSession("s2"); len(emptied) != 0 {
		t.Fatalf("removing s2 while s1 remains should not empty uri: %v", emptied)
	}
	emptied := index.RemoveSession("s1")
	if len(emptied) != 1 || emptied[0] != "file:///a" {
		t.Fatalf("remove session emptied = %v", emptied)
	}
	if index.HasSubscribers("file:///a") {
		t.Fatal("uri should have no subscribers after double removal")
	}
	index.BeginSubscribe("s3", "file:///b")
	index.RollbackSubscribe("s3", "file:///b")
	if index.IsSubscribed("s3", "file:///b") || index.HasSubscribers("file:///b") {
		t.Fatal("rollback subscribe failed")
	}
}

func TestLogLevelIndex(t *testing.T) {
	index := NewLogLevelIndex()
	aggregate, changed := index.PreviewSetLevel("s1", "warning")
	if aggregate != "warning" || !changed {
		t.Fatalf("preview: %q changed=%v", aggregate, changed)
	}
	index.CommitSetLevel("s1", "warning")
	if index.AggregateLevel() != "warning" || index.SyncedLevel() != "warning" {
		t.Fatalf("aggregate=%q synced=%q", index.AggregateLevel(), index.SyncedLevel())
	}
	aggregate, changed = index.PreviewSetLevel("s2", "error")
	if aggregate != "warning" || changed {
		t.Fatalf("stricter second session should keep warning: %q changed=%v", aggregate, changed)
	}
	index.CommitSetLevel("s2", "error")
	aggregate, changed = index.PreviewSetLevel("s1", "debug")
	if aggregate != "debug" || !changed {
		t.Fatalf("more verbose should change aggregate: %q changed=%v", aggregate, changed)
	}
	if !index.ShouldDeliver("s1", "warning") || index.ShouldDeliver("s2", "warning") || !index.ShouldDeliver("s2", "critical") {
		t.Fatal("per-session filtering failed")
	}
	if !index.ShouldDeliver("unknown", "debug") {
		t.Fatal("unset sessions should receive everything")
	}
	// Failed setLevel must not commit: state stays at previous level.
	index.RemoveSession("s2")
	if index.AggregateLevel() != "warning" {
		t.Fatalf("aggregate after removal = %q", index.AggregateLevel())
	}
	index.SetSyncedLevel("debug")
	if index.SyncedLevel() != "debug" {
		t.Fatal("set synced failed")
	}
	if IsValidLogLevel("bogus") || !IsValidLogLevel("emergency") {
		t.Fatal("log level validation failed")
	}
}

func TestSSERoundTrip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSSEEvent(&buf, "message", []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(&buf, ": comment\n\nevent: message\ndata: line1\ndata: line2\nid: 9\n\n"); err != nil {
		t.Fatal(err)
	}
	reader := NewSSEReader(&buf, 0)
	event, err := reader.Next()
	if err != nil || event.Data != `{"a":1}` || event.Event != "message" {
		t.Fatalf("first event: %+v %v", event, err)
	}
	event, err = reader.Next()
	if err != nil || event.Data != "line1\nline2" || event.ID != "9" {
		t.Fatalf("second event: %+v %v", event, err)
	}
	if _, err := reader.Next(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
	small := NewSSEReader(strings.NewReader("data: 1234567890\n\n"), 4)
	if _, err := small.Next(); err != ErrSSELineTooLong {
		t.Fatalf("expected line too long, got %v", err)
	}
}

func TestForwardableMCPHeaders(t *testing.T) {
	headers := http.Header{}
	headers.Set(HeaderProtocolVersion, VersionModern)
	headers.Set(HeaderMethod, "tools/call")
	headers.Set(HeaderName, "echo")
	headers.Set(HeaderSessionID, "secret-session")
	headers.Set("Mcp-Param-Region", "eu")
	headers.Set("X-Other", "no")
	out := ForwardableMCPHeaders(headers)
	if out.Get(HeaderSessionID) != "" || out.Get("X-Other") != "" || out.Get("Mcp-Param-Region") != "eu" {
		t.Fatalf("unexpected forwarded headers: %v", out)
	}
	msg := modernRequest(t, "tools/call", `{"name":"echo","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`)
	built := BuildModernStandardHeaders(out, msg)
	if built.Get(HeaderMethod) != "tools/call" || built.Get(HeaderName) != "echo" || built.Get(HeaderProtocolVersion) != VersionModern {
		t.Fatalf("built headers: %v", built)
	}
}
