package protocol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Standard HTTP header and Modern _meta field names.
const (
	HeaderProtocolVersion = "Mcp-Protocol-Version"
	HeaderSessionID       = "Mcp-Session-Id"
	HeaderMethod          = "Mcp-Method"
	HeaderName            = "Mcp-Name"
	HeaderParamPrefix     = "Mcp-Param-"

	MetaKeyProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	MetaKeyClientInfo         = "io.modelcontextprotocol/clientInfo"
	MetaKeyClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	MetaKeyServerInfo         = "io.modelcontextprotocol/serverInfo"
	MetaKeySubscriptionID     = "io.modelcontextprotocol/subscriptionId"
	MetaKeyLogLevel           = "io.modelcontextprotocol/logLevel"
)

const (
	base64HeaderPrefix = "=?base64?"
	base64HeaderSuffix = "?="
)

func singleHeader(headers http.Header, name string) (string, bool, bool) {
	values := headers.Values(name)
	switch len(values) {
	case 0:
		return "", false, false
	case 1:
		return values[0], true, false
	default:
		return "", true, true
	}
}

// ValidateModernRequest validates a Modern JSON-RPC request or notification
// against the 2026-07-28 HTTP header rules. It returns nil when valid.
func ValidateModernRequest(headers http.Header, msg *Message) *RequestError {
	switch msg.Kind {
	case KindRequest:
		return validateModernCall(headers, msg)
	case KindNotification:
		return validateModernNotification(headers, msg)
	default:
		return NewRequestError(http.StatusBadRequest, CodeInvalidRequest, "Modern endpoints accept only JSON-RPC requests or notifications")
	}
}

func validateModernCall(headers http.Header, msg *Message) *RequestError {
	headerVersion, present, repeated := singleHeader(headers, HeaderProtocolVersion)
	if repeated {
		return headerMismatch("MCP-Protocol-Version header must not be repeated")
	}
	if !present || headerVersion == "" {
		return headerMismatch("MCP-Protocol-Version header is required for Modern requests")
	}
	metaVersion, metaErr := metaProtocolVersionStrict(msg)
	if metaErr != nil {
		return metaErr
	}
	if headerVersion != metaVersion {
		return headerMismatch(fmt.Sprintf("%s header %q does not match _meta %q", "MCP-Protocol-Version", headerVersion, metaVersion))
	}
	if headerVersion != VersionModern {
		return unsupportedVersionRequestError(headerVersion)
	}
	if err := validateModernMethodHeader(headers, msg, true); err != nil {
		return err
	}
	return validateModernNameHeader(headers, msg)
}

func validateModernNotification(headers http.Header, msg *Message) *RequestError {
	headerVersion, headerPresent, repeated := singleHeader(headers, HeaderProtocolVersion)
	if repeated {
		return headerMismatch("MCP-Protocol-Version header must not be repeated")
	}
	metaVersion, metaPresent, metaErr := optionalMetaProtocolVersion(msg)
	if metaErr != nil {
		return metaErr
	}
	if headerPresent && metaPresent && headerVersion != metaVersion {
		return headerMismatch("MCP-Protocol-Version header does not match _meta protocolVersion")
	}
	version := ""
	if headerPresent {
		version = headerVersion
	} else if metaPresent {
		version = metaVersion
	}
	if version != "" && version != VersionModern {
		return unsupportedVersionRequestError(version)
	}
	return validateModernMethodHeader(headers, msg, false)
}

func metaProtocolVersionStrict(msg *Message) (string, *RequestError) {
	meta, ok := msg.MetaObject()
	if !ok {
		return "", NewRequestError(http.StatusBadRequest, CodeInvalidParams, "missing or invalid _meta field "+MetaKeyProtocolVersion)
	}
	raw, ok := meta[MetaKeyProtocolVersion]
	if !ok {
		return "", NewRequestError(http.StatusBadRequest, CodeInvalidParams, "missing or invalid _meta field "+MetaKeyProtocolVersion)
	}
	var version string
	if err := json.Unmarshal(raw, &version); err != nil || version == "" {
		return "", NewRequestError(http.StatusBadRequest, CodeInvalidParams, "missing or invalid _meta field "+MetaKeyProtocolVersion)
	}
	return version, nil
}

func optionalMetaProtocolVersion(msg *Message) (string, bool, *RequestError) {
	meta, ok := msg.MetaObject()
	if !ok {
		return "", false, nil
	}
	raw, ok := meta[MetaKeyProtocolVersion]
	if !ok {
		return "", false, nil
	}
	var version string
	if err := json.Unmarshal(raw, &version); err != nil || version == "" {
		return "", false, NewRequestError(http.StatusBadRequest, CodeInvalidParams, "missing or invalid _meta field "+MetaKeyProtocolVersion)
	}
	return version, true, nil
}

func validateModernMethodHeader(headers http.Header, msg *Message, required bool) *RequestError {
	value, present, repeated := singleHeader(headers, HeaderMethod)
	if repeated {
		return headerMismatch("Mcp-Method header must not be repeated")
	}
	if !present || value == "" {
		if required {
			return headerMismatch("missing required Mcp-Method header")
		}
		return nil
	}
	if value != msg.Method {
		return headerMismatch(fmt.Sprintf("Mcp-Method header value %q does not match method %q", value, msg.Method))
	}
	return nil
}

func validateModernNameHeader(headers http.Header, msg *Message) *RequestError {
	if !MethodRequiresNameHeader(msg.Method) {
		return nil
	}
	value, present, repeated := singleHeader(headers, HeaderName)
	if repeated {
		return headerMismatch("Mcp-Name header must not be repeated")
	}
	if !present {
		return headerMismatch(fmt.Sprintf("missing required Mcp-Name header for method %q", msg.Method))
	}
	decoded, ok := DecodeHeaderValue(value)
	if !ok {
		return headerMismatch("Mcp-Name header contains invalid Base64 encoding")
	}
	name, ok := ExtractNameForHeader(msg.Method, msg)
	if !ok {
		return headerMismatch(fmt.Sprintf("failed to extract name from parameters for method %q", msg.Method))
	}
	if decoded != name {
		return headerMismatch(fmt.Sprintf("Mcp-Name header value %q does not match body value %q", decoded, name))
	}
	return nil
}

func headerMismatch(message string) *RequestError {
	return NewRequestError(http.StatusBadRequest, CodeHeaderMismatch, message)
}

func unsupportedVersionRequestError(requested string) *RequestError {
	data, _ := json.Marshal(UnsupportedProtocolVersionData{Supported: []string{VersionModern}, Requested: requested})
	return &RequestError{
		Status:  http.StatusBadRequest,
		Code:    CodeUnsupportedProtocolVersion,
		Message: fmt.Sprintf("protocol version %q is not supported", requested),
		Data:    data,
	}
}

// MethodRequiresNameHeader reports whether method requires Mcp-Name.
func MethodRequiresNameHeader(method string) bool {
	switch method {
	case "tools/call", "resources/read", "prompts/get":
		return true
	default:
		return false
	}
}

// ExtractNameForHeader extracts the name used for the Mcp-Name header.
func ExtractNameForHeader(method string, msg *Message) (string, bool) {
	switch method {
	case "tools/call", "prompts/get":
		return msg.ParamString("name")
	case "resources/read":
		return msg.ParamString("uri")
	default:
		return "", false
	}
}

// DecodeHeaderValue decodes an =?base64?...?= sentinel header value. Plain
// values are returned unchanged.
func DecodeHeaderValue(value string) (string, bool) {
	if value == "" {
		return value, true
	}
	encoded, ok := strings.CutPrefix(value, base64HeaderPrefix)
	if !ok {
		return value, true
	}
	encoded, ok = strings.CutSuffix(encoded, base64HeaderSuffix)
	if !ok {
		return value, true
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	return string(decoded), true
}

// EncodeHeaderValue converts a string into a header-safe value using the
// =?base64?...?= sentinel when required.
func EncodeHeaderValue(value string) string {
	if !RequiresBase64Encoding(value) {
		return value
	}
	return base64HeaderPrefix + base64.StdEncoding.EncodeToString([]byte(value)) + base64HeaderSuffix
}

// RequiresBase64Encoding reports whether value needs the Base64 sentinel.
func RequiresBase64Encoding(value string) bool {
	if value == "" {
		return false
	}
	if value[0] == ' ' || value[0] == '\t' || value[len(value)-1] == ' ' || value[len(value)-1] == '\t' {
		return true
	}
	for _, c := range value {
		if c < 0x20 || c > 0x7e {
			return true
		}
	}
	return strings.HasPrefix(value, base64HeaderPrefix) && strings.HasSuffix(value, base64HeaderSuffix)
}

// ForwardableMCPHeaders copies all Mcp-* headers except Mcp-Session-Id.
func ForwardableMCPHeaders(headers http.Header) http.Header {
	out := http.Header{}
	for name, values := range headers {
		lower := strings.ToLower(name)
		if !strings.HasPrefix(lower, "mcp-") || lower == "mcp-session-id" {
			continue
		}
		for _, value := range values {
			out.Add(name, value)
		}
	}
	return out
}

// BuildModernStandardHeaders populates Modern protocol headers derived from a
// request message. Existing Mcp-Param headers in base are preserved.
func BuildModernStandardHeaders(base http.Header, msg *Message) http.Header {
	out := base.Clone()
	if out == nil {
		out = http.Header{}
	}
	out.Set(HeaderProtocolVersion, VersionModern)
	if msg != nil && msg.Method != "" {
		out.Set(HeaderMethod, msg.Method)
		if name, ok := ExtractNameForHeader(msg.Method, msg); ok {
			out.Set(HeaderName, EncodeHeaderValue(name))
		} else {
			out.Del(HeaderName)
		}
	}
	return out
}
