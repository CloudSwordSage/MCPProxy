package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIsSensitiveKey(t *testing.T) {
	for _, key := range []string{"token", "API_TOKEN", "secret", "password", "passwd", "Authorization", "cookie", "api_key", "apiKey", "Credential"} {
		if !IsSensitiveKey(key) {
			t.Fatalf("%q should be sensitive", key)
		}
	}
	for _, key := range []string{"name", "method", "arguments", "progress", "url"} {
		if IsSensitiveKey(key) {
			t.Fatalf("%q should not be sensitive", key)
		}
	}
}

func TestValueRecursive(t *testing.T) {
	input := map[string]any{
		"token": "abc",
		"nested": map[string]any{
			"Password": "p",
			"list":     []any{map[string]any{"secretValue": "s", "keep": "visible"}},
			"keep":     "ok",
		},
	}
	redacted := Value(input).(map[string]any)
	if redacted["token"] != Placeholder {
		t.Fatalf("token = %v", redacted["token"])
	}
	nested := redacted["nested"].(map[string]any)
	if nested["Password"] != Placeholder || nested["keep"] != "ok" {
		t.Fatalf("nested = %v", nested)
	}
	item := nested["list"].([]any)[0].(map[string]any)
	if item["secretValue"] != Placeholder || item["keep"] != "visible" {
		t.Fatalf("list item = %v", item)
	}
	if input["token"] != "abc" {
		t.Fatal("input must not be mutated")
	}
}

func TestJSONAndText(t *testing.T) {
	raw := []byte(`{"authorization":"Bearer top","nested":{"api_key":"k","ok":true},"cookie":"c"}`)
	out := JSON(raw)
	if strings.Contains(out, "top") || strings.Contains(out, `"k"`) || strings.Contains(out, `"c"`) {
		t.Fatalf("json not redacted: %s", out)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("invalid redacted JSON: %v", err)
	}
	text := Text("password=hunter2 Authorization: Bearer xyz api_key=k1 normal=ok")
	if strings.Contains(text, "hunter2") || strings.Contains(text, "Bearer xyz") || strings.Contains(text, "k1") {
		t.Fatalf("text not redacted: %s", text)
	}
	if !strings.Contains(text, "normal=ok") {
		t.Fatalf("non-sensitive text damaged: %s", text)
	}
	if got := JSON([]byte("not json password=secret")); strings.Contains(got, "secret") {
		t.Fatalf("fallback text not redacted: %s", got)
	}
}
