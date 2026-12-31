package diag

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
)

const (
	logDirName  = "logs"
	logFileName = "diagnostics.log"
	maxLogBytes = 4 << 20
)

// Log is a concurrency-safe append-only diagnostics file. Writes are
// unbuffered so fatal errors and runtime panics survive os.Exit.
type Log struct {
	mu   sync.Mutex
	file *os.File
}

// Open opens <baseDir>/logs/diagnostics.log, rotating an oversized previous
// file to diagnostics.log.old before appending.
func Open(baseDir string) (*Log, error) {
	dir := filepath.Join(baseDir, logDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create diagnostics directory: %w", err)
	}
	path := filepath.Join(dir, logFileName)
	if info, err := os.Stat(path); err == nil && info.Size() >= maxLogBytes {
		_ = os.Remove(path + ".old")
		if err := os.Rename(path, path+".old"); err != nil {
			return nil, fmt.Errorf("rotate diagnostics log: %w", err)
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open diagnostics log: %w", err)
	}
	return &Log{file: file}, nil
}

// OpenDefault opens the diagnostics log under the user's config directory.
func OpenDefault() (*Log, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user config directory: %w", err)
	}
	return Open(filepath.Join(configDir, "MCPProxy"))
}

// Write appends p to the log file.
func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return 0, os.ErrClosed
	}
	return l.file.Write(p)
}

// Close closes the underlying log file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}

// Install routes the standard logger and runtime stderr output to l.
// Wails production builds discard their logger by default, so explicit
// installation is what makes fatal WebView2 errors and Go panics observable.
func Install(l *Log) error {
	log.SetOutput(l)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	return redirectStderr(l.file)
}
