package proxy

import (
	"errors"
	"net/http"
	"sync"

	"mcpproxy/internal/protocol"
)

// SSEStream serializes SSE writes and provides a single close signal.
type SSEStream struct {
	mu        sync.Mutex
	w         http.ResponseWriter
	flusher   http.Flusher
	closed    bool
	closeOnce sync.Once
	done      chan struct{}
}

func startSSE(w http.ResponseWriter) (*SSEStream, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, errors.New("response writer does not support flushing")
	}
	headers := w.Header()
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	return &SSEStream{w: w, flusher: flusher, done: make(chan struct{})}, nil
}

// WriteData writes one SSE event and flushes it. It returns false when the
// stream is closed or the underlying write failed.
func (s *SSEStream) WriteData(raw []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if err := protocol.WriteSSEEvent(s.w, "message", raw); err != nil {
		s.markClosedLocked()
		return false
	}
	s.flusher.Flush()
	return true
}

func (s *SSEStream) markClosedLocked() {
	if s.closed {
		return
	}
	s.closed = true
	s.closeOnce.Do(func() { close(s.done) })
}

// Close marks the stream closed and wakes waiters. It never writes.
func (s *SSEStream) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.markClosedLocked()
	s.mu.Unlock()
}

// Done is closed when the stream is closed.
func (s *SSEStream) Done() <-chan struct{} { return s.done }

// IsClosed reports whether the stream has been closed.
func (s *SSEStream) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}
