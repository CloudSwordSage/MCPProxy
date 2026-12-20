// Package testfixture builds official Go SDK MCP servers used by integration
// tests as stdio and Streamable HTTP upstream fixtures.
package testfixture

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ModeLegacy = "legacy"
	ModeModern = "modern"

	EnvMode        = "MCPPROXY_FIXTURE_MODE"
	EnvInitLog     = "MCPPROXY_FIXTURE_INIT_LOG"
	EnvStderr      = "MCPPROXY_FIXTURE_STDERR"
	EnvVersion     = "MCPPROXY_FIXTURE_VERSION"
	EnvVersionFile = "MCPPROXY_FIXTURE_VERSION_FILE"
)

// Counters tracks upstream requests received by a fixture server.
type Counters struct {
	Initialize  atomic.Int64
	Discover    atomic.Int64
	Subscribe   atomic.Int64
	Unsubscribe atomic.Int64
	SetLevel    atomic.Int64
	ToolCalls   atomic.Int64
	Initialized atomic.Int64
}

// CounterSnapshot is the JSON-visible copy returned by the stats tool.
type CounterSnapshot struct {
	Initialize  int64 `json:"initialize"`
	Discover    int64 `json:"discover"`
	Subscribe   int64 `json:"subscribe"`
	Unsubscribe int64 `json:"unsubscribe"`
	SetLevel    int64 `json:"setLevel"`
	ToolCalls   int64 `json:"toolCalls"`
	Initialized int64 `json:"initialized"`
}

// Snapshot returns a copy of the counters.
func (c *Counters) Snapshot() CounterSnapshot {
	return CounterSnapshot{
		Initialize:  c.Initialize.Load(),
		Discover:    c.Discover.Load(),
		Subscribe:   c.Subscribe.Load(),
		Unsubscribe: c.Unsubscribe.Load(),
		SetLevel:    c.SetLevel.Load(),
		ToolCalls:   c.ToolCalls.Load(),
		Initialized: c.Initialized.Load(),
	}
}

// Options configures a fixture server.
type Options struct {
	Version           string
	Instructions      string
	SupportedVersions []string
	InitLogPath       string
	VersionFile       string
	JSONResponse      bool
}

// Fixture bundles a configured MCP server with its counters.
type Fixture struct {
	Server   *mcp.Server
	Counters *Counters
	Version  string
	Options  Options
}

// New builds a fixture server with tools, resources, logging and
// server-initiated request tools.
func New(opts Options) *Fixture {
	if opts.Version == "" {
		opts.Version = "1.0.0"
	}
	if opts.Instructions == "" {
		opts.Instructions = "fixture instructions"
	}
	counters := &Counters{}
	serverOpts := &mcp.ServerOptions{
		Instructions:              opts.Instructions,
		SupportedProtocolVersions: opts.SupportedVersions,
		Capabilities: &mcp.ServerCapabilities{
			Logging:   &mcp.LoggingCapabilities{},
			Resources: &mcp.ResourceCapabilities{Subscribe: true, ListChanged: true},
			Tools:     &mcp.ToolCapabilities{ListChanged: true},
		},
		SubscribeHandler: func(context.Context, *mcp.SubscribeRequest) error {
			return nil
		},
		UnsubscribeHandler: func(context.Context, *mcp.UnsubscribeRequest) error {
			return nil
		},
	}
	if opts.InitLogPath != "" {
		serverOpts.InitializedHandler = func(context.Context, *mcp.InitializedRequest) {
			counters.Initialized.Add(1)
			appendLine(opts.InitLogPath, "initialized")
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: opts.Version}, serverOpts)
	server.AddReceivingMiddleware(countMiddleware(counters))
	addTools(server, counters)
	addResource(server)
	return &Fixture{Server: server, Counters: counters, Version: opts.Version, Options: opts}
}

func appendLine(path, line string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = file.WriteString(line + "\n")
	_ = file.Close()
}

func countMiddleware(counters *Counters) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "initialize":
				counters.Initialize.Add(1)
			case "server/discover":
				counters.Discover.Add(1)
			case "resources/subscribe":
				counters.Subscribe.Add(1)
			case "resources/unsubscribe":
				counters.Unsubscribe.Add(1)
			case "logging/setLevel":
				counters.SetLevel.Add(1)
			case "tools/call":
				counters.ToolCalls.Add(1)
			}
			return next(ctx, method, req)
		}
	}
}

func decodeArgs(req *mcp.CallToolRequest) map[string]any {
	out := map[string]any{}
	if req == nil || req.Params == nil || req.Params.Arguments == nil {
		return out
	}
	raw, err := json.Marshal(req.Params.Arguments)
	if err != nil {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func addTools(server *mcp.Server, counters *Counters) {
	emptySchema := json.RawMessage(`{"type":"object","properties":{}}`)
	add := func(name, description string, schema json.RawMessage) *mcp.Tool {
		if schema == nil {
			schema = emptySchema
		}
		tool := &mcp.Tool{Name: name, Description: description, InputSchema: schema}
		server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return handleTool(ctx, req, counters)
		})
		return tool
	}
	add("echo", "echo a message", json.RawMessage(`{"type":"object","properties":{"message":{"type":"string"}}}`))
	add("progress", "emit progress notifications", json.RawMessage(`{"type":"object","properties":{"steps":{"type":"integer"},"delayMs":{"type":"integer"}}}`))
	add("log", "emit a log message", json.RawMessage(`{"type":"object","properties":{"level":{"type":"string"},"text":{"type":"string"}}}`))
	add("notify", "emit list or resource notifications", json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"},"uri":{"type":"string"}}}`))
	add("stats", "return received request counters", nil)
	add("env", "return environment value and cwd", json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`))
	add("sample", "request sampling from the client", nil)
	add("roots", "request roots from the client", nil)
	add("sleep", "sleep for delayMs unless cancelled", json.RawMessage(`{"type":"object","properties":{"delayMs":{"type":"integer"}}}`))
}

func handleTool(ctx context.Context, req *mcp.CallToolRequest, counters *Counters) (*mcp.CallToolResult, error) {
	args := decodeArgs(req)
	name := ""
	if req != nil && req.Params != nil {
		name = req.Params.Name
	}
	switch name {
	case "echo":
		return textResult("echo:" + stringArg(args, "message")), nil
	case "progress":
		return toolProgress(ctx, req, args)
	case "log":
		return toolLog(ctx, req, args)
	case "notify":
		return toolNotify(ctx, req, args)
	case "stats":
		data, _ := json.Marshal(counters.Snapshot())
		return textResult(string(data)), nil
	case "env":
		cwd, _ := os.Getwd()
		return textResult(os.Getenv(stringArg(args, "name")) + "|" + cwd), nil
	case "sample":
		return toolSample(ctx, req)
	case "roots":
		return toolRoots(ctx, req)
	case "sleep":
		delay := time.Duration(intArg(args, "delayMs")) * time.Millisecond
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			return textResult("awake"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func toolProgress(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, error) {
	steps := intArg(args, "steps")
	if steps <= 0 {
		steps = 2
	}
	delay := time.Duration(intArg(args, "delayMs")) * time.Millisecond
	token := any(nil)
	if req.Params != nil {
		token = req.Params.GetProgressToken()
	}
	for i := 1; i <= steps; i++ {
		if token != nil {
			_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token,
				Progress:      float64(i),
				Total:         float64(steps),
			})
		}
		if i < steps {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		}
	}
	return textResult("progress-done"), nil
}

func toolLog(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, error) {
	level := stringArg(args, "level")
	if level == "" {
		level = "info"
	}
	if err := req.Session.Log(ctx, &mcp.LoggingMessageParams{Level: mcp.LoggingLevel(level), Data: stringArg(args, "text")}); err != nil {
		return nil, err
	}
	return textResult("logged"), nil
}

func toolNotify(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (*mcp.CallToolResult, error) {
	switch stringArg(args, "kind") {
	case "tools":
		return textResult("notified"), req.Session.NotifyToolListChanged(ctx, &mcp.ToolListChangedParams{})
	case "resources":
		return textResult("notified"), req.Session.NotifyResourceListChanged(ctx, &mcp.ResourceListChangedParams{})
	case "resource_updated":
		return textResult("notified"), req.Session.NotifyResourceUpdated(ctx, &mcp.ResourceUpdatedNotificationParams{URI: stringArg(args, "uri")})
	default:
		return nil, fmt.Errorf("unknown notify kind")
	}
}

func toolSample(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	res, err := req.Session.CreateMessage(ctx, &mcp.CreateMessageParams{
		MaxTokens: 8,
		Messages: []*mcp.SamplingMessage{{
			Role:    mcp.Role("user"),
			Content: &mcp.TextContent{Text: "ping"},
		}},
	})
	if err != nil {
		return nil, err
	}
	text := ""
	if content, ok := res.Content.(*mcp.TextContent); ok {
		text = content.Text
	}
	return textResult("sampled:" + text), nil
}

func toolRoots(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	res, err := req.Session.ListRoots(ctx, &mcp.ListRootsParams{})
	if err != nil {
		return nil, err
	}
	return textResult("roots:" + strconv.Itoa(len(res.Roots))), nil
}

func addResource(server *mcp.Server) {
	resource := &mcp.Resource{URI: "file:///demo", Name: "demo", MIMEType: "text/plain"}
	server.AddResource(resource, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "file:///demo", Text: "demo-content"}}}, nil
	})
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func intArg(args map[string]any, key string) int {
	switch value := args[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case json.Number:
		n, _ := value.Int64()
		return int(n)
	default:
		return 0
	}
}

// Handler builds a Streamable HTTP handler for the fixture. Legacy fixtures
// use a stateful session; modern fixtures use the stateless modern mode.
func (f *Fixture) Handler(mode string) http.Handler {
	getServer := func(*http.Request) *mcp.Server { return f.Server }
	if mode == ModeModern {
		return mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
			Stateless:    true,
			JSONResponse: f.Options.JSONResponse,
		})
	}
	return mcp.NewStreamableHTTPHandler(getServer, nil)
}

func resolveVersion() string {
	if path := os.Getenv(EnvVersionFile); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			if trimmed := strings.TrimSpace(string(data)); trimmed != "" {
				return trimmed
			}
		}
	}
	if value := os.Getenv(EnvVersion); value != "" {
		return value
	}
	return "1.0.0"
}

// StdioOptionsFromEnv builds fixture options from environment variables.
func StdioOptionsFromEnv() (string, Options) {
	mode := os.Getenv(EnvMode)
	if mode != ModeModern {
		mode = ModeLegacy
	}
	opts := Options{
		Version:     resolveVersion(),
		InitLogPath: os.Getenv(EnvInitLog),
	}
	if mode == ModeModern {
		opts.SupportedVersions = []string{"2026-07-28"}
	} else {
		opts.SupportedVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}
	}
	return mode, opts
}

// RunStdioFromEnv runs a stdio fixture server until stdin closes. It is meant
// to be called from a helper test process.
func RunStdioFromEnv() {
	_, opts := StdioOptionsFromEnv()
	fixture := New(opts)
	if line := os.Getenv(EnvStderr); line != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	if mode := os.Getenv(EnvMode); mode == "invalid-json" {
		runInvalidJSONStdio()
		return
	}
	if err := fixture.Server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, "fixture run error:", err)
	}
}

func runInvalidJSONStdio() {
	// Minimal raw stdio server: complete legacy initialize, then emit a broken line.
	decoder := json.NewDecoder(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	for {
		var msg map[string]any
		if err := decoder.Decode(&msg); err != nil {
			return
		}
		method, _ := msg["method"].(string)
		id, hasID := msg["id"]
		switch method {
		case "initialize":
			if hasID {
				_ = encoder.Encode(map[string]any{
					"jsonrpc": "2.0", "id": id,
					"result": map[string]any{
						"protocolVersion": "2025-11-25",
						"capabilities":    map[string]any{},
						"serverInfo":      map[string]any{"name": "bad-json", "version": "1.0.0"},
					},
				})
			}
		case "tools/list", "ping":
			fmt.Fprintln(os.Stdout, "{not valid json")
			return
		}
	}
}
