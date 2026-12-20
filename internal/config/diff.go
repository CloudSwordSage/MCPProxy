package config

import "sort"

// ConfigDiff captures the semantic difference between two validated configs.
// Runtime state (running vs stopped) is applied by the core engine.
type ConfigDiff struct {
	PortChanged      bool
	OldPort          int
	NewPort          int
	Added            []string
	Removed          []string
	Enabled          []string
	Disabled         []string
	Modified         []string
	InactiveModified []string
}

// DiffConfig compares old and new template/effective configuration pairs.
func DiffConfig(oldCfg Config, oldEffective map[string]EffectiveServerConfig, newCfg Config, newEffective map[string]EffectiveServerConfig) ConfigDiff {
	diff := ConfigDiff{
		OldPort: oldCfg.Listen.Port,
		NewPort: newCfg.Listen.Port,
	}
	diff.PortChanged = diff.OldPort != diff.NewPort
	for name, oldServer := range oldCfg.Servers {
		newServer, exists := newCfg.Servers[name]
		if !exists {
			diff.Removed = append(diff.Removed, name)
			continue
		}
		if oldServer.Disabled && !newServer.Disabled {
			diff.Enabled = append(diff.Enabled, name)
			continue
		}
		if !oldServer.Disabled && newServer.Disabled {
			diff.Disabled = append(diff.Disabled, name)
			continue
		}
		if !behaviorChanged(oldEffective[name], newEffective[name]) {
			continue
		}
		if newServer.Disabled {
			diff.InactiveModified = append(diff.InactiveModified, name)
		} else {
			diff.Modified = append(diff.Modified, name)
		}
	}
	for name := range newCfg.Servers {
		if _, exists := oldCfg.Servers[name]; !exists {
			diff.Added = append(diff.Added, name)
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Removed)
	sort.Strings(diff.Enabled)
	sort.Strings(diff.Disabled)
	sort.Strings(diff.Modified)
	sort.Strings(diff.InactiveModified)
	return diff
}

func behaviorChanged(oldCfg, newCfg EffectiveServerConfig) bool {
	if oldCfg.Transport != newCfg.Transport || oldCfg.Protocol != newCfg.Protocol {
		return true
	}
	if oldCfg.StartTimeoutMs != newCfg.StartTimeoutMs ||
		oldCfg.HandshakeTimeoutMs != newCfg.HandshakeTimeoutMs ||
		oldCfg.RequestTimeoutMs != newCfg.RequestTimeoutMs ||
		oldCfg.Restart != newCfg.Restart {
		return true
	}
	if oldCfg.Command != newCfg.Command || oldCfg.Cwd != newCfg.Cwd || oldCfg.URL != newCfg.URL {
		return true
	}
	if !stringSliceEqual(oldCfg.Args, newCfg.Args) {
		return true
	}
	return !stringMapEqual(oldCfg.Env, newCfg.Env) || !stringMapEqual(oldCfg.Headers, newCfg.Headers)
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func stringMapEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}
