package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"mcpproxy/internal/config"
	"mcpproxy/internal/protocol"
)

const (
	maxUpstreamJSONBody = 16 << 20
	maxUpstreamErrBody  = 1 << 20
	legacyReconnectWait = time.Second
	legacyDeleteTimeout = 2 * time.Second
)

type httpConnector struct{}

func (c *httpConnector) Start(ctx context.Context, effective config.EffectiveServerConfig, callbacks ConnCallbacks) (Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	headers := http.Header{}
	for name, value := range effective.Headers {
		headers.Set(name, value)
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &httpConn{
		url:           effective.URL,
		customHeaders: headers,
		client:        &http.Client{Transport: transport},
		callbacks:     callbacks,
		baseCtx:       baseCtx,
		baseCancel:    baseCancel,
		closeDone:     make(chan struct{}),
	}, nil
}

type httpConn struct {
	url           string
	customHeaders http.Header
	client        *http.Client
	callbacks     ConnCallbacks
	baseCtx       context.Context
	baseCancel    context.CancelFunc

	mu        sync.RWMutex
	sessionID string
	version   string
	era       protocol.Era

	closeOnce sync.Once
	closeDone chan struct{}
	listener  sync.WaitGroup
}

func (c *httpConn) ConfigureLegacy(sessionID, version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.era = protocol.EraLegacy
	if sessionID != "" {
		c.sessionID = sessionID
	}
	c.version = version
}

func (c *httpConn) ConfigureModern() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.era = protocol.EraModern
	c.version = protocol.VersionModern
	c.sessionID = ""
}

func (c *httpConn) PID() *int { return nil }

func (c *httpConn) legacyState() (protocol.Era, string, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.era, c.sessionID, c.version
}

func (c *httpConn) Send(ctx context.Context, raw []byte, meta SendMeta) error {
	msg := meta.Message
	if msg == nil {
		parsed, err := protocol.ParseMessage(raw)
		if err != nil {
			return fmt.Errorf("parse outbound message: %w", err)
		}
		msg = parsed
	}
	request, err := c.newRequest(ctx, raw, msg, meta)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("upstream HTTP request failed: %w", err)
	}
	if msg.Method == protocol.MethodInitialize {
		if sessionID := resp.Header.Get(protocol.HeaderSessionID); sessionID != "" {
			c.mu.Lock()
			if c.sessionID == "" {
				c.sessionID = sessionID
			}
			c.mu.Unlock()
		}
	}
	if !meta.IsRequest {
		return c.finishNonRequestResponse(resp)
	}
	return c.dispatchRequestResponse(ctx, resp, meta)
}

func (c *httpConn) newRequest(ctx context.Context, raw []byte, msg *protocol.Message, meta SendMeta) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	headers := c.buildHeaders(msg, meta)
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	return request, nil
}

func (c *httpConn) buildHeaders(msg *protocol.Message, meta SendMeta) http.Header {
	era, sessionID, version := c.legacyState()
	headers := c.customHeaders.Clone()
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json, text/event-stream")
	isModern := era == protocol.EraModern || msg.ProtocolVersionFromMeta() == protocol.VersionModern
	if isModern {
		for name, values := range meta.ExtraHeaders {
			if strings.HasPrefix(strings.ToLower(name), "mcp-param-") {
				for _, value := range values {
					headers.Add(name, value)
				}
			}
		}
		return protocol.BuildModernStandardHeaders(headers, msg)
	}
	if era == protocol.EraLegacy && msg.Method != protocol.MethodInitialize {
		if sessionID != "" {
			headers.Set(protocol.HeaderSessionID, sessionID)
		}
		if version != "" {
			headers.Set(protocol.HeaderProtocolVersion, version)
		}
	}
	return headers
}

func (c *httpConn) finishNonRequestResponse(resp *http.Response) error {
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxUpstreamErrBody))
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrBody))
	statusErr := &HTTPStatusError{Status: resp.StatusCode, Detail: bodySnippet(body)}
	if rpcErr := parseErrorBody(body); rpcErr != nil {
		statusErr.RPCError = rpcErr
	}
	return statusErr
}

func (c *httpConn) dispatchRequestResponse(ctx context.Context, resp *http.Response, meta SendMeta) error {
	method := ""
	if meta.Message != nil {
		method = meta.Message.Method
	}
	era, sessionID, _ := c.legacyState()
	if resp.StatusCode == http.StatusNotFound && era == protocol.EraLegacy && sessionID != "" && method != protocol.MethodInitialize {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxUpstreamErrBody))
		_ = resp.Body.Close()
		return &SessionLostError{Status: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrBody))
		_ = resp.Body.Close()
		if parsed, err := protocol.ParseMessage(body); err == nil && parsed.Kind == protocol.KindResponse {
			c.callbacks.OnMessage(append([]byte(nil), body...))
			return nil
		}
		return &HTTPStatusError{Status: resp.StatusCode, RPCError: parseErrorBody(body), Detail: bodySnippet(body)}
	}
	go c.readRequestBody(ctx, resp, meta.UpstreamID)
	return nil
}

func (c *httpConn) readRequestBody(ctx context.Context, resp *http.Response, upstreamID protocol.UpstreamRequestID) {
	defer resp.Body.Close()
	contentType := resp.Header.Get("Content-Type")
	if c.callbacks.OnResponseContentType != nil {
		c.callbacks.OnResponseContentType(upstreamID, contentType)
	}
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch mediaType {
	case "application/json":
		c.readJSONResponse(resp, upstreamID)
	case "text/event-stream":
		c.readSSEResponse(ctx, resp, upstreamID)
	default:
		c.reportStreamError(ctx, upstreamID, fmt.Errorf("unsupported upstream content type %q", mediaType))
	}
}

func (c *httpConn) readJSONResponse(resp *http.Response, upstreamID protocol.UpstreamRequestID) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamJSONBody+1))
	if err != nil {
		c.reportStreamError(context.Background(), upstreamID, fmt.Errorf("read upstream response: %w", err))
		return
	}
	if len(body) > maxUpstreamJSONBody {
		c.reportStreamError(context.Background(), upstreamID, errors.New("upstream JSON response exceeds 16 MiB"))
		return
	}
	msg, err := protocol.ParseMessage(body)
	if err != nil || msg.Kind != protocol.KindResponse {
		c.reportStreamError(context.Background(), upstreamID, fmt.Errorf("invalid upstream JSON-RPC response: %w", err))
		return
	}
	c.callbacks.OnMessage(append([]byte(nil), body...))
}

func (c *httpConn) readSSEResponse(ctx context.Context, resp *http.Response, upstreamID protocol.UpstreamRequestID) {
	reader := protocol.NewSSEReader(resp.Body, 0)
	finalDelivered := false
	for {
		event, err := reader.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if !finalDelivered {
					c.reportStreamError(ctx, upstreamID, errors.New("upstream SSE stream ended before response"))
				}
				return
			}
			if ctx.Err() == nil {
				c.reportStreamError(ctx, upstreamID, fmt.Errorf("read upstream SSE stream: %w", err))
			}
			return
		}
		data := []byte(strings.TrimSpace(event.Data))
		if len(data) == 0 {
			continue
		}
		msg, err := protocol.ParseMessage(data)
		if err != nil {
			c.reportStreamError(ctx, upstreamID, fmt.Errorf("invalid upstream SSE message: %w", err))
			return
		}
		c.callbacks.OnMessage(append([]byte(nil), data...))
		if msg.Kind == protocol.KindResponse {
			finalDelivered = true
			return
		}
	}
}

func (c *httpConn) reportStreamError(ctx context.Context, upstreamID protocol.UpstreamRequestID, err error) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	if c.callbacks.OnRequestStreamError != nil {
		c.callbacks.OnRequestStreamError(upstreamID, err)
	}
}

func (c *httpConn) StartListener(ctx context.Context) {
	era, sessionID, _ := c.legacyState()
	if era != protocol.EraLegacy || sessionID == "" {
		return
	}
	c.listener.Add(1)
	go func() {
		defer c.listener.Done()
		c.legacyListenLoop()
	}()
}

func (c *httpConn) legacyListenLoop() {
	for {
		if c.baseCtx.Err() != nil {
			return
		}
		request, err := c.newLegacyGET()
		if err != nil {
			return
		}
		resp, err := c.client.Do(request)
		if err != nil {
			if c.baseCtx.Err() != nil {
				return
			}
			if !c.waitReconnect() {
				return
			}
			continue
		}
		if resp.StatusCode == http.StatusMethodNotAllowed {
			_ = resp.Body.Close()
			return
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			if !c.waitReconnect() {
				return
			}
			continue
		}
		c.consumeLegacySSE(resp.Body)
		_ = resp.Body.Close()
		if c.baseCtx.Err() != nil || !c.waitReconnect() {
			return
		}
	}
}

func (c *httpConn) newLegacyGET() (*http.Request, error) {
	request, err := http.NewRequestWithContext(c.baseCtx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, err
	}
	_, sessionID, version := c.legacyState()
	headers := c.customHeaders.Clone()
	headers.Set("Accept", "text/event-stream")
	if sessionID != "" {
		headers.Set(protocol.HeaderSessionID, sessionID)
	}
	if version != "" {
		headers.Set(protocol.HeaderProtocolVersion, version)
	}
	request.Header = headers
	return request, nil
}

func (c *httpConn) consumeLegacySSE(body io.Reader) {
	reader := protocol.NewSSEReader(body, 0)
	for {
		event, err := reader.Next()
		if err != nil {
			return
		}
		data := []byte(strings.TrimSpace(event.Data))
		if len(data) == 0 {
			continue
		}
		if _, err := protocol.ParseMessage(data); err != nil {
			continue
		}
		if c.callbacks.OnMessage != nil {
			c.callbacks.OnMessage(append([]byte(nil), data...))
		}
	}
}

func (c *httpConn) waitReconnect() bool {
	timer := time.NewTimer(legacyReconnectWait)
	defer timer.Stop()
	select {
	case <-c.baseCtx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *httpConn) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.baseCancel()
		c.sendLegacyDelete()
		c.listener.Wait()
		if transport, ok := c.client.Transport.(*http.Transport); ok {
			transport.CloseIdleConnections()
		}
		close(c.closeDone)
	})
	select {
	case <-c.closeDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *httpConn) sendLegacyDelete() {
	era, sessionID, version := c.legacyState()
	if era != protocol.EraLegacy || sessionID == "" {
		return
	}
	deleteCtx, cancel := context.WithTimeout(context.Background(), legacyDeleteTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(deleteCtx, http.MethodDelete, c.url, nil)
	if err != nil {
		return
	}
	headers := c.customHeaders.Clone()
	headers.Set(protocol.HeaderSessionID, sessionID)
	if version != "" {
		headers.Set(protocol.HeaderProtocolVersion, version)
	}
	request.Header = headers
	resp, err := c.client.Do(request)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

func parseErrorBody(body []byte) *protocol.RPCError {
	var envelope struct {
		Error *protocol.RPCError `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Error == nil {
		return nil
	}
	return envelope.Error
}

func bodySnippet(body []byte) string {
	const maxSnippet = 256
	text := strings.TrimSpace(string(body))
	if len(text) > maxSnippet {
		text = text[:maxSnippet]
	}
	return text
}
