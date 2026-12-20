package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// InitCache stores the upstream Legacy InitializeResult and its capability
// fingerprint. Raw is never mutated after creation.
type InitCache struct {
	Raw              json.RawMessage
	NegotiatedLegacy string
	Fingerprint      [32]byte
	Capabilities     map[string]json.RawMessage
}

// DiscoverCache stores a Modern server/discover result.
type DiscoverCache struct {
	Raw               json.RawMessage
	SupportedVersions []string
	Capabilities      map[string]json.RawMessage
	ServerInfo        json.RawMessage
	Instructions      string
}

// BuildInitCache validates a Legacy InitializeResult, computes its fingerprint
// and extracts capabilities.
func BuildInitCache(rawResult json.RawMessage, fallbackVersion string) (*InitCache, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawResult, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("initialize result must be a JSON object")
	}
	negotiated := fallbackVersion
	if rawVersion, ok := fields["protocolVersion"]; ok {
		if err := json.Unmarshal(rawVersion, &negotiated); err != nil || negotiated == "" {
			return nil, fmt.Errorf("initialize result protocolVersion must be a string")
		}
	}
	if !IsSupportedLegacy(negotiated) {
		return nil, fmt.Errorf("upstream negotiated unsupported legacy protocol version %q", negotiated)
	}
	capabilities, err := capabilitiesFromResult(fields)
	if err != nil {
		return nil, err
	}
	fingerprint, err := FingerprintJSON(rawResult)
	if err != nil {
		return nil, err
	}
	return &InitCache{
		Raw:              cloneRaw(rawResult),
		NegotiatedLegacy: negotiated,
		Fingerprint:      fingerprint,
		Capabilities:     capabilities,
	}, nil
}

func capabilitiesFromResult(fields map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	rawCaps, ok := fields["capabilities"]
	if !ok || bytes.Equal(bytes.TrimSpace(rawCaps), []byte("null")) {
		return map[string]json.RawMessage{}, nil
	}
	var caps map[string]json.RawMessage
	if err := json.Unmarshal(rawCaps, &caps); err != nil || caps == nil {
		return nil, fmt.Errorf("capabilities must be a JSON object")
	}
	return caps, nil
}

// FingerprintJSON normalizes a JSON document (sorted keys, no extra
// whitespace) and hashes it with SHA-256.
func FingerprintJSON(raw json.RawMessage) ([32]byte, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return [32]byte{}, fmt.Errorf("normalize JSON: %w", err)
	}
	normalized, err := json.Marshal(value)
	if err != nil {
		return [32]byte{}, fmt.Errorf("normalize JSON: %w", err)
	}
	return sha256.Sum256(normalized), nil
}

// FingerprintHex returns the hex form of the capability fingerprint.
func (c *InitCache) FingerprintHex() string {
	return hex.EncodeToString(c.Fingerprint[:])
}

// HasCapability reports whether the upstream declared a capability object.
func (c *InitCache) HasCapability(name string) bool {
	if c == nil {
		return false
	}
	raw, ok := c.Capabilities[name]
	if !ok {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("false"))
}

// RewriteInitializeResponse builds a downstream initialize response from the
// cached upstream result, replacing only id and protocolVersion.
func RewriteInitializeResponse(cache *InitCache, downstreamID json.RawMessage, requestedVersion string) (*Message, error) {
	if cache == nil {
		return nil, errors.New("missing initialize cache")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(cache.Raw, &fields); err != nil || fields == nil {
		return nil, errors.New("cached initialize result is invalid")
	}
	negotiated := NegotiateLegacyVersion(requestedVersion)
	fields["protocolVersion"] = mustMarshal(negotiated)
	result, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode initialize result: %w", err)
	}
	return NewResultResponse(downstreamID, result), nil
}

// BuildLegacyInitializeParams builds the fixed proxy client initialize params.
func BuildLegacyInitializeParams(protocolVersion, clientVersion string) json.RawMessage {
	params := map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"roots":       map[string]any{"listChanged": false},
			"sampling":    map[string]any{},
			"elicitation": map[string]any{},
		},
		"clientInfo": map[string]any{"name": "MCPProxy", "version": clientVersion},
	}
	return mustMarshal(params)
}

// BuildModernDiscoverParams builds params for a Modern server/discover probe.
func BuildModernDiscoverParams(clientVersion string) json.RawMessage {
	params := map[string]any{
		"_meta": map[string]any{
			MetaKeyProtocolVersion:    VersionModern,
			MetaKeyClientInfo:         map[string]any{"name": "MCPProxy", "version": clientVersion},
			MetaKeyClientCapabilities: map[string]any{},
		},
	}
	return mustMarshal(params)
}

// ParseDiscoverResult validates a DiscoverResult and extracts its fields.
func ParseDiscoverResult(raw json.RawMessage) (*DiscoverCache, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("discover result must be a JSON object")
	}
	rawVersions, ok := fields["supportedVersions"]
	if !ok {
		return nil, errors.New("discover result missing supportedVersions")
	}
	var supported []string
	if err := json.Unmarshal(rawVersions, &supported); err != nil || supported == nil {
		return nil, errors.New("discover result supportedVersions must be an array of strings")
	}
	caps, err := capabilitiesFromResult(fields)
	if err != nil {
		return nil, err
	}
	cache := &DiscoverCache{
		Raw:               cloneRaw(raw),
		SupportedVersions: supported,
		Capabilities:      caps,
		ServerInfo:        cloneRaw(fields["serverInfo"]),
	}
	if rawInstructions, ok := fields["instructions"]; ok {
		_ = json.Unmarshal(rawInstructions, &cache.Instructions)
	}
	return cache, nil
}

// SupportsModern reports whether a DiscoverResult lists 2026-07-28.
func (d *DiscoverCache) SupportsModern() bool {
	if d == nil {
		return false
	}
	for _, version := range d.SupportedVersions {
		if version == VersionModern {
			return true
		}
	}
	return false
}

// SupportsVersion reports whether the discover result lists version.
func (d *DiscoverCache) SupportsVersion(version string) bool {
	if d == nil {
		return false
	}
	for _, candidate := range d.SupportedVersions {
		if candidate == version {
			return true
		}
	}
	return false
}

// ExtractSupportedVersionsFromError checks whether errData carries an
// UnsupportedProtocolVersionData-style supported list.
func ExtractSupportedVersionsFromError(errData json.RawMessage) []string {
	if len(errData) == 0 {
		return nil
	}
	var data UnsupportedProtocolVersionData
	if err := json.Unmarshal(errData, &data); err != nil {
		return nil
	}
	return data.Supported
}
