package app

import (
	"context"
	"net"
	"net/http"

	"mcpproxy/internal/config"
	"mcpproxy/internal/telemetry"
	"mcpproxy/internal/upstream"
)

// ApplyConfig validates, atomically saves and hot-applies a candidate config.
// Any failure leaves the old file, listener and instances intact.
func (e *Engine) ApplyConfig(ctx context.Context, candidate config.Config) SaveResult {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	if e.isShuttingDown() {
		return rejectedSave("", "shutting_down", "application is shutting down")
	}
	normalized, newEffective, validationErr := e.cfgManager.Validate(candidate)
	if validationErr != nil {
		return SaveResult{OK: false, Applied: false, Errors: validationErr.Errors, Message: validationErr.Error()}
	}
	oldTemplate, oldEffective, loaded, listening, oldPort := e.configState()
	needRebind := !loaded || !listening || oldPort != normalized.Listen.Port
	var newListener net.Listener
	var newServer *http.Server
	if needRebind {
		listener, server, err := listenServer(e.handler, normalized.Listen.Port)
		if err != nil {
			return SaveResult{
				OK:      false,
				Applied: false,
				Errors:  []config.FieldError{{Path: "listen.port", Code: "port_unavailable", Message: err.Error()}},
				Message: err.Error(),
			}
		}
		newListener, newServer = listener, server
	}
	if err := e.cfgManager.WriteTemplateFile(normalized); err != nil {
		if newListener != nil {
			_ = newListener.Close()
		}
		return rejectedSave("", "write_failed", "failed to write configuration: "+err.Error())
	}
	diff := config.DiffConfig(oldTemplate, oldEffective, normalized, newEffective)
	e.cfgManager.Commit(normalized, newEffective)
	oldServer := e.commitConfigState(normalized, newEffective, newServer, newListener)
	if newServer != nil {
		e.handler.SetPort(normalized.Listen.Port)
		e.handler.CloseAllSessions()
		if oldServer != nil {
			_ = oldServer.Close()
		}
		go e.serve(newServer, newListener)
	}
	e.configureTelemetryServers(newEffective)
	e.applyServerDiff(ctx, diff, newEffective)
	e.telemetry.PublishConfigApplied(normalized.Listen.Port, sortedServerNames(newEffective))
	applied := config.CloneConfig(normalized)
	return SaveResult{OK: true, Applied: true, Config: &applied}
}

func rejectedSave(path, code, message string) SaveResult {
	return SaveResult{
		OK:      false,
		Applied: false,
		Errors:  []config.FieldError{{Path: path, Code: code, Message: message}},
		Message: message,
	}
}

func (e *Engine) isShuttingDown() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.shuttingDown
}

func (e *Engine) configState() (config.Config, map[string]config.EffectiveServerConfig, bool, bool, int) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return config.CloneConfig(e.template), copyEffectiveMap(e.effective), e.configLoaded, e.listenListening, e.listenPort
}

func (e *Engine) commitConfigState(normalized config.Config, effective map[string]config.EffectiveServerConfig, newServer *http.Server, newListener net.Listener) *http.Server {
	e.mu.Lock()
	defer e.mu.Unlock()
	oldServer := e.httpServer
	e.template = config.CloneConfig(normalized)
	e.effective = copyEffectiveMap(effective)
	e.configLoaded = true
	e.configError = ""
	if newServer != nil {
		e.httpServer = newServer
		e.listener = newListener
		e.listenPort = normalized.Listen.Port
		e.listenListening = true
		e.listenError = ""
	}
	return oldServer
}

func (e *Engine) applyServerDiff(ctx context.Context, diff config.ConfigDiff, effective map[string]config.EffectiveServerConfig) {
	e.removeServers(ctx, diff.Removed)
	e.disableServers(ctx, diff.Disabled, effective)
	e.enableServers(diff.Enabled, effective)
	e.addServers(diff.Added, effective)
	e.updateInactiveServers(diff.InactiveModified, effective)
	e.restartModifiedServers(diff.Modified, effective)
}

func (e *Engine) removeServers(ctx context.Context, names []string) {
	for _, name := range names {
		if runner := e.upstream.Remove(name); runner != nil {
			_ = runner.Shutdown(ctx)
		}
		e.handler.RemoveServer(name)
	}
}

func (e *Engine) disableServers(ctx context.Context, names []string, effective map[string]config.EffectiveServerConfig) {
	for _, name := range names {
		if runner := e.serverRunner(name); runner != nil {
			runner.UpdateConfig(effective[name])
			_ = runner.Disable(ctx)
		}
		e.handler.RemoveServer(name)
	}
}

func (e *Engine) enableServers(names []string, effective map[string]config.EffectiveServerConfig) {
	for _, name := range names {
		if runner := e.serverRunner(name); runner != nil {
			runner.Enable(effective[name])
		} else {
			e.upstream.EnsureRunner(effective[name])
		}
		e.handler.RemoveServer(name)
	}
}

func (e *Engine) addServers(names []string, effective map[string]config.EffectiveServerConfig) {
	for _, name := range names {
		e.upstream.EnsureRunner(effective[name])
	}
}

func (e *Engine) updateInactiveServers(names []string, effective map[string]config.EffectiveServerConfig) {
	for _, name := range names {
		if runner := e.serverRunner(name); runner != nil {
			runner.UpdateConfig(effective[name])
		}
	}
}

func (e *Engine) restartModifiedServers(names []string, effective map[string]config.EffectiveServerConfig) {
	for _, name := range names {
		runner := e.serverRunner(name)
		if runner == nil {
			continue
		}
		status := runner.Status()
		runner.UpdateConfig(effective[name])
		active := status.State == telemetry.StateRunning || status.State == telemetry.StateStarting || status.State == telemetry.StateRestarting
		if active && !status.ManualStop {
			go func(target *upstream.InstanceRunner) {
				_ = target.Restart(context.Background())
			}(runner)
		}
	}
}
