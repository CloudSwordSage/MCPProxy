package config

import (
	"encoding/json"
	"strings"
)

var allowedServerFields = map[string]struct{}{
	"transport": {}, "protocol": {}, "disabled": {},
	"command": {}, "args": {}, "env": {}, "cwd": {},
	"url": {}, "headers": {},
	"startTimeoutMs": {}, "handshakeTimeoutMs": {}, "requestTimeoutMs": {}, "restart": {},
}

var reservedHeaders = map[string]struct{}{
	"host": {}, "content-type": {}, "accept": {}, "content-length": {},
	"transfer-encoding": {}, "connection": {}, "mcp-protocol-version": {}, "mcp-session-id": {},
}

// IsReservedHeader reports whether name is a protocol-reserved request header
// that user configuration must not override.
func IsReservedHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if _, ok := reservedHeaders[lower]; ok {
		return true
	}
	return strings.HasPrefix(lower, "mcp-")
}

func parseServer(raw json.RawMessage, path string, errs *ValidationError) (ServerConfig, bool) {
	before := len(errs.Errors)
	obj, ok := decodeObject(raw, path, errs)
	if !ok {
		return ServerConfig{}, false
	}
	rejectUnknown(obj, allowedServerFields, path, errs)
	var server ServerConfig
	server.Transport = parseTransport(obj, path, errs)
	server.Protocol = parseProtocol(obj, path, errs)
	parseServerCommon(obj, path, errs, &server)
	switch server.Transport {
	case TransportStdio:
		parseStdioFields(obj, path, errs, &server)
		rejectCrossFields(obj, path, errs, TransportStdio, []string{"url", "headers"})
	case TransportHTTP:
		parseHTTPFields(obj, path, errs, &server)
		rejectCrossFields(obj, path, errs, TransportHTTP, []string{"command", "args", "env", "cwd"})
	}
	return server, len(errs.Errors) == before
}

func parseTransport(obj map[string]json.RawMessage, path string, errs *ValidationError) string {
	raw, ok := obj["transport"]
	if !ok {
		errs.Add(path+".transport", "required", "is required")
		return ""
	}
	value, valid := decodeString(raw, path+".transport", errs)
	if !valid {
		return ""
	}
	if value != TransportStdio && value != TransportHTTP {
		errs.Add(path+".transport", "invalid_value", "must be stdio or http")
		return ""
	}
	return value
}

func parseProtocol(obj map[string]json.RawMessage, path string, errs *ValidationError) string {
	protocol := ProtocolAuto
	raw, ok := obj["protocol"]
	if !ok {
		return protocol
	}
	value, valid := decodeString(raw, path+".protocol", errs)
	if !valid {
		return protocol
	}
	switch value {
	case ProtocolAuto, ProtocolModern, ProtocolLegacy20251125, ProtocolLegacy20250618, ProtocolLegacy20250326:
		return value
	case ProtocolRejected20241105:
		errs.Add(path+".protocol", "unsupported_protocol", "protocol 2024-11-05 (HTTP+SSE) is not supported")
		return protocol
	default:
		errs.Add(path+".protocol", "invalid_value", "must be one of auto, 2026-07-28, 2025-11-25, 2025-06-18, 2025-03-26")
		return protocol
	}
}

func parseServerCommon(obj map[string]json.RawMessage, path string, errs *ValidationError, server *ServerConfig) {
	if raw, ok := obj["disabled"]; ok {
		if value, valid := decodeBool(raw, path+".disabled", errs); valid {
			server.Disabled = value
		}
	}
	server.StartTimeoutMs = parseOptionalPositive(obj, "startTimeoutMs", path+".startTimeoutMs", errs)
	server.HandshakeTimeoutMs = parseOptionalPositive(obj, "handshakeTimeoutMs", path+".handshakeTimeoutMs", errs)
	if raw, ok := obj["requestTimeoutMs"]; ok {
		value, valid := decodeInt(raw, path+".requestTimeoutMs", errs)
		if valid && value < 0 {
			errs.Add(path+".requestTimeoutMs", "out_of_range", "must be 0 or greater")
		} else if valid {
			server.RequestTimeoutMs = &value
		}
	}
	if raw, ok := obj["restart"]; ok {
		if restart, valid := parseRestartObject(raw, path+".restart", errs); valid {
			server.Restart = &restart
		}
	}
}

func parseOptionalPositive(obj map[string]json.RawMessage, key, path string, errs *ValidationError) *int {
	raw, ok := obj[key]
	if !ok {
		return nil
	}
	value, valid := decodeInt(raw, path, errs)
	if !valid {
		return nil
	}
	if value <= 0 {
		errs.Add(path, "out_of_range", "must be greater than 0")
		return nil
	}
	return &value
}

func rejectCrossFields(obj map[string]json.RawMessage, path string, errs *ValidationError, transport string, fields []string) {
	for _, field := range fields {
		if _, present := obj[field]; present {
			errs.Add(path+"."+field, "cross_transport_field", "not allowed for "+transport+" transport")
		}
	}
}

func parseStdioFields(obj map[string]json.RawMessage, path string, errs *ValidationError, server *ServerConfig) {
	rawCommand, ok := obj["command"]
	if !ok {
		errs.Add(path+".command", "required", "is required for stdio transport")
	} else if command, valid := decodeString(rawCommand, path+".command", errs); valid {
		if strings.TrimSpace(command) == "" {
			errs.Add(path+".command", "empty_value", "must not be empty")
		} else {
			server.Command = command
		}
	}
	if rawArgs, ok := obj["args"]; ok {
		server.Args = parseStringArray(rawArgs, path+".args", errs)
	}
	if rawEnv, ok := obj["env"]; ok {
		server.Env = parseEnvMap(rawEnv, path+".env", errs)
	}
	if rawCwd, ok := obj["cwd"]; ok {
		if cwd, valid := decodeString(rawCwd, path+".cwd", errs); valid {
			server.Cwd = cwd
		}
	}
}

func parseHTTPFields(obj map[string]json.RawMessage, path string, errs *ValidationError, server *ServerConfig) {
	rawURL, ok := obj["url"]
	if !ok {
		errs.Add(path+".url", "required", "is required for http transport")
	} else if value, valid := decodeString(rawURL, path+".url", errs); valid {
		if strings.TrimSpace(value) == "" {
			errs.Add(path+".url", "empty_value", "must not be empty")
		} else {
			server.URL = value
		}
	}
	if rawHeaders, ok := obj["headers"]; ok {
		headers, valid := decodeStringMap(rawHeaders, path+".headers", errs)
		if valid {
			validateHeaders(headers, path+".headers", errs)
		}
		server.Headers = headers
	}
}

func parseStringArray(raw json.RawMessage, path string, errs *ValidationError) []string {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be an array of strings")
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		errs.Add(path, "invalid_type", "must be an array of strings")
		return nil
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		value, valid := decodeString(item, path+"["+itoa(i)+"]", errs)
		if valid {
			out = append(out, value)
		}
	}
	return out
}

func parseEnvMap(raw json.RawMessage, path string, errs *ValidationError) map[string]string {
	values, valid := decodeStringMap(raw, path, errs)
	if !valid {
		return nil
	}
	for key := range values {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			errs.Add(path+"."+key, "invalid_env_key", "environment variable name must not be empty or contain '=' or NUL")
		}
	}
	return values
}

func validateHeaders(headers map[string]string, path string, errs *ValidationError) {
	for name, value := range headers {
		fieldPath := path + "." + name
		if name == "" || !isHeaderNameToken(name) {
			errs.Add(fieldPath, "invalid_header_name", "header name contains invalid characters")
			continue
		}
		if IsReservedHeader(name) {
			errs.Add(fieldPath, "reserved_header", "header is reserved for the MCP protocol")
			continue
		}
		if hasInvalidHeaderValue(value) {
			errs.Add(fieldPath, "invalid_header_value", "header value contains control characters")
		}
	}
}

func isHeaderNameToken(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return name != ""
}

func hasInvalidHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return true
		}
	}
	return false
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
