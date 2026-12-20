package upstream

import (
	"context"
	"sort"
	"sync"

	"mcpproxy/internal/config"
)

// Manager owns the per-server runners.
type Manager struct {
	mu            sync.RWMutex
	runners       map[string]*InstanceRunner
	hooks         Coordinator
	clientVersion string
}

// NewManager creates an upstream manager.
func NewManager(hooks Coordinator, clientVersion string) *Manager {
	return &Manager{
		runners:       make(map[string]*InstanceRunner),
		hooks:         hooks,
		clientVersion: clientVersion,
	}
}

// Get returns the runner for name.
func (m *Manager) Get(name string) (*InstanceRunner, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	runner, ok := m.runners[name]
	return runner, ok
}

// EnsureRunner returns the existing runner or creates a new one for effective.
func (m *Manager) EnsureRunner(effective config.EffectiveServerConfig) (*InstanceRunner, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if runner, ok := m.runners[effective.Name]; ok {
		return runner, false
	}
	runner := NewRunner(effective, m.hooks, m.clientVersion)
	m.runners[effective.Name] = runner
	return runner, true
}

// Remove detaches and returns the runner for name.
func (m *Manager) Remove(name string) *InstanceRunner {
	m.mu.Lock()
	defer m.mu.Unlock()
	runner := m.runners[name]
	delete(m.runners, name)
	return runner
}

// Runners returns all runners sorted by server name.
func (m *Manager) Runners() []*InstanceRunner {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*InstanceRunner, 0, len(m.runners))
	for _, runner := range m.runners {
		out = append(out, runner)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// StopAll shuts down every runner in parallel.
func (m *Manager) StopAll(ctx context.Context) {
	runners := m.Runners()
	var wg sync.WaitGroup
	for _, runner := range runners {
		wg.Add(1)
		go func(r *InstanceRunner) {
			defer wg.Done()
			_ = r.Shutdown(ctx)
		}(runner)
	}
	wg.Wait()
}
