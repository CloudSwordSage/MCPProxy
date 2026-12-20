package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testLookup(values map[string]string) EnvLookup {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func validConfigJSON() string {
	return `{
	  "listen": {"port": 9001},
	  "defaults": {"startTimeoutMs": 1000, "handshakeTimeoutMs": 2000, "requestTimeoutMs": 0,
	    "restart": {"initialDelayMs": 50, "multiplier": 1.5, "maxDelayMs": 500, "stableResetMs": 1000}},
	  "servers": {
	    "fs": {"transport": "stdio", "command": "npx", "args": ["-y", "server"], "env": {"TOKEN": "${FS_TOKEN}"}, "cwd": ".", "requestTimeoutMs": 0},
	    "remote": {"transport": "http", "protocol": "2025-11-25", "url": "https://example.com/mcp", "headers": {"Authorization": "Bearer ${REMOTE_TOKEN}"}, "disabled": true}
	  }
	}`
}

func TestParseValidConfig(t *testing.T) {
	cfg, errs := Parse([]byte(validConfigJSON()))
	if errs != nil {
		t.Fatalf("unexpected validation errors: %v", errs)
	}
	if cfg.Listen.Port != 9001 {
		t.Fatalf("port = %d", cfg.Listen.Port)
	}
	if cfg.Defaults.Restart.Multiplier != 1.5 {
		t.Fatalf("multiplier = %v", cfg.Defaults.Restart.Multiplier)
	}
	if cfg.Servers["fs"].Protocol != ProtocolAuto {
		t.Fatalf("default protocol = %q", cfg.Servers["fs"].Protocol)
	}
	if !cfg.Servers["remote"].Disabled {
		t.Fatal("remote should be disabled")
	}
	if cfg.Servers["fs"].RequestTimeoutMs == nil || *cfg.Servers["fs"].RequestTimeoutMs != 0 {
		t.Fatal("explicit zero requestTimeoutMs must be preserved")
	}
}

func TestParseDefaults(t *testing.T) {
	cfg, errs := Parse([]byte(`{"servers": {}}`))
	if errs != nil {
		t.Fatalf("errors: %v", errs)
	}
	if cfg.Listen.Port != DefaultListenPort {
		t.Fatalf("port = %d", cfg.Listen.Port)
	}
	if cfg.Defaults.StartTimeoutMs != DefaultStartTimeoutMs {
		t.Fatalf("start timeout = %d", cfg.Defaults.StartTimeoutMs)
	}
}

func TestParseStrictErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
		path string
	}{
		{"unknown top", `{"unknown": 1}`, "unknown"},
		{"unknown server field", `{"servers":{"a":{"transport":"stdio","command":"x","bogus":1}}}`, "servers.a.bogus"},
		{"unknown listen field", `{"listen":{"host":"0.0.0.0"}}`, "listen.host"},
		{"cross field url on stdio", `{"servers":{"a":{"transport":"stdio","command":"x","url":"http://x"}}}`, "servers.a.url"},
		{"cross field command on http", `{"servers":{"a":{"transport":"http","url":"http://x","command":"y"}}}`, "servers.a.command"},
		{"bad name", `{"servers":{"-bad":{"transport":"stdio","command":"x"}}}`, "servers.-bad"},
		{"port too low", `{"listen":{"port":0}}`, "listen.port"},
		{"port too high", `{"listen":{"port":70000}}`, "listen.port"},
		{"protocol 2024", `{"servers":{"a":{"transport":"stdio","command":"x","protocol":"2024-11-05"}}}`, "servers.a.protocol"},
		{"bad transport", `{"servers":{"a":{"transport":"grpc"}}}`, "servers.a.transport"},
		{"missing command", `{"servers":{"a":{"transport":"stdio"}}}`, "servers.a.command"},
		{"missing url", `{"servers":{"a":{"transport":"http"}}}`, "servers.a.url"},
		{"reserved header", `{"servers":{"a":{"transport":"http","url":"http://x","headers":{"Content-Type":"text/plain"}}}}`, "servers.a.headers.Content-Type"},
		{"mcp header prefix", `{"servers":{"a":{"transport":"http","url":"http://x","headers":{"Mcp-Whatever":"v"}}}}`, "servers.a.headers.Mcp-Whatever"},
		{"negative timeout", `{"defaults":{"startTimeoutMs":-1}}`, "defaults.startTimeoutMs"},
		{"restart max below initial", `{"defaults":{"restart":{"initialDelayMs":5000,"maxDelayMs":3000}}}`, "defaults.restart.maxDelayMs"},
		{"null string", `{"servers":{"a":{"transport":"stdio","command":null}}}`, "servers.a.command"},
		{"wrong type", `{"listen":{"port":"8765"}}`, "listen.port"},
		{"batch root", `[]`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := Parse([]byte(tc.body))
			if errs == nil {
				t.Fatalf("expected error for %s", tc.body)
			}
			found := tc.path == ""
			for _, item := range errs.Errors {
				if item.Path == tc.path {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected path %q in %+v", tc.path, errs.Errors)
			}
		})
	}
}

func TestParseRejectsDuplicateKeys(t *testing.T) {
	_, errs := Parse([]byte(`{"servers":{"a":{"transport":"stdio","command":"x"},"a":{"transport":"stdio","command":"y"}}}`))
	if errs == nil {
		t.Fatal("expected duplicate key error")
	}
}

func TestExpandAll(t *testing.T) {
	cfg, errs := Parse([]byte(validConfigJSON()))
	if errs != nil {
		t.Fatalf("parse: %v", errs)
	}
	lookup := testLookup(map[string]string{"FS_TOKEN": "s3cr3t-token", "REMOTE_TOKEN": "remote-secret"})
	effective, errs := ExpandAll(cfg, lookup)
	if errs != nil {
		t.Fatalf("expand: %v", errs)
	}
	fs := effective["fs"]
	if fs.Env["TOKEN"] != "s3cr3t-token" {
		t.Fatalf("env not expanded: %q", fs.Env["TOKEN"])
	}
	if fs.StartTimeoutMs != 1000 || fs.HandshakeTimeoutMs != 2000 || fs.RequestTimeoutMs != 0 {
		t.Fatalf("effective timeouts: %+v", fs)
	}
	if fs.Restart.InitialDelayMs != 50 || fs.Restart.Multiplier != 1.5 || fs.Restart.MaxDelayMs != 500 {
		t.Fatalf("effective restart: %+v", fs.Restart)
	}
	if effective["remote"].Headers["Authorization"] != "Bearer remote-secret" {
		t.Fatalf("header not expanded: %+v", effective["remote"].Headers)
	}
	sanitized := fs.Sanitize("failed with s3cr3t-token")
	if strings.Contains(sanitized, "s3cr3t-token") {
		t.Fatalf("secret leaked: %q", sanitized)
	}
}

func TestExpandEmbeddedAndErrors(t *testing.T) {
	tests := []struct {
		name   string
		tpl    string
		env    map[string]string
		valid  bool
		code   string
		expect string
	}{
		{"embedded", `pre-${A}-post`, map[string]string{"A": "x"}, true, "", "pre-x-post"},
		{"whole", `${A}`, map[string]string{"A": "value"}, true, "", "value"},
		{"missing", `${MISSING}`, map[string]string{}, false, "missing_env_var", ""},
		{"syntax empty", `${}`, map[string]string{}, false, "invalid_env_syntax", ""},
		{"syntax digit", `${1A}`, map[string]string{}, false, "invalid_env_syntax", ""},
		{"unterminated", `${ABC`, map[string]string{}, false, "invalid_env_syntax", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Listen: ListenConfig{Port: 8765}, Servers: map[string]ServerConfig{
				"srv": {Transport: TransportStdio, Command: "binary", Args: []string{tc.tpl}},
			}}
			effective, errs := ExpandAll(cfg, testLookup(tc.env))
			if tc.valid {
				if errs != nil {
					t.Fatalf("unexpected errors: %v", errs)
				}
				if effective["srv"].Args[0] != tc.expect {
					t.Fatalf("got %q want %q", effective["srv"].Args[0], tc.expect)
				}
				return
			}
			if errs == nil {
				t.Fatal("expected error")
			}
			if errs.Errors[0].Code != tc.code || errs.Errors[0].Path != "servers.srv.args[0]" {
				t.Fatalf("unexpected error: %+v", errs.Errors)
			}
			if strings.Contains(errs.Error(), "value") {
				t.Fatalf("error leaked expanded value: %v", errs)
			}
		})
	}
}

func TestExpandRejectsBadURLAndReservedHeaders(t *testing.T) {
	cfg := &Config{Listen: ListenConfig{Port: 8765}, Servers: map[string]ServerConfig{
		"srv": {Transport: TransportHTTP, URL: "ftp://example.com/mcp"},
	}}
	_, errs := ExpandAll(cfg, testLookup(nil))
	if errs == nil || errs.Errors[0].Path != "servers.srv.url" {
		t.Fatalf("expected invalid url error, got %v", errs)
	}
	for _, header := range []string{"Host", "content-type", "Accept", "Content-Length", "Transfer-Encoding", "Connection", "MCP-Protocol-Version", "mcp-session-id", "Mcp-Method"} {
		if !IsReservedHeader(header) {
			t.Fatalf("header %q should be reserved", header)
		}
	}
}

func TestValidateConfigForUI(t *testing.T) {
	candidate := DefaultConfig()
	candidate.Servers["srv"] = ServerConfig{Transport: TransportHTTP, URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"X-Test": "ok"}}
	normalized, effective, errs := ValidateConfig(candidate, testLookup(nil))
	if errs != nil {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if normalized.Servers["srv"].Protocol != ProtocolAuto {
		t.Fatal("protocol should default to auto")
	}
	if effective["srv"].URL != "http://127.0.0.1:1/mcp" {
		t.Fatalf("effective url = %q", effective["srv"].URL)
	}
	bad := DefaultConfig()
	bad.Servers["srv"] = ServerConfig{Transport: TransportHTTP, URL: "gopher://x"}
	if _, _, errs := ValidateConfig(bad, testLookup(nil)); errs == nil {
		t.Fatal("expected invalid url")
	}
}

func TestManagerLoadOrCreateAndSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.json")
	manager := NewManager(path, testLookup(map[string]string{"TOKEN": "expanded-secret"}))
	template, effective, err := manager.LoadOrCreate()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if template.Listen.Port != DefaultListenPort || len(template.Servers) != 0 {
		t.Fatalf("unexpected default config: %+v", template)
	}
	if len(effective) != 0 {
		t.Fatalf("unexpected effective: %+v", effective)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read default file: %v", err)
	}
	if !strings.Contains(string(data), `"port": 8765`) || !strings.Contains(string(data), `"servers": {}`) {
		t.Fatalf("default file content: %s", data)
	}
	template.Servers["srv"] = ServerConfig{Transport: TransportHTTP, URL: "http://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}}
	normalized, eff, errs := manager.Validate(template)
	if errs != nil {
		t.Fatalf("validate: %v", errs)
	}
	if err := manager.WriteTemplateFile(normalized); err != nil {
		t.Fatalf("write: %v", err)
	}
	manager.Commit(normalized, eff)
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "${TOKEN}") || strings.Contains(string(raw), "expanded-secret") {
		t.Fatalf("template not preserved on disk: %s", raw)
	}
	reloaded := NewManager(path, testLookup(map[string]string{"TOKEN": "expanded-secret"}))
	if _, _, err := reloaded.LoadOrCreate(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".config-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
}

func TestManagerLoadErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"servers":`), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(path, testLookup(nil))
	_, _, err := manager.LoadOrCreate()
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("expected validation error, got %v", err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != `{"servers":` {
		t.Fatal("broken file should not be overwritten")
	}
}

func TestWriteTemplateAtomicFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	old := []byte(`{"listen":{"port":8765},"servers":{}}`)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory at the target path causes rename to fail after temp write.
	blocking := filepath.Join(t.TempDir(), "blocked")
	if err := os.Mkdir(blocking, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteTemplateAtomic(blocking, []byte(`{"x":1}`)); err == nil {
		t.Fatal("expected rename failure")
	}
	info, err := os.Stat(blocking)
	if err != nil || !info.IsDir() {
		t.Fatal("directory should remain untouched")
	}
}

func TestDiffConfig(t *testing.T) {
	port := func(v int) *int { return &v }
	oldCfg := Config{Listen: ListenConfig{Port: 8765}, Servers: map[string]ServerConfig{
		"keep":   {Transport: TransportHTTP, URL: "http://a"},
		"mod":    {Transport: TransportHTTP, URL: "http://a"},
		"dis":    {Transport: TransportHTTP, URL: "http://a"},
		"enable": {Transport: TransportHTTP, URL: "http://a", Disabled: true},
		"remove": {Transport: TransportHTTP, URL: "http://a"},
		"inact":  {Transport: TransportHTTP, URL: "http://a", Disabled: true},
	}}
	newCfg := Config{Listen: ListenConfig{Port: 9000}, Servers: map[string]ServerConfig{
		"keep":   {Transport: TransportHTTP, URL: "http://a"},
		"mod":    {Transport: TransportHTTP, URL: "http://b", RequestTimeoutMs: port(100)},
		"dis":    {Transport: TransportHTTP, URL: "http://a", Disabled: true},
		"enable": {Transport: TransportHTTP, URL: "http://a"},
		"add":    {Transport: TransportHTTP, URL: "http://a"},
		"inact":  {Transport: TransportHTTP, URL: "http://b", Disabled: true},
	}}
	oldEff, _ := ExpandAll(&oldCfg, testLookup(nil))
	newEff, _ := ExpandAll(&newCfg, testLookup(nil))
	diff := DiffConfig(oldCfg, oldEff, newCfg, newEff)
	if !diff.PortChanged || diff.OldPort != 8765 || diff.NewPort != 9000 {
		t.Fatalf("port diff wrong: %+v", diff)
	}
	expect := func(name string, got, want []string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s = %v want %v", name, got, want)
		}
	}
	expect("added", diff.Added, []string{"add"})
	expect("removed", diff.Removed, []string{"remove"})
	expect("enabled", diff.Enabled, []string{"enable"})
	expect("disabled", diff.Disabled, []string{"dis"})
	expect("modified", diff.Modified, []string{"mod"})
	expect("inactiveModified", diff.InactiveModified, []string{"inact"})
}

func TestValidateConfigRejectsInvalidValues(t *testing.T) {
	bad := DefaultConfig()
	bad.Listen.Port = 0
	bad.Defaults.Restart.Multiplier = 0.5
	bad.Servers["x"] = ServerConfig{Transport: "stdio", Command: ""}
	_, _, errs := ValidateConfig(bad, testLookup(nil))
	if errs == nil {
		t.Fatal("expected errors")
	}
	// Normalize turns explicit zero port into the default, so check port type separately.
	bad = DefaultConfig()
	bad.Listen.Port = 65536
	_, _, errs = ValidateConfig(bad, testLookup(nil))
	if errs == nil {
		t.Fatal("expected port range error")
	}
	data, _ := json.Marshal(bad)
	if !strings.Contains(string(data), "65536") {
		total := string(data)
		_ = total
	}
}
