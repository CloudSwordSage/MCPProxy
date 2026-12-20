package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// MessageKind classifies a parsed JSON-RPC message.
type MessageKind int

const (
	KindInvalid MessageKind = iota
	KindRequest
	KindNotification
	KindResponse
)

// Common parse errors. Callers map them to JSON-RPC -32600 or -32700 errors.
var (
	ErrEmptyMessage      = errors.New("empty message")
	ErrBatchNotSupported = errors.New("batch JSON-RPC arrays are not supported")
	ErrInvalidMessage    = errors.New("invalid JSON-RPC message")
)

// Message is a single JSON-RPC 2.0 message that keeps its original raw fields
// so unknown/extension members are forwarded unchanged.
type Message struct {
	raw    map[string]json.RawMessage
	Kind   MessageKind
	HasID  bool
	ID     json.RawMessage
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  *RPCError
}

// ParseMessage parses a single JSON-RPC object, rejecting JSON arrays.
func ParseMessage(data []byte) (*Message, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, ErrEmptyMessage
	}
	if trimmed[0] == '[' {
		return nil, ErrBatchNotSupported
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: not a JSON object", ErrInvalidMessage)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	if err := validateJSONRPCVersion(raw); err != nil {
		return nil, err
	}
	msg := &Message{raw: raw}
	if _, hasMethod := raw["method"]; hasMethod {
		return parseCallMessage(msg)
	}
	return parseResponseMessage(msg)
}

func validateJSONRPCVersion(raw map[string]json.RawMessage) error {
	value, ok := raw["jsonrpc"]
	if !ok {
		return fmt.Errorf("%w: missing jsonrpc field", ErrInvalidMessage)
	}
	var version string
	if err := json.Unmarshal(value, &version); err != nil || version != "2.0" {
		return fmt.Errorf("%w: jsonrpc must be \"2.0\"", ErrInvalidMessage)
	}
	return nil
}

func parseCallMessage(msg *Message) (*Message, error) {
	if err := json.Unmarshal(msg.raw["method"], &msg.Method); err != nil || msg.Method == "" {
		return nil, fmt.Errorf("%w: method must be a non-empty string", ErrInvalidMessage)
	}
	if id, ok := msg.raw["id"]; ok {
		if !isValidID(id) {
			return nil, fmt.Errorf("%w: id must be a string, number or null", ErrInvalidMessage)
		}
		msg.HasID = true
		msg.ID = append(json.RawMessage(nil), id...)
	}
	if params, ok := msg.raw["params"]; ok {
		msg.Params = append(json.RawMessage(nil), params...)
	}
	if msg.HasID {
		msg.Kind = KindRequest
	} else {
		msg.Kind = KindNotification
	}
	return msg, nil
}

func isValidID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[0] {
	case '"':
		var s string
		return json.Unmarshal(trimmed, &s) == nil
	case 'n':
		return string(trimmed) == "null"
	default:
		var n json.Number
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		if err := decoder.Decode(&n); err != nil {
			return false
		}
		_, err := decoder.Token()
		return err == io.EOF
	}
}

func parseResponseMessage(msg *Message) (*Message, error) {
	if _, ok := msg.raw["id"]; !ok {
		return nil, fmt.Errorf("%w: response requires id", ErrInvalidMessage)
	}
	msg.HasID = true
	msg.ID = append(json.RawMessage(nil), msg.raw["id"]...)
	_, hasResult := msg.raw["result"]
	_, hasError := msg.raw["error"]
	if hasResult == hasError {
		return nil, fmt.Errorf("%w: response needs exactly one of result or error", ErrInvalidMessage)
	}
	if hasResult {
		msg.Result = append(json.RawMessage(nil), msg.raw["result"]...)
	} else {
		rpcErr, err := parseRPCError(msg.raw["error"])
		if err != nil {
			return nil, err
		}
		msg.Error = rpcErr
	}
	msg.Kind = KindResponse
	return msg, nil
}

func parseRPCError(raw json.RawMessage) (*RPCError, error) {
	var fields struct {
		Code    *int            `json:"code"`
		Message *string         `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil || fields.Code == nil || fields.Message == nil {
		return nil, fmt.Errorf("%w: error object requires numeric code and string message", ErrInvalidMessage)
	}
	rpcErr := &RPCError{Code: *fields.Code, Message: *fields.Message}
	if len(fields.Data) > 0 {
		rpcErr.Data = append(json.RawMessage(nil), fields.Data...)
	}
	return rpcErr, nil
}

// NewRequest builds a JSON-RPC request.
func NewRequest(id json.RawMessage, method string, params json.RawMessage) *Message {
	raw := map[string]json.RawMessage{}
	raw["jsonrpc"] = json.RawMessage(`"2.0"`)
	raw["id"] = cloneRaw(id)
	raw["method"] = mustMarshal(method)
	if len(params) > 0 {
		raw["params"] = cloneRaw(params)
	}
	msg := &Message{raw: raw, Kind: KindRequest, HasID: true, ID: cloneRaw(id), Method: method, Params: cloneRaw(params)}
	return msg
}

// NewNotification builds a JSON-RPC notification.
func NewNotification(method string, params json.RawMessage) *Message {
	raw := map[string]json.RawMessage{}
	raw["jsonrpc"] = json.RawMessage(`"2.0"`)
	raw["method"] = mustMarshal(method)
	if len(params) > 0 {
		raw["params"] = cloneRaw(params)
	}
	return &Message{raw: raw, Kind: KindNotification, Method: method, Params: cloneRaw(params)}
}

// NewResultResponse builds a successful JSON-RPC response with raw result.
func NewResultResponse(id json.RawMessage, result json.RawMessage) *Message {
	raw := map[string]json.RawMessage{}
	raw["jsonrpc"] = json.RawMessage(`"2.0"`)
	raw["id"] = cloneRaw(id)
	raw["result"] = cloneRaw(result)
	return &Message{raw: raw, Kind: KindResponse, HasID: true, ID: cloneRaw(id), Result: cloneRaw(result)}
}

// NewErrorResponse builds an error JSON-RPC response. Empty data is omitted.
func NewErrorResponse(id json.RawMessage, code int, message string, data json.RawMessage) *Message {
	idRaw := cloneRaw(id)
	if len(idRaw) == 0 {
		idRaw = json.RawMessage("null")
	}
	rpcErr := &RPCError{Code: code, Message: message, Data: cloneRaw(data)}
	raw := map[string]json.RawMessage{}
	raw["jsonrpc"] = json.RawMessage(`"2.0"`)
	raw["id"] = idRaw
	raw["error"] = mustMarshal(rpcErr)
	return &Message{raw: raw, Kind: KindResponse, HasID: true, ID: idRaw, Error: rpcErr}
}

// NewErrorResponseWithData marshals data and builds an error response.
func NewErrorResponseWithData(id json.RawMessage, code int, message string, data any) *Message {
	rawData, err := json.Marshal(data)
	if err != nil {
		rawData = nil
	}
	return NewErrorResponse(id, code, message, rawData)
}

func mustMarshal(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return data
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

// Clone returns an independent copy of the message.
func (m *Message) Clone() *Message {
	if m == nil {
		return nil
	}
	out := *m
	out.raw = make(map[string]json.RawMessage, len(m.raw))
	for key, value := range m.raw {
		out.raw[key] = cloneRaw(value)
	}
	out.ID = cloneRaw(m.ID)
	out.Params = cloneRaw(m.Params)
	out.Result = cloneRaw(m.Result)
	if m.Error != nil {
		copied := *m.Error
		copied.Data = cloneRaw(m.Error.Data)
		out.Error = &copied
	}
	return &out
}

// Bytes marshals the message preserving all raw fields.
func (m *Message) Bytes() ([]byte, error) {
	return json.Marshal(m.raw)
}

// SetID replaces the JSON-RPC id field.
func (m *Message) SetID(id json.RawMessage) {
	m.raw["id"] = cloneRaw(id)
	m.ID = cloneRaw(id)
	m.HasID = len(id) > 0
}

// SetResult replaces the result field and turns the message into a response.
func (m *Message) SetResult(result json.RawMessage) {
	m.raw["result"] = cloneRaw(result)
	delete(m.raw, "error")
	m.Result = cloneRaw(result)
	m.Error = nil
	m.Kind = KindResponse
}

// SetError replaces the error field and turns the message into a response.
func (m *Message) SetError(rpcErr *RPCError) {
	m.raw["error"] = mustMarshal(rpcErr)
	delete(m.raw, "result")
	m.Error = rpcErr
	m.Result = nil
	m.Kind = KindResponse
}

// IDKey returns a canonical string key for the message id, or "" when absent.
func (m *Message) IDKey() string {
	if !m.HasID {
		return ""
	}
	return CanonicalIDKey(m.ID)
}

// CanonicalIDKey normalizes a raw JSON-RPC id for map lookups.
func CanonicalIDKey(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(trimmed)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return string(trimmed)
	}
	return string(canonical)
}

// RawField returns a copy of a top-level raw field.
func (m *Message) RawField(key string) (json.RawMessage, bool) {
	value, ok := m.raw[key]
	if !ok {
		return nil, false
	}
	return cloneRaw(value), true
}

// SetRawField sets an arbitrary top-level field.
func (m *Message) SetRawField(key string, value json.RawMessage) {
	m.raw[key] = cloneRaw(value)
}

// RawMap returns a shallow copy of top-level raw fields.
func (m *Message) RawMap() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m.raw))
	for key, value := range m.raw {
		out[key] = cloneRaw(value)
	}
	return out
}

// ParamsObject decodes params as an object of raw fields.
func (m *Message) ParamsObject() (map[string]json.RawMessage, error) {
	if len(m.Params) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(m.Params, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("params must be a JSON object")
	}
	return obj, nil
}

// MetaObject decodes params._meta as raw fields.
func (m *Message) MetaObject() (map[string]json.RawMessage, bool) {
	params, err := m.ParamsObject()
	if err != nil {
		return nil, false
	}
	rawMeta, ok := params["_meta"]
	if !ok {
		return nil, false
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(rawMeta, &meta); err != nil || meta == nil {
		return nil, false
	}
	return meta, true
}

// MetaString reads a string value from params._meta.
func (m *Message) MetaString(key string) (string, bool) {
	meta, ok := m.MetaObject()
	if !ok {
		return "", false
	}
	raw, ok := meta[key]
	if !ok {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// ProtocolVersionFromMeta returns params._meta[protocolVersion] when present.
func (m *Message) ProtocolVersionFromMeta() string {
	value, _ := m.MetaString(MetaKeyProtocolVersion)
	return value
}

// ParamString reads a string field from params.
func (m *Message) ParamString(name string) (string, bool) {
	params, err := m.ParamsObject()
	if err != nil {
		return "", false
	}
	raw, ok := params[name]
	if !ok {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

// SetParamRaw sets a top-level field inside params, creating params as an
// object when absent.
func (m *Message) SetParamRaw(name string, raw json.RawMessage) error {
	params, err := m.ParamsObject()
	if err != nil {
		return err
	}
	params[name] = cloneRaw(raw)
	paramsRaw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	m.raw["params"] = paramsRaw
	m.Params = cloneRaw(paramsRaw)
	return nil
}

// GetProgressToken returns params._meta.progressToken raw JSON when present.
func (m *Message) GetProgressToken() (json.RawMessage, bool) {
	meta, ok := m.MetaObject()
	if !ok {
		return nil, false
	}
	raw, ok := meta["progressToken"]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false
	}
	return cloneRaw(raw), true
}

// SetMetaRaw sets a raw value in params._meta, creating containers as needed.
func (m *Message) SetMetaRaw(key string, raw json.RawMessage) error {
	params, err := m.ParamsObject()
	if err != nil {
		return err
	}
	meta, ok := m.MetaObject()
	if !ok {
		meta = map[string]json.RawMessage{}
	}
	meta[key] = cloneRaw(raw)
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	params["_meta"] = metaRaw
	paramsRaw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	m.raw["params"] = paramsRaw
	m.Params = cloneRaw(paramsRaw)
	return nil
}

// SetProgressToken replaces params._meta.progressToken, creating containers as
// needed. The value is raw JSON (for example a quoted string or number).
func (m *Message) SetProgressToken(rawToken json.RawMessage) error {
	return m.SetMetaRaw("progressToken", rawToken)
}
