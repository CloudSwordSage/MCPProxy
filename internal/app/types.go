// Package app implements the core proxy engine: composition root, config hot
// application, listener lifecycle, snapshot and event coordination.
package app

import (
	"mcpproxy/internal/config"
	"mcpproxy/internal/telemetry"
)

// DefaultAppVersion is reported to upstream servers in clientInfo.
const DefaultAppVersion = "0.1.0"

// ListenStatus describes the loopback listener state.
type ListenStatus struct {
	Port      int    `json:"port"`
	BaseURL   string `json:"baseUrl"`
	Listening bool   `json:"listening"`
	Error     string `json:"error,omitempty"`
}

// AppSnapshot is the full UI-facing snapshot returned by GetSnapshot.
type AppSnapshot struct {
	Config      config.Config                     `json:"config"`
	Listen      ListenStatus                      `json:"listen"`
	Instances   []telemetry.InstanceSnapshot      `json:"instances"`
	Logs        map[string][]telemetry.LogEntry   `json:"logs"`
	Audit       map[string][]telemetry.AuditEntry `json:"audit"`
	Settings    telemetry.Settings                `json:"settings"`
	ConfigError string                            `json:"configError,omitempty"`
}

// SaveResult is the result of SaveConfig / ApplyConfig.
type SaveResult struct {
	OK      bool                `json:"ok"`
	Errors  []config.FieldError `json:"errors,omitempty"`
	Applied bool                `json:"applied"`
	Config  *config.Config      `json:"config,omitempty"`
	Message string              `json:"message,omitempty"`
}

// Options configures Engine construction.
type Options struct {
	ConfigPath    string
	Emitter       telemetry.Emitter
	ClientVersion string
	LookupEnv     config.EnvLookup
}
