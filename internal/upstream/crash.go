package upstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"mcpproxy/internal/protocol"
	"mcpproxy/internal/telemetry"
)

func (r *InstanceRunner) handleProcessExit(run *instanceRun, exitErr error) {
	if exitErr == nil {
		exitErr = errors.New("upstream process exited unexpectedly")
	} else {
		exitErr = fmt.Errorf("upstream process exited: %w", exitErr)
	}
	r.handleRunProblem(run, failureRuntime, exitErr)
}

func (r *InstanceRunner) handleRunProblem(run *instanceRun, kind failureKind, cause error) {
	r.mu.Lock()
	if r.run == run && r.state == telemetry.StateRunning {
		r.run = nil
		r.ready = nil
		r.state = telemetry.StateRestarting
		r.lastError = r.sanitizeErrorLocked(cause)
		r.lastFailureKind = kind
		r.lastFailureSeq++
		r.generation++
		gen := r.generation
		stableReset := time.Duration(r.effective.Restart.StableResetMs) * time.Millisecond
		if stableReset > 0 && time.Since(run.startedAt) >= stableReset {
			r.backoff = initialBackoff(r.effective)
		}
		r.notifyLocked()
		r.mu.Unlock()
		r.publishState()
		r.log("error", "proxy", "upstream instance failed: "+r.sanitizeError(cause))
		go r.cleanupCrashedRun(run, kind, cause, gen)
		return
	}
	if r.attempt != nil && r.attempt.generation == run.generation {
		failure := kind
		if failure == failureRuntime || failure == failureSessionLost {
			failure = failureStart
		}
		r.attempt.setCause(failure, cause)
		r.attempt.cancel()
	}
	r.mu.Unlock()
}

func (r *InstanceRunner) cleanupCrashedRun(run *instanceRun, kind failureKind, cause error, gen uint64) {
	run.cancel()
	r.failAllPending(run, r.pendingError(kind, cause))
	if run.conn != nil {
		_ = run.conn.Close(context.Background())
	}
	r.scheduleRetry(gen)
}

func (r *InstanceRunner) pendingError(kind failureKind, cause error) error {
	switch kind {
	case failureProtocol:
		return protocol.ErrProtocolError(r.name, cause)
	case failureSessionLost:
		return protocol.ErrSessionLost(r.name)
	default:
		return protocol.ErrUpstreamUnavailable(r.name, cause)
	}
}
