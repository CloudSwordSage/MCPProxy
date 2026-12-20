package config

import "sort"

// ValidateConfig validates an in-memory Config (for example produced by the
// UI) and returns the normalized template plus expanded effective servers.
// The input value is not mutated.
func ValidateConfig(candidate Config, lookup EnvLookup) (Config, map[string]EffectiveServerConfig, *ValidationError) {
	normalized := cloneConfig(candidate)
	normalized.Normalize()
	errs := &ValidationError{}
	validateTopLevel(&normalized, errs)
	validateServerValues(&normalized, errs)
	if !errs.isEmpty() {
		sortErrors(errs)
		return normalized, nil, errs
	}
	effective, expandErrs := ExpandAll(&normalized, lookup)
	if expandErrs != nil {
		return normalized, nil, expandErrs
	}
	return normalized, effective, nil
}

func cloneConfig(candidate Config) Config {
	out := candidate
	out.Servers = make(map[string]ServerConfig, len(candidate.Servers))
	for name, server := range candidate.Servers {
		out.Servers[name] = server
	}
	return out
}

func validateTopLevel(cfg *Config, errs *ValidationError) {
	if cfg.Listen.Port < 1 || cfg.Listen.Port > 65535 {
		errs.Add("listen.port", "out_of_range", "must be between 1 and 65535")
	}
	if cfg.Defaults.StartTimeoutMs <= 0 {
		errs.Add("defaults.startTimeoutMs", "out_of_range", "must be greater than 0")
	}
	if cfg.Defaults.HandshakeTimeoutMs <= 0 {
		errs.Add("defaults.handshakeTimeoutMs", "out_of_range", "must be greater than 0")
	}
	if cfg.Defaults.RequestTimeoutMs < 0 {
		errs.Add("defaults.requestTimeoutMs", "out_of_range", "must be 0 or greater")
	}
	restart := cfg.Defaults.Restart
	if restart.InitialDelayMs <= 0 {
		errs.Add("defaults.restart.initialDelayMs", "out_of_range", "must be greater than 0")
	}
	if restart.Multiplier < 1 {
		errs.Add("defaults.restart.multiplier", "out_of_range", "must be 1 or greater")
	}
	if restart.MaxDelayMs < restart.InitialDelayMs {
		errs.Add("defaults.restart.maxDelayMs", "out_of_range", "must be greater than or equal to initialDelayMs")
	}
	if restart.StableResetMs <= 0 {
		errs.Add("defaults.restart.stableResetMs", "out_of_range", "must be greater than 0")
	}
}

func validateServerValues(cfg *Config, errs *ValidationError) {
	for _, name := range sortedServerNames(cfg.Servers) {
		server := cfg.Servers[name]
		path := "servers." + name
		if !serverNamePattern.MatchString(name) {
			errs.Add(path, "invalid_name", "server name must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
			continue
		}
		validateServerBasics(server, path, errs)
	}
}

func validateServerBasics(server ServerConfig, path string, errs *ValidationError) {
	if server.Transport != TransportStdio && server.Transport != TransportHTTP {
		errs.Add(path+".transport", "invalid_value", "must be stdio or http")
	}
	validateProtocolValue(server.Protocol, path+".protocol", errs)
	validateTimeoutOverrides(server, path, errs)
	if server.Transport == TransportStdio {
		if server.URL != "" || len(server.Headers) > 0 {
			errs.Add(path+".url", "cross_transport_field", "url and headers are not allowed for stdio transport")
		}
		if server.Command == "" {
			errs.Add(path+".command", "required", "is required for stdio transport")
		}
		for key := range server.Env {
			if key == "" || !validEnvKey(key) {
				errs.Add(path+".env."+key, "invalid_env_key", "environment variable name must not be empty or contain '=' or NUL")
			}
		}
	}
	if server.Transport == TransportHTTP {
		if server.Command != "" || len(server.Args) > 0 || len(server.Env) > 0 || server.Cwd != "" {
			errs.Add(path+".command", "cross_transport_field", "command, args, env and cwd are not allowed for http transport")
		}
		if server.URL == "" {
			errs.Add(path+".url", "required", "is required for http transport")
		}
		validateHeaders(server.Headers, path+".headers", errs)
	}
}

func validateProtocolValue(protocol, path string, errs *ValidationError) {
	switch protocol {
	case "", ProtocolAuto, ProtocolModern, ProtocolLegacy20251125, ProtocolLegacy20250618, ProtocolLegacy20250326:
		return
	case ProtocolRejected20241105:
		errs.Add(path, "unsupported_protocol", "protocol 2024-11-05 (HTTP+SSE) is not supported")
	default:
		errs.Add(path, "invalid_value", "must be one of auto, 2026-07-28, 2025-11-25, 2025-06-18, 2025-03-26")
	}
}

func validateTimeoutOverrides(server ServerConfig, path string, errs *ValidationError) {
	if server.StartTimeoutMs != nil && *server.StartTimeoutMs <= 0 {
		errs.Add(path+".startTimeoutMs", "out_of_range", "must be greater than 0")
	}
	if server.HandshakeTimeoutMs != nil && *server.HandshakeTimeoutMs <= 0 {
		errs.Add(path+".handshakeTimeoutMs", "out_of_range", "must be greater than 0")
	}
	if server.RequestTimeoutMs != nil && *server.RequestTimeoutMs < 0 {
		errs.Add(path+".requestTimeoutMs", "out_of_range", "must be 0 or greater")
	}
	if server.Restart == nil {
		return
	}
	restart := server.Restart
	if restart.InitialDelayMs < 0 {
		errs.Add(path+".restart.initialDelayMs", "out_of_range", "must be greater than 0")
	}
	if restart.Multiplier < 0 || (restart.Multiplier > 0 && restart.Multiplier < 1) {
		errs.Add(path+".restart.multiplier", "out_of_range", "must be 1 or greater")
	}
	if restart.MaxDelayMs < 0 {
		errs.Add(path+".restart.maxDelayMs", "out_of_range", "must be greater than 0")
	}
	if restart.StableResetMs < 0 {
		errs.Add(path+".restart.stableResetMs", "out_of_range", "must be greater than 0")
	}
	if restart.InitialDelayMs > 0 && restart.MaxDelayMs > 0 && restart.MaxDelayMs < restart.InitialDelayMs {
		errs.Add(path+".restart.maxDelayMs", "out_of_range", "must be greater than or equal to initialDelayMs")
	}
}

func validEnvKey(key string) bool {
	for i := 0; i < len(key); i++ {
		if key[i] == '=' || key[i] == 0 {
			return false
		}
	}
	return true
}

func sortedServerNames(servers map[string]ServerConfig) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
