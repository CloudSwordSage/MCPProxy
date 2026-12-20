package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Manager owns the on-disk configuration path and the most recently loaded or
// saved configuration state. It never watches the file externally.
type Manager struct {
	mu        sync.Mutex
	path      string
	lookup    EnvLookup
	template  Config
	effective map[string]EffectiveServerConfig
}

// ResolvePath returns the explicit path when provided, otherwise the default
// user configuration directory path for this platform.
func ResolvePath(explicit string) (string, error) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", fmt.Errorf("resolve config path: %w", err)
		}
		return abs, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(dir, "MCPProxy", "config.json"), nil
}

// NewManager creates a config manager for path.
func NewManager(path string, lookup EnvLookup) *Manager {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return &Manager{path: path, lookup: lookup}
}

// Path returns the configuration file path.
func (m *Manager) Path() string { return m.path }

// CloneConfig returns a deep copy of cfg.
func CloneConfig(cfg Config) Config {
	out := Config{
		Listen:   cfg.Listen,
		Defaults: cfg.Defaults,
		Servers:  make(map[string]ServerConfig, len(cfg.Servers)),
	}
	if cfg.Defaults.Restart != (RestartConfig{}) {
		out.Defaults.Restart = cfg.Defaults.Restart
	}
	for name, server := range cfg.Servers {
		out.Servers[name] = cloneServer(server)
	}
	return out
}

func cloneServer(server ServerConfig) ServerConfig {
	out := server
	out.Args = append([]string(nil), server.Args...)
	out.Env = cloneStringMap(server.Env)
	out.Headers = cloneStringMap(server.Headers)
	out.StartTimeoutMs = cloneIntPtr(server.StartTimeoutMs)
	out.HandshakeTimeoutMs = cloneIntPtr(server.HandshakeTimeoutMs)
	out.RequestTimeoutMs = cloneIntPtr(server.RequestTimeoutMs)
	if server.Restart != nil {
		restart := *server.Restart
		out.Restart = &restart
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func cloneIntPtr(in *int) *int {
	if in == nil {
		return nil
	}
	value := *in
	return &value
}

// LoadOrCreate reads and validates the configuration file, generating the
// default document first when the file does not exist.
func (m *Manager) LoadOrCreate() (Config, map[string]EffectiveServerConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		data, err = m.createDefault()
		if err != nil {
			return Config{}, nil, err
		}
	} else if err != nil {
		return Config{}, nil, fmt.Errorf("read config %s: %w", m.path, err)
	}
	template, effective, err := m.parseAndExpand(data)
	if err != nil {
		return Config{}, nil, err
	}
	m.template = CloneConfig(template)
	m.effective = effective
	return template, effective, nil
}

func (m *Manager) createDefault() ([]byte, error) {
	document := map[string]any{
		"listen":  map[string]any{"port": DefaultListenPort},
		"servers": map[string]any{},
	}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode default config: %w", err)
	}
	data = append(data, '\n')
	cfg := DefaultConfig()
	effective, verifyErr := ExpandAll(&cfg, m.lookup)
	if verifyErr != nil {
		return nil, verifyErr
	}
	if err := WriteTemplateAtomic(m.path, data); err != nil {
		return nil, err
	}
	m.template = cfg
	m.effective = effective
	return data, nil
}

func (m *Manager) parseAndExpand(data []byte) (Config, map[string]EffectiveServerConfig, error) {
	template, validationErr := Parse(data)
	if validationErr != nil {
		return Config{}, nil, validationErr
	}
	effective, expandErr := ExpandAll(template, m.lookup)
	if expandErr != nil {
		return Config{}, nil, expandErr
	}
	return *template, effective, nil
}

// Validate performs structural validation, defaults merging and environment
// expansion for a candidate configuration without touching disk.
func (m *Manager) Validate(candidate Config) (Config, map[string]EffectiveServerConfig, *ValidationError) {
	return ValidateConfig(candidate, m.lookup)
}

// WriteTemplateFile atomically writes the configuration template to disk.
func (m *Manager) WriteTemplateFile(cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	return WriteTemplateAtomic(m.path, data)
}

// WriteTemplateAtomic writes data to a temporary file in the same directory,
// syncs it and atomically renames it over path.
func WriteTemplateAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary config file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrPermission) {
		cleanup()
		return fmt.Errorf("set config permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temporary config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temporary config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temporary config file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace config file: %w", err)
	}
	return nil
}

// Commit stores the successfully applied configuration as current.
func (m *Manager) Commit(template Config, effective map[string]EffectiveServerConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.template = CloneConfig(template)
	m.effective = effective
}

// Current returns a deep copy of the current template and effective configs.
func (m *Manager) Current() (Config, map[string]EffectiveServerConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	effective := make(map[string]EffectiveServerConfig, len(m.effective))
	for name, value := range m.effective {
		effective[name] = value
	}
	return CloneConfig(m.template), effective
}
