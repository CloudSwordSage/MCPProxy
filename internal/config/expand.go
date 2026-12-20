package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// EnvLookup resolves environment variables for ${VAR} expansion.
type EnvLookup func(string) (string, bool)

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type stringExpander struct {
	lookup  EnvLookup
	errs    *ValidationError
	secrets []string
}

func (e *stringExpander) expand(path, input string) string {
	if !strings.Contains(input, "${") {
		return input
	}
	var builder strings.Builder
	for pos := 0; pos < len(input); {
		start := strings.Index(input[pos:], "${")
		if start < 0 {
			builder.WriteString(input[pos:])
			break
		}
		start += pos
		builder.WriteString(input[pos:start])
		end := strings.IndexByte(input[start+2:], '}')
		if end < 0 {
			e.errs.Add(path, "invalid_env_syntax", "unterminated environment variable reference")
			builder.WriteString(input[start:])
			break
		}
		end += start + 2
		name := input[start+2 : end]
		if !envNamePattern.MatchString(name) {
			e.errs.Add(path, "invalid_env_syntax", "invalid environment variable syntax")
			builder.WriteString(input[start : end+1])
			pos = end + 1
			continue
		}
		value, ok := e.lookup(name)
		if !ok {
			e.errs.Add(path, "missing_env_var", fmt.Sprintf("environment variable %s is not set", name))
			pos = end + 1
			continue
		}
		builder.WriteString(value)
		if len(value) > 0 {
			e.secrets = append(e.secrets, value)
		}
		pos = end + 1
	}
	return builder.String()
}

// EffectiveDefaults merges built-in defaults into d.
func EffectiveDefaults(d DefaultsConfig) DefaultsConfig {
	builtin := DefaultDefaults()
	if d.StartTimeoutMs == 0 {
		d.StartTimeoutMs = builtin.StartTimeoutMs
	}
	if d.HandshakeTimeoutMs == 0 {
		d.HandshakeTimeoutMs = builtin.HandshakeTimeoutMs
	}
	if d.Restart.InitialDelayMs == 0 {
		d.Restart.InitialDelayMs = builtin.Restart.InitialDelayMs
	}
	if d.Restart.Multiplier == 0 {
		d.Restart.Multiplier = builtin.Restart.Multiplier
	}
	if d.Restart.MaxDelayMs == 0 {
		d.Restart.MaxDelayMs = builtin.Restart.MaxDelayMs
	}
	if d.Restart.StableResetMs == 0 {
		d.Restart.StableResetMs = builtin.Restart.StableResetMs
	}
	return d
}

// ExpandAll expands and validates every configured server.
func ExpandAll(cfg *Config, lookup EnvLookup) (map[string]EffectiveServerConfig, *ValidationError) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	errs := &ValidationError{}
	out := make(map[string]EffectiveServerConfig, len(cfg.Servers))
	defaults := EffectiveDefaults(cfg.Defaults)
	for name, server := range cfg.Servers {
		effective, valid := ExpandServer(name, server, defaults, lookup, errs)
		if valid {
			out[name] = effective
		}
	}
	if !errs.isEmpty() {
		sortErrors(errs)
		return nil, errs
	}
	return out, nil
}

// ExpandServer expands ${VAR} references, merges defaults and validates
// environment-dependent constraints for one server.
func ExpandServer(name string, server ServerConfig, defaults DefaultsConfig, lookup EnvLookup, errs *ValidationError) (EffectiveServerConfig, bool) {
	before := len(errs.Errors)
	if lookup == nil {
		lookup = os.LookupEnv
	}
	path := "servers." + name
	exp := &stringExpander{lookup: lookup, errs: errs}
	effective := EffectiveServerConfig{
		Name:               name,
		Transport:          server.Transport,
		Protocol:           server.Protocol,
		Disabled:           server.Disabled,
		StartTimeoutMs:     pickInt(server.StartTimeoutMs, defaults.StartTimeoutMs),
		HandshakeTimeoutMs: pickInt(server.HandshakeTimeoutMs, defaults.HandshakeTimeoutMs),
		RequestTimeoutMs:   pickInt(server.RequestTimeoutMs, defaults.RequestTimeoutMs),
		Restart:            mergeRestart(server.Restart, defaults.Restart),
	}
	if effective.Protocol == "" {
		effective.Protocol = ProtocolAuto
	}
	switch server.Transport {
	case TransportStdio:
		effective.Command = exp.expand(path+".command", server.Command)
		effective.Args = make([]string, len(server.Args))
		for i, arg := range server.Args {
			effective.Args[i] = exp.expand(fmt.Sprintf("%s.args[%d]", path, i), arg)
		}
		effective.Env = expandMap(exp, path+".env", server.Env)
		effective.Cwd = exp.expand(path+".cwd", server.Cwd)
		validateCwd(effective.Cwd, path+".cwd", errs)
	case TransportHTTP:
		effective.URL = exp.expand(path+".url", server.URL)
		effective.Headers = expandMap(exp, path+".headers", server.Headers)
		validateHTTPURL(effective.URL, path+".url", errs)
	}
	if effective.Restart.MaxDelayMs < effective.Restart.InitialDelayMs {
		errs.Add(path+".restart.maxDelayMs", "out_of_range", "must be greater than or equal to initialDelayMs")
	}
	effective.secrets = exp.secrets
	return effective, len(errs.Errors) == before
}

func pickInt(value *int, fallback int) int {
	if value != nil {
		return *value
	}
	return fallback
}

func mergeRestart(override *RestartConfig, defaults RestartConfig) RestartConfig {
	out := defaults
	if override == nil {
		return out
	}
	if override.InitialDelayMs > 0 {
		out.InitialDelayMs = override.InitialDelayMs
	}
	if override.Multiplier > 0 {
		out.Multiplier = override.Multiplier
	}
	if override.MaxDelayMs > 0 {
		out.MaxDelayMs = override.MaxDelayMs
	}
	if override.StableResetMs > 0 {
		out.StableResetMs = override.StableResetMs
	}
	return out
}

func expandMap(exp *stringExpander, path string, values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = exp.expand(path+"."+key, value)
	}
	return out
}

func validateHTTPURL(rawURL, path string, errs *ValidationError) {
	if rawURL == "" {
		return
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		errs.Add(path, "invalid_url", "must be an absolute http or https URL")
	}
}

func validateCwd(cwd, path string, errs *ValidationError) {
	if cwd == "" {
		return
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		errs.Add(path, "invalid_cwd", "cwd does not exist or is not a directory")
	}
}
