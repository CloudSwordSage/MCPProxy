package diag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAppendsAndRotatesOversizedLog(t *testing.T) {
	baseDir := t.TempDir()
	logDir := filepath.Join(baseDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, logFileName)
	if err := os.WriteFile(logPath, make([]byte, maxLogBytes), 0o600); err != nil {
		t.Fatal(err)
	}

	first, err := Open(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Write([]byte("first line\n")); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	rotatedInfo, err := os.Stat(logPath + ".old")
	if err != nil {
		t.Fatalf("expected rotated log: %v", err)
	}
	if rotatedInfo.Size() != maxLogBytes {
		t.Fatalf("rotated size = %d, want %d", rotatedInfo.Size(), maxLogBytes)
	}

	second, err := Open(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Write([]byte("second line\n")); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "first line") || !strings.Contains(content, "second line") {
		t.Fatalf("log content missing lines: %q", content)
	}
}
