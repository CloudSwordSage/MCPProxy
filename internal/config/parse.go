package config

import (
	"encoding/json"
	"regexp"
	"sort"
)

var serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var allowedTopLevel = map[string]struct{}{
	"listen": {}, "defaults": {}, "servers": {},
}

var allowedListen = map[string]struct{}{"port": {}}

var allowedDefaults = map[string]struct{}{
	"startTimeoutMs": {}, "handshakeTimeoutMs": {}, "requestTimeoutMs": {}, "restart": {},
}

var allowedRestart = map[string]struct{}{
	"initialDelayMs": {}, "multiplier": {}, "maxDelayMs": {}, "stableResetMs": {},
}

// Parse strictly decodes and structurally validates a configuration document.
// Environment expansion and filesystem checks happen in ExpandAll.
func Parse(data []byte) (*Config, *ValidationError) {
	errs := &ValidationError{}
	if !json.Valid(data) {
		errs.Add("", "invalid_json", "configuration must be valid JSON")
		return nil, errs
	}
	if err := checkDuplicateJSONKeys(data); err != nil {
		errs.Add("", "invalid_json", err.Error())
		return nil, errs
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil || root == nil {
		errs.Add("", "invalid_type", "configuration must be a JSON object")
		return nil, errs
	}
	rejectUnknown(root, allowedTopLevel, "", errs)
	cfg := &Config{
		Listen:   parseListen(root, errs),
		Defaults: parseDefaults(root, errs),
		Servers:  parseServers(root, errs),
	}
	if !errs.isEmpty() {
		sortErrors(errs)
		return nil, errs
	}
	cfg.Normalize()
	return cfg, nil
}

func sortErrors(errs *ValidationError) {
	sort.SliceStable(errs.Errors, func(i, j int) bool {
		if errs.Errors[i].Path == errs.Errors[j].Path {
			return errs.Errors[i].Message < errs.Errors[j].Message
		}
		return errs.Errors[i].Path < errs.Errors[j].Path
	})
}

func parseListen(root map[string]json.RawMessage, errs *ValidationError) ListenConfig {
	listen := ListenConfig{Port: DefaultListenPort}
	raw, ok := root["listen"]
	if !ok {
		return listen
	}
	obj, ok := decodeObject(raw, "listen", errs)
	if !ok {
		return listen
	}
	rejectUnknown(obj, allowedListen, "listen", errs)
	rawPort, ok := obj["port"]
	if !ok {
		return listen
	}
	port, valid := decodeInt(rawPort, "listen.port", errs)
	if !valid {
		return listen
	}
	if port < 1 || port > 65535 {
		errs.Add("listen.port", "out_of_range", "must be between 1 and 65535")
		return listen
	}
	listen.Port = port
	return listen
}

func parseDefaults(root map[string]json.RawMessage, errs *ValidationError) DefaultsConfig {
	var defaults DefaultsConfig
	raw, ok := root["defaults"]
	if !ok {
		return defaults
	}
	obj, ok := decodeObject(raw, "defaults", errs)
	if !ok {
		return defaults
	}
	rejectUnknown(obj, allowedDefaults, "defaults", errs)
	defaults.StartTimeoutMs = parsePositiveField(obj, "startTimeoutMs", "defaults.startTimeoutMs", errs)
	defaults.HandshakeTimeoutMs = parsePositiveField(obj, "handshakeTimeoutMs", "defaults.handshakeTimeoutMs", errs)
	if rawTimeout, ok := obj["requestTimeoutMs"]; ok {
		value, valid := decodeInt(rawTimeout, "defaults.requestTimeoutMs", errs)
		if valid && value < 0 {
			errs.Add("defaults.requestTimeoutMs", "out_of_range", "must be 0 or greater")
		} else if valid {
			defaults.RequestTimeoutMs = value
		}
	}
	if rawRestart, ok := obj["restart"]; ok {
		if restart, valid := parseRestartObject(rawRestart, "defaults.restart", errs); valid {
			defaults.Restart = restart
		}
	}
	checkRestartBounds(defaults.Restart, "defaults.restart", errs)
	return defaults
}

func parsePositiveField(obj map[string]json.RawMessage, key, path string, errs *ValidationError) int {
	raw, ok := obj[key]
	if !ok {
		return 0
	}
	value, valid := decodeInt(raw, path, errs)
	if !valid {
		return 0
	}
	if value <= 0 {
		errs.Add(path, "out_of_range", "must be greater than 0")
		return 0
	}
	return value
}

func parseRestartObject(raw json.RawMessage, path string, errs *ValidationError) (RestartConfig, bool) {
	var restart RestartConfig
	obj, ok := decodeObject(raw, path, errs)
	if !ok {
		return restart, false
	}
	rejectUnknown(obj, allowedRestart, path, errs)
	if rawInitial, ok := obj["initialDelayMs"]; ok {
		value, valid := decodeInt(rawInitial, path+".initialDelayMs", errs)
		if valid && value <= 0 {
			errs.Add(path+".initialDelayMs", "out_of_range", "must be greater than 0")
		} else if valid {
			restart.InitialDelayMs = value
		}
	}
	if rawMultiplier, ok := obj["multiplier"]; ok {
		value, valid := decodeFloat(rawMultiplier, path+".multiplier", errs)
		if valid && value < 1 {
			errs.Add(path+".multiplier", "out_of_range", "must be 1 or greater")
		} else if valid {
			restart.Multiplier = value
		}
	}
	restart.MaxDelayMs = parsePositiveField(obj, "maxDelayMs", path+".maxDelayMs", errs)
	restart.StableResetMs = parsePositiveField(obj, "stableResetMs", path+".stableResetMs", errs)
	checkRestartBounds(restart, path, errs)
	return restart, true
}

func checkRestartBounds(restart RestartConfig, path string, errs *ValidationError) {
	initial := restart.InitialDelayMs
	if initial == 0 {
		initial = DefaultRestartInitialDelay
	}
	if restart.MaxDelayMs > 0 && restart.MaxDelayMs < initial {
		errs.Add(path+".maxDelayMs", "out_of_range", "must be greater than or equal to initialDelayMs")
	}
}

func parseServers(root map[string]json.RawMessage, errs *ValidationError) map[string]ServerConfig {
	servers := map[string]ServerConfig{}
	raw, ok := root["servers"]
	if !ok {
		return servers
	}
	obj, ok := decodeObject(raw, "servers", errs)
	if !ok {
		return servers
	}
	for name, rawServer := range obj {
		path := "servers." + name
		if !serverNamePattern.MatchString(name) {
			errs.Add(path, "invalid_name", "server name must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
			continue
		}
		server, valid := parseServer(rawServer, path, errs)
		if valid {
			servers[name] = server
		}
	}
	return servers
}
