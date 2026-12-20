package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcpproxy/internal/config"
)

const (
	defaultGraceTimeout     = 5 * time.Second
	defaultTerminateTimeout = 2 * time.Second
	defaultForceWaitTimeout = 2 * time.Second
	maxStdoutLineBytes      = 16 << 20
	maxStderrLineBytes      = 64 << 10
)

type stdioConnector struct {
	graceTimeout     time.Duration
	terminateTimeout time.Duration
}

func (c *stdioConnector) Start(ctx context.Context, effective config.EffectiveServerConfig, callbacks ConnCallbacks) (Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.Command(effective.Command, effective.Args...)
	cmd.Dir = effective.Cwd
	cmd.Env = mergeEnv(os.Environ(), effective.Env)
	configureProcessTreePlatform(cmd)
	pipes, err := attachPipes(cmd)
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		pipes.closeAll()
		return nil, fmt.Errorf("start stdio upstream: %w", err)
	}
	pipes.closeChildEnds()
	tree, err := newProcessTree(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		pipes.closeAll()
		return nil, err
	}
	conn := &stdioConn{
		cmd:              cmd,
		callbacks:        callbacks,
		pid:              cmd.Process.Pid,
		tree:             tree,
		waitDone:         make(chan struct{}),
		closeDone:        make(chan struct{}),
		graceTimeout:     defaultIfZero(c.graceTimeout, defaultGraceTimeout),
		terminateTimeout: defaultIfZero(c.terminateTimeout, defaultTerminateTimeout),
	}
	conn.stdin = pipes.stdinWrite
	conn.stdout = pipes.stdoutRead
	conn.stderr = pipes.stderrRead
	go conn.waitLoop()
	conn.readers.Add(2)
	go conn.readStdoutLoop()
	go conn.readStderrLoop()
	return conn, nil
}

func defaultIfZero(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return value
}

type stdioPipes struct {
	stdinRead   *os.File
	stdinWrite  *os.File
	stdoutRead  *os.File
	stdoutWrite *os.File
	stderrRead  *os.File
	stderrWrite *os.File
}

func (p *stdioPipes) closeAll() {
	for _, file := range []*os.File{p.stdinRead, p.stdinWrite, p.stdoutRead, p.stdoutWrite, p.stderrRead, p.stderrWrite} {
		if file != nil {
			_ = file.Close()
		}
	}
}

func (p *stdioPipes) closeChildEnds() {
	_ = p.stdinRead.Close()
	_ = p.stdoutWrite.Close()
	_ = p.stderrWrite.Close()
}

func attachPipes(cmd *exec.Cmd) (*stdioPipes, error) {
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		_ = stdinRead.Close()
		_ = stdinWrite.Close()
		_ = stdoutRead.Close()
		_ = stdoutWrite.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}
	cmd.Stdin = stdinRead
	cmd.Stdout = stdoutWrite
	cmd.Stderr = stderrWrite
	return &stdioPipes{
		stdinRead: stdinRead, stdinWrite: stdinWrite,
		stdoutRead: stdoutRead, stdoutWrite: stdoutWrite,
		stderrRead: stderrRead, stderrWrite: stderrWrite,
	}, nil
}

type stdioConn struct {
	cmd       *exec.Cmd
	stdin     *os.File
	stdout    *os.File
	stderr    *os.File
	callbacks ConnCallbacks
	pid       int
	tree      processTree

	writeMu   sync.Mutex
	readers   sync.WaitGroup
	stopping  atomic.Bool
	waitErr   error
	waitDone  chan struct{}
	closeOnce sync.Once
	closeDone chan struct{}

	graceTimeout     time.Duration
	terminateTimeout time.Duration
}

func (c *stdioConn) waitLoop() {
	err := c.cmd.Wait()
	c.waitErr = err
	close(c.waitDone)
	if !c.stopping.Load() && c.callbacks.OnProcessExit != nil {
		c.callbacks.OnProcessExit(err)
	}
}

func (c *stdioConn) readStdoutLoop() {
	defer c.readers.Done()
	reader := bufio.NewReaderSize(c.stdout, 64<<10)
	for {
		line, tooLong, err := readBoundedLine(reader, maxStdoutLineBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			c.reportProtocolError(fmt.Errorf("read stdout: %w", err))
			return
		}
		if tooLong {
			c.reportProtocolError(errors.New("stdout line exceeds 16 MiB"))
			return
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if c.callbacks.OnMessage != nil {
			c.callbacks.OnMessage(append([]byte(nil), line...))
		}
	}
}

func (c *stdioConn) reportProtocolError(err error) {
	if !c.stopping.Load() && c.callbacks.OnProtocolError != nil {
		c.callbacks.OnProtocolError(err)
	}
}

func (c *stdioConn) readStderrLoop() {
	defer c.readers.Done()
	reader := bufio.NewReaderSize(c.stderr, 16<<10)
	for {
		line, _, err := readBoundedLine(reader, maxStderrLineBytes)
		if err != nil {
			return
		}
		if len(line) == 0 {
			continue
		}
		if c.callbacks.OnStderr != nil {
			c.callbacks.OnStderr(string(line))
		}
	}
}

func (c *stdioConn) Send(ctx context.Context, raw []byte, _ SendMeta) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.stopping.Load() {
		return errors.New("stdio connection is closing")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return fmt.Errorf("compact JSON-RPC message: %w", err)
	}
	compact.WriteByte('\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.stopping.Load() {
		return errors.New("stdio connection is closing")
	}
	if _, err := c.stdin.Write(compact.Bytes()); err != nil {
		return fmt.Errorf("write upstream stdin: %w", err)
	}
	return nil
}

func (c *stdioConn) ConfigureLegacy(string, string) {}

func (c *stdioConn) ConfigureModern() {}

func (c *stdioConn) StartListener(context.Context) {}

func (c *stdioConn) PID() *int {
	pid := c.pid
	return &pid
}

func (c *stdioConn) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.doClose()
		close(c.closeDone)
	})
	select {
	case <-c.closeDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *stdioConn) doClose() {
	c.stopping.Store(true)
	_ = c.stdin.Close()
	if !c.waitForExit(c.graceTimeout) {
		_ = c.tree.terminateTree()
		if !c.waitForExit(c.terminateTimeout) {
			_ = c.tree.forceKill()
			c.waitForExit(defaultForceWaitTimeout)
		}
	}
	_ = c.stdout.Close()
	_ = c.stderr.Close()
	readersDone := make(chan struct{})
	go func() {
		c.readers.Wait()
		close(readersDone)
	}()
	select {
	case <-readersDone:
	case <-time.After(time.Second):
	}
	c.tree.close()
}

func (c *stdioConn) waitForExit(timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.waitDone:
		return true
	case <-timer.C:
		return false
	}
}

func readBoundedLine(reader *bufio.Reader, max int) ([]byte, bool, error) {
	var buf []byte
	truncated := false
	gotData := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(fragment) > 0 {
			gotData = true
			if !truncated {
				room := max - len(buf)
				if len(fragment) > room {
					buf = append(buf, fragment[:room]...)
					truncated = true
				} else {
					buf = append(buf, fragment...)
				}
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return nil, truncated, err
			}
			if !gotData && len(buf) == 0 && !truncated {
				return nil, false, io.EOF
			}
		}
		if truncated {
			return buf, true, nil
		}
		return bytes.TrimRight(buf, "\r\n"), false, nil
	}
}

func mergeEnv(base []string, overrides map[string]string) []string {
	index := make(map[string]int, len(base)+len(overrides))
	result := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		norm := normalizeEnvKey(key)
		if position, exists := index[norm]; exists {
			result[position] = key + "=" + value
			continue
		}
		index[norm] = len(result)
		result = append(result, entry)
	}
	for key, value := range overrides {
		norm := normalizeEnvKey(key)
		entry := key + "=" + value
		if position, exists := index[norm]; exists {
			result[position] = entry
			continue
		}
		index[norm] = len(result)
		result = append(result, entry)
	}
	return result
}

func normalizeEnvKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}
