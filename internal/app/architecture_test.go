package app

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCorePackagesDoNotImportWailsOrShell(t *testing.T) {
	root := filepath.Join("..", "..")
	corePackages := []string{
		"internal/config",
		"internal/protocol",
		"internal/proxy",
		"internal/upstream",
		"internal/telemetry",
		"internal/app",
		"internal/redact",
	}
	disallowed := []string{
		"github.com/wailsapp/",
		"mcpproxy/internal/shell",
		"frontend",
	}
	fileSet := token.NewFileSet()
	for _, pkg := range corePackages {
		dir := filepath.Join(root, pkg)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", pkg, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(fileSet, filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s/%s: %v", pkg, name, err)
			}
			for _, imported := range parsed.Imports {
				path := strings.Trim(imported.Path.Value, `"`)
				for _, banned := range disallowed {
					if strings.HasPrefix(path, banned) {
						t.Fatalf("core package %s/%s imports disallowed %q", pkg, name, path)
					}
				}
			}
		}
	}
}
