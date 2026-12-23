package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/dolfly/runvm/internal/policy"
)

// maxInFlight bounds concurrent requests. A model that fires fifty tool calls
// at once gets backpressure here rather than fifty child processes.
const maxInFlight = 32

// DefaultToolTimeout bounds a single tools/call so a stuck backend cannot
// wedge the session. Tools that need longer (a page load, a slow emulator
// boot) still answer within this budget, because the work they wait on is
// themselves bounded.
const DefaultToolTimeout = 120 * time.Second

// Handler runs one tool. Returning an error surfaces as a tool result with
// isError set, not as a JSON-RPC error: the model should see and react to it.
type Handler func(ctx context.Context, args json.RawMessage) (any, error)

// Tool is one callable capability.
type Tool struct {
	Name        string
	Description string
	InputSchema any
	Handler     Handler

	// Policy declares the tool's static policy metadata: its dangerous-action
	// category and the capability axes it needs. The zero value is a safe,
	// read-only tool that needs no capability axis.
	Policy policy.Meta
	// PolicyContext derives the per-call site and risk-context fields from
	// the arguments. Nil means the call carries no site or context.
	PolicyContext func(args json.RawMessage) policy.CallContext
}

// Mutates reports whether calling the tool changes runvm state: writes,
// uploads, session open/close, code execution, hooks/stubs. It is derived
// from the tool's own policy declaration — a non-zero Action or Axis is
// state-changing, the zero Meta is a safe, read-only tool — so the console
// debug page and the approval gate classify a tool identically, and a future
// tool is classified by what it declares rather than by editing a list.
func (t *Tool) Mutates() bool {
	return t.Policy.Action != policy.ActionNone || t.Policy.Axes != 0
}

// Server is a tool-only MCP server over a stream pair.
type Server struct {
	name    string
	version string
	tools   map[string]*Tool
	order   []string

	// cancels maps a request id to the cancel function of the call running
	// under it, so notifications/cancelled can actually stop work instead of
	// being a polite no-op.
	cancelMu sync.Mutex
	cancels  map[string]context.CancelFunc

	resourceMu      sync.Mutex
	resources       []Resource
	resourceListers []func() []Resource
	promptMu        sync.Mutex
	prompts         []Prompt

	// policy is the optional approval/capability gate. It is nil until
	// SetPolicy is called, in which case every tools/call is judged before the
	// handler runs.
	policy      *policy.Engine
	policyAgent string
	policyEnv   string

	// callObserver, when set, runs after every tools/call completes with the
	// tool name and the handler's error (nil on success). It lets the owner
	// keep lightweight counters without the server knowing what they mean.
	callObserver func(name string, err error)
}

// NewServer creates an empty server. Tools are added before Serve.
func NewServer(name, version string) *Server {
	return &Server{name: name, version: version, tools: map[string]*Tool{}, cancels: map[string]context.CancelFunc{}}
}

// Add registers a tool. Re-adding a name replaces it in place, which keeps
// tools/list stable if a caller builds the registry twice.
func (s *Server) Add(t Tool) {
	if _, ok := s.tools[t.Name]; !ok {
		s.order = append(s.order, t.Name)
	}
	tool := t
	s.tools[t.Name] = &tool
}

// Tools returns the registered tools in registration order.
func (s *Server) Tools() []*Tool {
	out := make([]*Tool, 0, len(s.order))
	for _, n := range s.order {
		out = append(out, s.tools[n])
	}
	return out
}

// Tool returns the registered tool with the given name, or nil when there is
// no such tool. The console debug page uses it to gate state-changing calls.
func (s *Server) Tool(name string) *Tool {
	return s.tools[name]
}

// SetCallObserver installs a hook run after each tools/call completes. It is
// called with the tool name and the handler's error (nil on success), covering
// both the success and the timed-out/failed paths.
func (s *Server) SetCallObserver(fn func(name string, err error)) {
	s.callObserver = fn
}

// SetPolicy installs the approval/capability gate and the connection identity
// it evaluates calls against. agent is the connection-level minimal identity
// (a stdio process instance, or an HTTP token-derived id); env names the
// environment. Both feed the grant scope and the approval binding.
func (s *Server) SetPolicy(e *policy.Engine, agent, env string) {
	s.policy = e
	s.policyAgent = agent
	s.policyEnv = env
}

// Call dispatches one JSON-RPC message in-process and returns its response
// envelope (nil for notifications). The HTTP console's debug page uses this to
// exercise the server without a network round-trip, so a read-only debug view
// never has to hold MCP credentials of its own.
func (s *Server) Call(ctx context.Context, msg json.RawMessage) *Response {
	return s.handle(ctx, msg)
}

// Serve reads newline-delimited JSON-RPC from in and writes replies to out
// until the stream closes or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	// MCP arguments (a whole JS file, a symbol list) exceed the 64 KiB
	// default; 16 MiB is far past anything a model sends in one call.
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)

	enc := json.NewEncoder(out)
	var (
		mu       sync.Mutex // guards enc and writeErr
		writeErr error
		wg       sync.WaitGroup
	)
	slots := make(chan struct{}, maxInFlight)

	// Requests run concurrently and answers may come back out of order, which
	// JSON-RPC allows: a slow h5_open must not block a call against a session
	// that is already open. Ordering that matters (a page's own script calls,
	// one engine's calls) is enforced by the backend, not here.
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			break
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		buf := append([]byte(nil), line...)

		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()

			// One writer, many goroutines: replies and progress share the
			// mutex so a notification can never split a JSON line.
			reqCtx := withEmitter(ctx, func(method string, params any) {
				mu.Lock()
				defer mu.Unlock()
				if err := enc.Encode(map[string]any{"jsonrpc": JSONRPCVersion, "method": method, "params": params}); err != nil && writeErr == nil {
					writeErr = err
				}
			})
			resp := s.handle(reqCtx, buf)
			if resp == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if err := enc.Encode(resp); err != nil && writeErr == nil {
				writeErr = err
			}
		}()
	}
	wg.Wait()

	mu.Lock()
	err := writeErr
	mu.Unlock()
	if err != nil {
		return fmt.Errorf("mcp: write response: %w", err)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("mcp: read stdin: %w", err)
	}
	return nil
}

// handle decodes and dispatches one message, returning nil for notifications.
func (s *Server) handle(ctx context.Context, line []byte) *Response {
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return &Response{JSONRPC: JSONRPCVersion, Error: rpcErrorf(CodeParseError, "invalid JSON: %v", err)}
	}

	// Cancellation arrives as a notification naming the request to stop.
	if req.Method == "notifications/cancelled" {
		s.cancelRequest(req.Params)
		return nil
	}

	// Progress rides on the request context: a transport installs the sink,
	// the tool layer calls mcp.Notify, and a client that sent no token sees
	// nothing at all.
	if opts := progressToken(req.Params); opts != nil {
		ctx = withNotifier(ctx, func(progress float64, message string) {
			s.emit(ctx, progressParams{ProgressToken: opts, Progress: progress, Total: 1, Message: message})
		})
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !req.IsNotification() {
		s.registerCancel(req.ID, cancel)
		defer s.unregisterCancel(req.ID)
	}

	resp := &Response{JSONRPC: JSONRPCVersion, ID: req.ID}
	result, rerr := s.dispatch(ctx, &req)
	if req.IsNotification() {
		return nil
	}
	if rerr != nil {
		resp.Error = rerr
		return resp
	}
	resp.Result = result
	return resp
}

func (s *Server) dispatch(ctx context.Context, req *Request) (any, *RPCError) {
	switch req.Method {
	case "initialize":
		return s.initialize(req.Params), nil
	case "notifications/initialized", "notifications/cancelled":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return s.listTools(), nil
	case "tools/call":
		return s.callTool(ctx, req.Params)
	case "resources/list":
		return s.listResources(), nil
	case "resources/read":
		return s.readResource(ctx, req.Params)
	case "prompts/list":
		return s.listPrompts(), nil
	case "prompts/get":
		return s.getPrompt(req.Params)
	default:
		return nil, rpcErrorf(CodeMethodNotFound, "method %q is not supported", req.Method)
	}
}

func (s *Server) initialize(params json.RawMessage) any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	capabilities := map[string]any{
		"tools": map[string]any{"listChanged": false},
	}
	// Only advertise what is actually there: a client that sees resources or
	// prompts will call them, and an empty catalog is a worse answer than not
	// declaring the capability.
	if len(s.allResources()) > 0 {
		capabilities["resources"] = map[string]any{"listChanged": true}
	}
	s.promptMu.Lock()
	hasPrompts := len(s.prompts) > 0
	s.promptMu.Unlock()
	if hasPrompts {
		capabilities["prompts"] = map[string]any{"listChanged": false}
	}
	return map[string]any{
		"protocolVersion": negotiateVersion(p.ProtocolVersion),
		"capabilities":    capabilities,
		"serverInfo":      map[string]any{"name": s.name, "version": s.version},
		"instructions": "runvm exposes throwaway test environments: android_* drives " +
			"a native Android .so inside golem's emulator, h5_* drives a real WebKit page " +
			"through webframe. Open a session, call it, then close it.",
	}
}

func (s *Server) listTools() any {
	infos := make([]toolInfo, 0, len(s.order))
	for _, t := range s.Tools() {
		infos = append(infos, toolInfo{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	}
	return map[string]any{"tools": infos}
}

func (s *Server) callTool(ctx context.Context, params json.RawMessage) (any, *RPCError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		// _policy is the runvm extension that carries a one-time approval id
		// on the re-send of a previously asked call.
		Policy *struct {
			ApprovalID string `json:"approval_id"`
		} `json:"_policy"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, rpcErrorf(CodeInvalidParams, "tools/call params: %v", err)
	}
	tool, ok := s.tools[p.Name]
	if !ok {
		return nil, rpcErrorf(CodeInvalidParams, "unknown tool %q", p.Name)
	}
	if len(p.Arguments) == 0 {
		p.Arguments = json.RawMessage("{}")
	}
	approvalID := ""
	if p.Policy != nil {
		approvalID = p.Policy.ApprovalID
	}

	// The approval/capability gate runs before the handler and is the only
	// place a call can be admitted, asked, denied or judged stale. The
	// handler itself has no path to approve anything.
	if out, gated := s.policyCheck(tool, p.Name, p.Arguments, approvalID); gated {
		switch out.Decision {
		case policy.DecisionAllow, policy.DecisionGrant:
			// admitted: fall through to the handler
		default:
			return policyResult(out), nil
		}
	}

	cctx, cancel := context.WithTimeout(ctx, DefaultToolTimeout)
	defer cancel()

	value, err := tool.Handler(cctx, p.Arguments)
	if s.callObserver != nil {
		s.callObserver(p.Name, err)
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return callResult{IsError: true, Content: []any{textContent{Type: "text",
				Text: fmt.Sprintf("%s timed out after %s", p.Name, DefaultToolTimeout)}}}, nil
		}
		return callResult{IsError: true, Content: []any{textContent{Type: "text",
			Text: err.Error()}}}, nil
	}
	if img, ok := value.(Image); ok {
		content := make([]any, 0, 2)
		if img.Caption != "" {
			content = append(content, textContent{Type: "text", Text: img.Caption})
		}
		content = append(content, imageContent{Type: "image", Data: base64.StdEncoding.EncodeToString(img.Data), MimeType: img.MimeType})
		return callResult{Content: content}, nil
	}
	return callResult{Content: []any{textContent{Type: "text", Text: toJSON(value)}}}, nil
}

// policyCheck judges one call against the installed gate. It returns
// gated=false when no engine is installed, in which case the call proceeds
// unjudged (the historical, policy-free behaviour).
func (s *Server) policyCheck(tool *Tool, name string, args json.RawMessage, approvalID string) (policy.Outcome, bool) {
	e := s.policy
	if e == nil {
		return policy.Outcome{}, false
	}
	call := policy.Call{
		Agent:      s.policyAgent,
		Env:        s.policyEnv,
		Tool:       name,
		Action:     tool.Policy.Action,
		Axes:       tool.Policy.Axes,
		Params:     args,
		ApprovalID: approvalID,
	}
	if tool.PolicyContext != nil {
		cc := tool.PolicyContext(args)
		call.Axes |= cc.Axes
		call.Site = cc.Site
		call.Amount = cc.Amount
		call.NewTab = cc.NewTab
		call.Download = cc.Download
	}
	return e.Check(call), true
}

// policyResult renders a non-admitting decision as a tool result: ask is a
// normal result the caller relays to a user, deny and stale are errors (the
// action did not run).
func policyResult(out policy.Outcome) callResult {
	switch out.Decision {
	case policy.DecisionAsk:
		return callResult{Content: []any{textContent{Type: "text", Text: toJSON(map[string]any{
			"approval_pending": true,
			"approval_id":      out.ApprovalID,
			"reason":           out.Reason,
		})}}}
	case policy.DecisionStale:
		return callResult{IsError: true, Content: []any{textContent{Type: "text", Text: toJSON(map[string]any{
			"stale":       true,
			"approval_id": out.ApprovalID,
			"reason":      out.Reason,
		})}}}
	default: // deny, and any future non-admitting tier
		return callResult{IsError: true, Content: []any{textContent{Type: "text", Text: toJSON(map[string]any{
			"denied": true,
			"reason": out.Reason,
		})}}}
	}
}

// toJSON renders a tool result. Strings pass through unchanged so a JS
// evaluation result reads as itself rather than as a quoted JSON string.
func toJSON(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

// emit writes a notification. Transports override it by installing their own
// writer in the context; the default is a no-op so stdio callers never see
// notifications they did not ask for.
func (s *Server) emit(ctx context.Context, params progressParams) {
	if f, ok := ctx.Value(emitKey{}).(func(method string, params any)); ok && f != nil {
		f("notifications/progress", params)
	}
}

// progressToken pulls _meta.progressToken out of a request's params.
func progressToken(params json.RawMessage) any {
	if len(params) == 0 {
		return nil
	}
	var p struct {
		Meta struct {
			ProgressToken any `json:"progressToken"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil
	}
	if p.Meta.ProgressToken == nil {
		return nil
	}
	if str, ok := p.Meta.ProgressToken.(string); ok && str == "" {
		return nil
	}
	return p.Meta.ProgressToken
}

type emitKey struct{}

func withEmitter(ctx context.Context, f func(method string, params any)) context.Context {
	return context.WithValue(ctx, emitKey{}, f)
}

func (s *Server) registerCancel(id json.RawMessage, cancel context.CancelFunc) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	s.cancels[string(id)] = cancel
}

func (s *Server) unregisterCancel(id json.RawMessage) {
	s.cancelMu.Lock()
	defer s.cancelMu.Unlock()
	delete(s.cancels, string(id))
}

// cancelRequest stops the call the client named. An unknown id is ignored:
// the call may have finished between the cancel being sent and arriving.
func (s *Server) cancelRequest(params json.RawMessage) {
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if err := json.Unmarshal(params, &p); err != nil || len(p.RequestID) == 0 {
		return
	}
	s.cancelMu.Lock()
	cancel := s.cancels[string(p.RequestID)]
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}
