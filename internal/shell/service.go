package shell

import (
	"context"
	"time"

	"mcpproxy/internal/app"
	"mcpproxy/internal/config"
	"mcpproxy/internal/telemetry"
)

const (
	eventInstanceState = telemetry.EventInstanceState
	eventConfigApplied = telemetry.EventConfigApplied
	eventLogsAppend    = telemetry.EventLogsAppend
	eventAuditAppend   = telemetry.EventAuditAppend
	eventMetricsTick   = telemetry.EventMetricsTick
	eventAppError      = telemetry.EventAppError
)

// AppService is the single Wails-bound service exposed to the Web UI.
type AppService struct {
	shell *Shell
}

// GetSnapshot returns the full application snapshot.
func (a *AppService) GetSnapshot() app.AppSnapshot {
	return a.shell.engine.Snapshot()
}

// SaveConfig validates, persists and hot-applies a candidate configuration.
func (a *AppService) SaveConfig(candidate config.Config) app.SaveResult {
	result := a.shell.engine.ApplyConfig(context.Background(), candidate)
	if result.OK {
		a.shell.triggerTrayRefresh()
	}
	return result
}

// StartServer manually starts a stopped server.
func (a *AppService) StartServer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := a.shell.engine.StartServer(ctx, name)
	a.shell.triggerTrayRefresh()
	return err
}

// StopServer manually stops a server.
func (a *AppService) StopServer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := a.shell.engine.StopServer(ctx, name)
	a.shell.triggerTrayRefresh()
	return err
}

// RestartServer manually restarts a server.
func (a *AppService) RestartServer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err := a.shell.engine.RestartServer(ctx, name)
	a.shell.triggerTrayRefresh()
	return err
}

// ClearLogs clears buffered logs for one server or all servers when empty.
func (a *AppService) ClearLogs(serverName string) error {
	return a.shell.engine.ClearLogs(serverName)
}

// ClearAudit clears buffered audits for one server or all servers when empty.
func (a *AppService) ClearAudit(serverName string) error {
	return a.shell.engine.ClearAudit(serverName)
}

// SetAuditEnabled toggles global request auditing.
func (a *AppService) SetAuditEnabled(enabled bool) error {
	a.shell.engine.SetAuditEnabled(enabled)
	return nil
}

// GetAutostart reports whether launch at login is registered.
func (a *AppService) GetAutostart() (bool, error) {
	return a.shell.autostartStatus()
}

// SetAutostart registers or removes the login autostart entry.
func (a *AppService) SetAutostart(enabled bool) error {
	err := a.shell.setAutostart(enabled)
	a.shell.triggerTrayRefresh()
	return err
}
