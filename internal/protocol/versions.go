// Package protocol implements MCP version constants, JSON-RPC message
// handling, Modern header validation, initialization caching, request ID and
// progress token mapping, and subscription/log level routing primitives.
package protocol

// Protocol versions supported by MCPProxy.
const (
	VersionModern          = "2026-07-28"
	VersionLegacyLatest    = "2025-11-25"
	VersionLegacy20250618  = "2025-06-18"
	VersionLegacy20250326  = "2025-03-26"
	VersionLegacyRejected  = "2024-11-05"
	MethodInitialize       = "initialize"
	MethodInitialized      = "notifications/initialized"
	MethodDiscover         = "server/discover"
	MethodSubscriptions    = "subscriptions/listen"
	MethodCancelled        = "notifications/cancelled"
	MethodProgress         = "notifications/progress"
	MethodResourcesUpdated = "notifications/resources/updated"
	MethodMessage          = "notifications/message"
	MethodRootsListChanged = "notifications/roots/list_changed"
	MethodRootsList        = "roots/list"
	MethodSamplingCreate   = "sampling/createMessage"
	MethodElicitation      = "elicitation/create"
)

// Era identifies a protocol generation.
type Era string

const (
	EraLegacy Era = "legacy"
	EraModern Era = "modern"
)

// LegacyVersions lists supported Legacy versions from newest to oldest.
var LegacyVersions = []string{VersionLegacyLatest, VersionLegacy20250618, VersionLegacy20250326}

// SupportedVersions lists all downstream protocol versions from newest to oldest.
var SupportedVersions = []string{VersionModern, VersionLegacyLatest, VersionLegacy20250618, VersionLegacy20250326}

// IsSupportedLegacy reports whether v is one of the supported 2025-era versions.
func IsSupportedLegacy(v string) bool {
	for _, candidate := range LegacyVersions {
		if v == candidate {
			return true
		}
	}
	return false
}

// IsModernOrNewer reports whether a version sorts at or above 2026-07-28.
func IsModernOrNewer(v string) bool {
	return v >= VersionModern
}

// IsSupportedVersion reports whether v is a known supported version.
func IsSupportedVersion(v string) bool {
	if v == VersionModern {
		return true
	}
	return IsSupportedLegacy(v)
}

// EraForVersion returns the era for a supported version.
func EraForVersion(v string) (Era, bool) {
	switch {
	case v == VersionModern:
		return EraModern, true
	case IsSupportedLegacy(v):
		return EraLegacy, true
	default:
		return "", false
	}
}

// NegotiateLegacyVersion returns the downstream Legacy version: the requested
// version when supported, otherwise the newest Legacy version.
func NegotiateLegacyVersion(requested string) string {
	if IsSupportedLegacy(requested) {
		return requested
	}
	return VersionLegacyLatest
}

// ConfigProtocol locks an upstream era. "auto" probes Modern first.
func ConfigProtocolLocksModern(protocol string) bool {
	return protocol == VersionModern
}

// SupportedLegacyForError returns a copy of supported Legacy versions.
func SupportedLegacyForError() []string {
	return append([]string(nil), LegacyVersions...)
}
