package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
)

func (r *InstanceRunner) handshake(ctx context.Context, run *instanceRun, eff config.EffectiveServerConfig) (*ReadyInfo, error) {
	timeout := time.Duration(eff.HandshakeTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultHandshakeTimeoutMs) * time.Millisecond
	}
	hsCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch eff.Protocol {
	case config.ProtocolModern:
		return r.handshakeModern(hsCtx, run)
	case config.ProtocolLegacy20251125, config.ProtocolLegacy20250618, config.ProtocolLegacy20250326:
		return r.handshakeLegacy(hsCtx, run, eff.Protocol)
	default:
		return r.handshakeAuto(hsCtx, run, eff, timeout)
	}
}

func (r *InstanceRunner) discoverRequest() *protocol.Message {
	return protocol.NewRequest(
		json.RawMessage("0"),
		protocol.MethodDiscover,
		protocol.BuildModernDiscoverParams(r.clientVersion),
	)
}

func (r *InstanceRunner) handshakeModern(ctx context.Context, run *instanceRun) (*ReadyInfo, error) {
	resp, err := run.callInternal(ctx, r.discoverRequest())
	if err != nil {
		return nil, fmt.Errorf("server/discover failed: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("server/discover rejected: %s", resp.Error.Message)
	}
	discover, err := protocol.ParseDiscoverResult(resp.Result)
	if err != nil {
		return nil, err
	}
	if !discover.SupportsVersion(protocol.VersionModern) {
		return nil, fmt.Errorf("upstream does not advertise protocol %s", protocol.VersionModern)
	}
	run.conn.ConfigureModern()
	return &ReadyInfo{
		Era:               protocol.EraModern,
		NegotiatedVersion: protocol.VersionModern,
		Discover:          discover,
		Capabilities:      discover.Capabilities,
	}, nil
}

func (r *InstanceRunner) handshakeAuto(ctx context.Context, run *instanceRun, _ config.EffectiveServerConfig, handshakeTimeout time.Duration) (*ReadyInfo, error) {
	budget := 3 * time.Second
	if third := handshakeTimeout / 3; third < budget {
		budget = third
	}
	if budget <= 0 {
		budget = time.Millisecond
	}
	probeCtx, cancel := context.WithTimeout(ctx, budget)
	resp, err := run.callInternal(probeCtx, r.discoverRequest())
	cancel()
	if err == nil && resp.Error == nil {
		if discover, parseErr := protocol.ParseDiscoverResult(resp.Result); parseErr == nil && discover.SupportsVersion(protocol.VersionModern) {
			run.conn.ConfigureModern()
			return &ReadyInfo{
				Era:               protocol.EraModern,
				NegotiatedVersion: protocol.VersionModern,
				Discover:          discover,
				Capabilities:      discover.Capabilities,
			}, nil
		}
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("handshake timeout: %w", ctx.Err())
	}
	return r.handshakeLegacy(ctx, run, protocol.VersionLegacyLatest)
}

func (r *InstanceRunner) handshakeLegacy(ctx context.Context, run *instanceRun, requestedVersion string) (*ReadyInfo, error) {
	params := protocol.BuildLegacyInitializeParams(requestedVersion, r.clientVersion)
	req := protocol.NewRequest(json.RawMessage("0"), protocol.MethodInitialize, params)
	resp, err := run.callInternal(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("upstream initialize failed: %w", err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("upstream initialize rejected: %s", resp.Error.Message)
	}
	cache, err := protocol.BuildInitCache(resp.Result, requestedVersion)
	if err != nil {
		return nil, err
	}
	run.conn.ConfigureLegacy("", cache.NegotiatedLegacy)
	initialized := protocol.NewNotification(protocol.MethodInitialized, json.RawMessage(`{}`))
	raw, err := initialized.Bytes()
	if err != nil {
		return nil, err
	}
	if err := run.conn.Send(ctx, raw, SendMeta{Message: initialized, IsRequest: false}); err != nil {
		return nil, fmt.Errorf("send notifications/initialized: %w", err)
	}
	return &ReadyInfo{
		Era:               protocol.EraLegacy,
		NegotiatedVersion: cache.NegotiatedLegacy,
		InitCache:         cache,
		Capabilities:      cache.Capabilities,
	}, nil
}

func (run *instanceRun) callInternal(ctx context.Context, msg *protocol.Message) (*protocol.Message, error) {
	sink := &callSink{results: make(chan callResult, 1)}
	owner := &forwardOwner{state: &forwardState{}, sink: sink}
	pending, upstreamMsg, err := run.pending.Allocate("", protocol.PendingInternal, owner, msg)
	if err != nil {
		return nil, err
	}
	raw, err := upstreamMsg.Bytes()
	if err != nil {
		run.pending.Finish(pending.UpstreamID)
		return nil, err
	}
	sendErr := run.conn.Send(ctx, raw, SendMeta{Message: upstreamMsg, IsRequest: true, UpstreamID: pending.UpstreamID})
	if sendErr != nil {
		if p, ok := run.pending.Finish(pending.UpstreamID); ok {
			if owner := ownerOf(p); owner != nil && owner.state != nil {
				owner.state.stop()
			}
		}
		return nil, sendErr
	}
	select {
	case result := <-sink.results:
		return result.message, result.err
	case <-ctx.Done():
		if p, ok := run.pending.Finish(pending.UpstreamID); ok {
			if owner := ownerOf(p); owner != nil && owner.state != nil {
				owner.state.stop()
			}
		}
		return nil, ctx.Err()
	}
}
