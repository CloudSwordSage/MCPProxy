//go:build windows

package diag

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInstallCapturesRuntimePanic(t *testing.T) {
	if os.Getenv("MCPPROXY_DIAG_PANIC_HELPER") == "1" {
		base := os.Getenv("MCPPROXY_DIAG_BASE")
		log, err := Open(base)
		if err != nil {
			os.Exit(2)
		}
		defer log.Close()
		if err := Install(log); err != nil {
			os.Exit(3)
		}
		go func() { panic("diagnostics capture probe") }()
		time.Sleep(5 * time.Second)
		os.Exit(4)
	}

	base := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestInstallCapturesRuntimePanic$")
	cmd.Env = append(os.Environ(),
		"MCPPROXY_DIAG_PANIC_HELPER=1",
		"MCPPROXY_DIAG_BASE="+base,
	)
	if err := cmd.Run(); err == nil {
		t.Fatal("expected helper process to fail after panic")
	}
	data, err := os.ReadFile(filepath.Join(base, "logs", "diagnostics.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "diagnostics capture probe") {
		t.Fatalf("panic output missing from diagnostics log: %q", string(data))
	}
}
