package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeObject(raw json.RawMessage, path string, errs *ValidationError) (map[string]json.RawMessage, bool) {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be an object")
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		errs.Add(path, "invalid_type", "must be an object")
		return nil, false
	}
	return obj, true
}

func decodeString(raw json.RawMessage, path string, errs *ValidationError) (string, bool) {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be a string")
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		errs.Add(path, "invalid_type", "must be a string")
		return "", false
	}
	return value, true
}

func decodeBool(raw json.RawMessage, path string, errs *ValidationError) (bool, bool) {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be a boolean")
		return false, false
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		errs.Add(path, "invalid_type", "must be a boolean")
		return false, false
	}
	return value, true
}

func decodeInt(raw json.RawMessage, path string, errs *ValidationError) (int, bool) {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be an integer")
		return 0, false
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		errs.Add(path, "invalid_type", "must be an integer")
		return 0, false
	}
	return value, true
}

func decodeFloat(raw json.RawMessage, path string, errs *ValidationError) (float64, bool) {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be a number")
		return 0, false
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		errs.Add(path, "invalid_type", "must be a number")
		return 0, false
	}
	return value, true
}

func decodeStringMap(raw json.RawMessage, path string, errs *ValidationError) (map[string]string, bool) {
	if isJSONNull(raw) {
		errs.Add(path, "invalid_type", "must be an object")
		return nil, false
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		errs.Add(path, "invalid_type", "must be an object")
		return nil, false
	}
	out := make(map[string]string, len(values))
	ok := true
	for key, item := range values {
		value, valid := decodeString(item, path+"."+key, errs)
		if !valid {
			ok = false
			continue
		}
		out[key] = value
	}
	return out, ok
}

func rejectUnknown(obj map[string]json.RawMessage, allowed map[string]struct{}, path string, errs *ValidationError) {
	for key := range obj {
		if _, ok := allowed[key]; ok {
			continue
		}
		fieldPath := key
		if path != "" {
			fieldPath = path + "." + key
		}
		errs.Add(fieldPath, "unknown_field", "unknown field")
	}
}

// checkDuplicateJSONKeys rejects duplicate object keys, which encoding/json
// otherwise accepts silently.
func checkDuplicateJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := walkJSONValue(decoder, "$"); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON data")
		}
		return err
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder, path string) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, _ := keyToken.(string)
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate key %q at %s", key, path)
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(decoder, path+"."+key); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := walkJSONValue(decoder, path+"[]"); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	}
	return nil
}

func grammarError(err error) string {
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		return fmt.Sprintf("invalid JSON near offset %d", syntax.Offset)
	}
	message := strings.TrimSpace(err.Error())
	return "invalid JSON: " + message
}
