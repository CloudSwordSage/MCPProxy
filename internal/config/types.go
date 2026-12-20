// Package config implements MCPProxy's strict JSON configuration model,
// environment expansion, validation, atomic persistence and diffing.
package config

import (
	"fmt"
	"sort"
	"strings"

	"mcpproxy/internal/redact"
)

const (
	// DefaultListenPort is the loopback port used when listen.port is omitted.
	DefaultListenPort = 8765

	DefaultStartTimeoutMs       = 30000
	DefaultHandshakeTimeoutMs   = 30000
	DefaultRequestTimeoutMs     = 0
	DefaultRestartInitialDelay  = 1000
	DefaultRestartMultiplier    = 2.0
	DefaultRestartMaxDelayMs    = 30000
	DefaultRestartStableResetMs = 60000

	TransportStdio = "stdio"
	TransportHTTP  = "http"

	ProtocolAuto             = "auto"
	ProtocolModern           = "2026-07-28"
	ProtocolLegacy20251125   = "2025-11-25"
	ProtocolLegacy20250618   = "2025-06-18"
	ProtocolLegacy20250326   = "2025-03-26"
	ProtocolRejected20241105 = "2024-11-05"
)

// Config mirrors the strict top-level JSON document. Servers keep template
// values (for example "${VAR}") as written on disk.
type Config struct {
	Listen   ListenConfig            `json:"listen"`
	Defaults DefaultsConfig          `json:"defaults"`
	Servers  map[string]ServerConfig `json:"servers"`
}

// ListenConfig configures the mandatory loopback listener.
type ListenConfig struct {
	Port int `json:"port"`
}

// DefaultsConfig holds process-wide defaults inherited by servers.
type DefaultsConfig struct {
	StartTimeoutMs     int           `json:"startTimeoutMs"`
	HandshakeTimeoutMs int           `json:"handshakeTimeoutMs"`
	RequestTimeoutMs   int           `json:"requestTimeoutMs"`
	Restart            RestartConfig `json:"restart"`
}

// RestartConfig controls exponential restart backoff. Zero values allow
// partial overrides to inherit from the parent defaults.
type RestartConfig struct {
	InitialDelayMs int     `json:"initialDelayMs"`
	Multiplier     float64 `json:"multiplier"`
	MaxDelayMs     int     `json:"maxDelayMs"`
	StableResetMs  int     `json:"stableResetMs"`
}

// ServerConfig describes one upstream server. Nil pointer overrides mean the
// value is inherited from DefaultsConfig; an explicit zero request timeout
// means "no limit".
type ServerConfig struct {
	Transport string            `json:"transport"`
	Protocol  string            `json:"protocol,omitempty"`
	Disabled  bool              `json:"disabled,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`

	StartTimeoutMs     *int           `json:"startTimeoutMs,omitempty"`
	HandshakeTimeoutMs *int           `json:"handshakeTimeoutMs,omitempty"`
	RequestTimeoutMs   *int           `json:"requestTimeoutMs,omitempty"`
	Restart            *RestartConfig `json:"restart,omitempty"`
}

// EffectiveServerConfig is the validated, defaults-merged, expansion-applied
// view of a server. Expanded values stay in memory only.
type EffectiveServerConfig struct {
	Name               string
	Transport          string
	Protocol           string
	Disabled           bool
	Command            string
	Args               []string
	Env                map[string]string
	Cwd                string
	URL                string
	Headers            map[string]string
	StartTimeoutMs     int
	HandshakeTimeoutMs int
	RequestTimeoutMs   int
	Restart            RestartConfig
	secrets            []string
}

// FieldError is a structured validation error addressable to a JSON path.
type FieldError struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidationError aggregates one or more field errors.
type ValidationError struct {
	Errors []FieldError `json:"errors"`
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Errors))
	for _, item := range e.Errors {
		if item.Path == "" {
			parts = append(parts, item.Message)
			continue
		}
		parts = append(parts, item.Path+": "+item.Message)
	}
	return strings.Join(parts, "; ")
}

// Add appends a field error to the aggregate.
func (e *ValidationError) Add(path, code, message string) {
	e.Errors = append(e.Errors, FieldError{Path: path, Code: code, Message: message})
}

func (e *ValidationError) isEmpty() bool { return e == nil || len(e.Errors) == 0 }

// DefaultConfig returns the minimal configuration written on first start.
func DefaultConfig() Config {
	return Config{
		Listen:   ListenConfig{Port: DefaultListenPort},
		Defaults: DefaultDefaults(),
		Servers:  map[string]ServerConfig{},
	}
}

// DefaultDefaults returns the built-in defaults.
func DefaultDefaults() DefaultsConfig {
	return DefaultsConfig{
		StartTimeoutMs:     DefaultStartTimeoutMs,
		HandshakeTimeoutMs: DefaultHandshakeTimeoutMs,
		RequestTimeoutMs:   DefaultRequestTimeoutMs,
		Restart: RestartConfig{
			InitialDelayMs: DefaultRestartInitialDelay,
			Multiplier:     DefaultRestartMultiplier,
			MaxDelayMs:     DefaultRestartMaxDelayMs,
			StableResetMs:  DefaultRestartStableResetMs,
		},
	}
}

// Normalize fills zero-valued defaults in place.
func (c *Config) Normalize() {
	if c.Listen.Port == 0 {
		c.Listen.Port = DefaultListenPort
	}
	defaults := DefaultDefaults()
	if c.Defaults.StartTimeoutMs == 0 {
		c.Defaults.StartTimeoutMs = defaults.StartTimeoutMs
	}
	if c.Defaults.HandshakeTimeoutMs == 0 {
		c.Defaults.HandshakeTimeoutMs = defaults.HandshakeTimeoutMs
	}
	if c.Defaults.Restart.InitialDelayMs == 0 {
		c.Defaults.Restart.InitialDelayMs = defaults.Restart.InitialDelayMs
	}
	if c.Defaults.Restart.Multiplier == 0 {
		c.Defaults.Restart.Multiplier = defaults.Restart.Multiplier
	}
	if c.Defaults.Restart.MaxDelayMs == 0 {
		c.Defaults.Restart.MaxDelayMs = defaults.Restart.MaxDelayMs
	}
	if c.Defaults.Restart.StableResetMs == 0 {
		c.Defaults.Restart.StableResetMs = defaults.Restart.StableResetMs
	}
	if c.Servers == nil {
		c.Servers = map[string]ServerConfig{}
	}
	for name, server := range c.Servers {
		if server.Protocol == "" {
			server.Protocol = ProtocolAuto
		}
		c.Servers[name] = server
	}
}

// Sanitize removes expanded secret values from text and redacts sensitive
// key/value forms. It never panics on empty input.
func (e EffectiveServerConfig) Sanitize(text string) string {
	out := redact.Text(text)
	secrets := append([]string(nil), e.secrets...)
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		if len(secret) < 4 {
			continue
		}
		out = strings.ReplaceAll(out, secret, redact.Placeholder)
	}
	return out
}

// Secrets returns a copy of the expanded secret fragments collected while
// expanding environment references. Used by tests and sanitizers.
func (e EffectiveServerConfig) Secrets() []string {
	return append([]string(nil), e.secrets...)
}

func formatPath(parts ...string) string {
	return strings.Join(parts, ".")
}

func serverPath(name string, parts ...string) string {
	all := append([]string{"servers", name}, parts...)
	return fmt.Sprintf("%s", formatPath(all...))
}
