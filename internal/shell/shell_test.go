package shell

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mcpproxy/internal/app"
	"mcpproxy/internal/config"
	"mcpproxy/internal/testfixture"
)

func TestParseArgs(t *testing.T) {
	args, err := ParseArgs([]string{"--hidden", "--config", `C:\data\cfg.json`, "ignored"})
	if err != nil {
		t.Fatal(err)
	}
	if !args.Hidden || !args.HasConfigArg || args.ConfigPath != `C:\data\cfg.json` {
		t.Fatalf("unexpected args: %+v", args)
	}
	args, err = ParseArgs([]string{"--config=/tmp/a.json"})
	if err != nil || args.ConfigPath != "/tmp/a.json" || args.Hidden {
		t.Fatalf("unexpected args: %+v err=%v", args, err)
	}
	if _, err := ParseArgs([]string{"--config"}); err == nil {
		t.Fatal("expected missing config value error")
	}
	if _, err := ParseArgs([]string{"--config="}); err == nil {
		t.Fatal("expected empty config value error")
	}
}

type shellTestEmitter struct{}

func (shellTestEmitter) Emit(string, any) {}

func freeTestPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func TestAppServiceBindingsWithoutWails(t *testing.T) {
	fixture := testfixture.New(testfixture.Options{SupportedVersions: []string{"2026-07-28"}})
	upstreamServer := httptest.NewServer(fixture.Handler(testfixture.ModeModern))
	defer upstreamServer.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg := config.DefaultConfig()
	cfg.Listen.Port = freeTestPort(t)
	cfg.Defaults = config.DefaultsConfig{
		StartTimeoutMs: 5000, HandshakeTimeoutMs: 5000,
		Restart: config.RestartConfig{InitialDelayMs: 50, Multiplier: 2, MaxDelayMs: 200, StableResetMs: 60000},
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	engine, err := app.NewEngine(app.Options{ConfigPath: path, Emitter: shellTestEmitter{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer engine.Shutdown(context.Background())
	shell := &Shell{engine: engine, args: Args{ConfigPath: path, HasConfigArg: true}, trayTrigger: make(chan struct{}, 1)}
	service := &AppService{shell: shell}

	snapshot := service.GetSnapshot()
	if !snapshot.Listen.Listening || snapshot.Listen.Port != cfg.Listen.Port {
		t.Fatalf("unexpected listen status: %+v", snapshot.Listen)
	}
	configError := snapshot.ConfigError
	if configError != "" {
		t.Fatalf("unexpected config error: %s", configError)
	}

	// Add a disabled HTTP server through SaveConfig, then enable and control it.
	candidate := config.CloneConfig(snapshot.Config)
	disabled := true
	_ = disabled
	candidate.Servers["remote"] = config.ServerConfig{
		Transport: "http",
		Protocol:  "auto",
		URL:       upstreamServer.URL,
		Disabled:  true,
	}
	result := service.SaveConfig(candidate)
	if !result.OK || !result.Applied || result.Config == nil {
		t.Fatalf("save config failed: %+v", result)
	}
	if err := service.StartServer("remote"); err == nil {
		t.Fatal("starting a disabled server should fail")
	}

	enabled := config.CloneConfig(service.GetSnapshot().Config)
	srv := enabled.Servers["remote"]
	srv.Disabled = false
	enabled.Servers["remote"] = srv
	if result = service.SaveConfig(enabled); !result.OK {
		t.Fatalf("enable save failed: %+v", result)
	}
	if err := service.StartServer("remote"); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	snapshot = service.GetSnapshot()
	if len(snapshot.Instances) != 1 || snapshot.Instances[0].State != "running" {
		t.Fatalf("instance not running: %+v", snapshot.Instances)
	}
	if err := service.StopServer("remote"); err != nil {
		t.Fatalf("StopServer: %v", err)
	}
	snapshot = service.GetSnapshot()
	if snapshot.Instances[0].State != "stopped" || !snapshot.Instances[0].ManualStop {
		t.Fatalf("instance not stopped manually: %+v", snapshot.Instances[0])
	}
	if err := service.RestartServer("remote"); err != nil {
		t.Fatalf("RestartServer: %v", err)
	}
	if state := service.GetSnapshot().Instances[0].State; state != "running" {
		t.Fatalf("restart did not start server: %s", state)
	}
	if err := service.ClearLogs("remote"); err != nil {
		t.Fatalf("ClearLogs: %v", err)
	}
	if err := service.ClearAudit(""); err != nil {
		t.Fatalf("ClearAudit: %v", err)
	}
	if err := service.SetAuditEnabled(false); err != nil {
		t.Fatalf("SetAuditEnabled: %v", err)
	}
	if service.GetSnapshot().Settings.AuditEnabled {
		t.Fatal("audit should be disabled")
	}
	if err := service.StartServer("missing"); err == nil {
		t.Fatal("unknown server should fail")
	}
	// Invalid candidate returns field errors and leaves config untouched.
	invalid := config.CloneConfig(service.GetSnapshot().Config)
	bad := invalid.Servers["remote"]
	bad.URL = "ftp://invalid"
	invalid.Servers["remote"] = bad
	if result = service.SaveConfig(invalid); result.OK || len(result.Errors) == 0 {
		t.Fatalf("invalid config accepted: %+v", result)
	}
	if _, err := service.GetAutostart(); err == nil {
		t.Fatal("GetAutostart without Wails app should return an error")
	}
	if err := service.SetAutostart(true); err == nil {
		t.Fatal("SetAutostart without Wails app should return an error")
	}
	// Autostart arguments preserve --hidden and explicit --config.
	gotArgs := shell.autostartArguments()
	if len(gotArgs) != 3 || gotArgs[0] != "--hidden" || gotArgs[1] != "--config" || gotArgs[2] != path {
		t.Fatalf("autostart args = %v", gotArgs)
	}
	waitUntil := time.Now().Add(time.Second)
	for time.Now().Before(waitUntil) {
		select {
		case <-shell.trayTrigger:
		default:
		}
		time.Sleep(5 * time.Millisecond)
	}
}
