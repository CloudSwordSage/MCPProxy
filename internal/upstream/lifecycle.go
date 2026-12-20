package upstream

import (
	"context"
	"errors"
	"fmt"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
)

// ErrDisabled is returned when starting a disabled server.
var ErrDisabled = errors.New("server is disabled")

// Start manually starts a stopped server and waits for the first attempt.
func (r *InstanceRunner) Start(ctx context.Context) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.startLocked(ctx)
}

// Stop manually stops the instance and blocks lazy starts until Start.
func (r *InstanceRunner) Stop(ctx context.Context) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.stopLocked(ctx, telemetry.StateStopped)
}

// Restart manually stops and immediately starts the instance.
func (r *InstanceRunner) Restart(ctx context.Context) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	if err := r.stopLocked(ctx, telemetry.StateStopped); err != nil {
		return err
	}
	return r.startLocked(ctx)
}

// Disable stops the instance and moves it to the disabled state.
func (r *InstanceRunner) Disable(ctx context.Context) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	return r.stopLocked(ctx, telemetry.StateDisabled)
}

// Enable applies the new enabled configuration and allows lazy starts again.
func (r *InstanceRunner) Enable(effective config.EffectiveServerConfig) {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	r.mu.Lock()
	r.effective = cloneEffective(effective)
	r.shuttingDown = false
	if r.state == telemetry.StateDisabled {
		r.state = telemetry.StateStopped
		r.manualStop = false
		r.backoff = initialBackoff(r.effective)
		r.notifyLocked()
	}
	r.mu.Unlock()
	r.publishState()
}

// UpdateConfig replaces the effective configuration without changing state.
func (r *InstanceRunner) UpdateConfig(effective config.EffectiveServerConfig) {
	r.mu.Lock()
	r.effective = cloneEffective(effective)
	r.mu.Unlock()
}

// Shutdown permanently stops the instance for removal or application exit.
func (r *InstanceRunner) Shutdown(ctx context.Context) error {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	r.mu.Lock()
	r.shuttingDown = true
	r.mu.Unlock()
	return r.stopLocked(ctx, telemetry.StateStopped)
}

func (r *InstanceRunner) startLocked(ctx context.Context) error {
	for {
		r.mu.Lock()
		switch r.state {
		case telemetry.StateDisabled:
			r.mu.Unlock()
			return ErrDisabled
		case telemetry.StateRunning:
			r.mu.Unlock()
			return nil
		case telemetry.StateStarting:
			attempt := r.attempt
			r.mu.Unlock()
			if attempt == nil {
				continue
			}
			select {
			case <-attempt.done:
				if attempt.err != nil {
					return r.failureError(attempt.err, attempt.kind)
				}
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		case telemetry.StateStopping:
			change := r.changeCh
			r.mu.Unlock()
			select {
			case <-change:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		case telemetry.StateStopped, telemetry.StateRestarting:
			r.manualStop = false
			r.backoff = initialBackoff(r.effective)
			attempt := r.beginAttemptLocked()
			r.mu.Unlock()
			select {
			case <-attempt.done:
				if attempt.err != nil {
					return r.failureError(attempt.err, attempt.kind)
				}
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		default:
			r.mu.Unlock()
			return fmt.Errorf("unknown instance state %q", r.state)
		}
	}
}

func (r *InstanceRunner) stopLocked(ctx context.Context, finalState telemetry.InstanceState) error {
	r.mu.Lock()
	if r.state == telemetry.StateDisabled {
		r.mu.Unlock()
		return nil
	}
	r.manualStop = true
	r.cancelRetryLocked()
	r.generation++
	gen := r.generation
	run := r.run
	r.run = nil
	r.ready = nil
	attempt := r.attempt
	r.attempt = nil
	if attempt != nil {
		attempt.setCause(failureRuntime, protocol.ErrInstanceStopped(r.name))
		attempt.cancel()
	}
	r.state = telemetry.StateStopping
	r.notifyLocked()
	r.mu.Unlock()
	r.publishState()

	if run != nil {
		run.cancel()
		r.failAllPending(run, protocol.ErrInstanceStopped(r.name))
		if run.conn != nil {
			_ = run.conn.Close(context.Background())
		}
	}
	if attempt != nil {
		select {
		case <-attempt.done:
		case <-ctx.Done():
		}
	}
	r.mu.Lock()
	if r.generation == gen && r.state == telemetry.StateStopping {
		r.state = finalState
		r.manualStop = finalState == telemetry.StateStopped
		r.notifyLocked()
	}
	r.mu.Unlock()
	r.publishState()
	return ctx.Err()
}
