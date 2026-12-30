package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

const scriptToolNote = "Call saved scripts listed as tools by name."

func TestScriptToolsExposeTheirSchemasAndUseTheSavedScriptRunner(t *testing.T) {
	observer := newObserver(t)
	var runs atomic.Int32
	executor := func(server.Executor) server.Executor {
		return testExecutor(func(_ context.Context, req runner.Request) (runner.Result, error) {
			runs.Add(1)
			if !slices.Equal(req.Functions, []string{"legacy_search_docs"}) || req.Limits.MaxCalls != 7 {
				return runner.Result{}, errors.New("incorrect script scope or limits")
			}
			return runner.Result{OK: true, Value: []byte(`{"text":"undefined"}`)}, nil
		})
	}
	h := start(t, setup{scripts: append(loadDocsScript(t, pinnedDocs), loadArgumentScripts(t)...),
		scriptTools: []string{docsScript, "script_required"}, limits: runner.Limits{MaxCalls: 7},
		wrapExecutor: executor, observer: observer})
	session := h.connect(t, "")
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		switch tool.Name {
		case docsScript:
			input, _ := json.Marshal(tool.InputSchema)
			output, _ := json.Marshal(tool.OutputSchema)
			if tool.Description != "Search the docs once." ||
				string(input) != `{"additionalProperties":false,"type":"object"}` ||
				string(output) != `{"additionalProperties":false,"properties":{"text":{"type":"string"}},"required":["text"],"type":"object"}` {
				t.Fatalf("unexpected script tool metadata: %+v", tool)
			}
		case "search", "execute":
			if strings.Count(tool.Description, scriptToolNote) != 1 {
				t.Errorf("%s description = %q, want the script tool note once", tool.Name, tool.Description)
			}
		}
	}
	instructions := session.InitializeResult().Instructions
	if strings.Count(instructions, scriptToolNote) != 1 || strings.Contains(instructions, docsScript) ||
		strings.Contains(instructions, "script_required") || !strings.Contains(instructions, "script_optional") {
		t.Errorf("unexpected instructions: %q", instructions)
	}
	search := text(t, call(t, session, "search", map[string]any{"query": "", "limit": 25}))
	if strings.Contains(search, docsScript) || !strings.Contains(search, "script_optional") {
		t.Errorf("unexpected search reply: %q", search)
	}

	result := call(t, session, docsScript, nil)
	const wantResult = `{"text":"undefined"}`
	structured, err := json.Marshal(result.StructuredContent)
	if err != nil || result.IsError || string(structured) != wantResult || len(result.Content) != 2 ||
		result.Content[0].(*mcp.TextContent).Text != wantResult || !strings.Contains(result.Content[1].(*mcp.TextContent).Text, "Warning:") {
		t.Fatalf("unexpected script tool result: %+v, %s, %v", result, structured, err)
	}
	bad := call(t, session, "script_required", map[string]any{"application": 987654})
	if body := text(t, bad); !bad.IsError || !strings.Contains(body, "invalid_script_arguments") || strings.Contains(body, "987654") {
		t.Fatalf("unexpected argument refusal: %q", body)
	}
	if runs.Load() != 1 {
		t.Fatalf("executor ran %d times, want one", runs.Load())
	}
	wantSample(t, scrape(t, observer), scriptRunSeries("script_tool", "ok"), 1)
	wantSample(t, scrape(t, observer), scriptRunSeries("script_tool", "error"), 1)
	wantSample(t, scrape(t, observer), scriptRunSeries("saved", "ok"), 0)
	lines := h.logs.linesWithMsg(t, "script")
	if len(lines) != 2 || lines[0]["saved_script"] != docsScript || lines[0]["script_tool"] != true {
		t.Fatalf("missing saved script audit: %v", lines)
	}
}

func TestScriptToolRejectsResultThatDoesNotMatchTheSchema(t *testing.T) {
	executor := func(server.Executor) server.Executor {
		return testExecutor(func(context.Context, runner.Request) (runner.Result, error) {
			return runner.Result{OK: true, Value: []byte(`{"text":42}`)}, nil
		})
	}
	h := start(t, setup{scripts: loadDocsScript(t, pinnedDocs), scriptTools: []string{docsScript}, wrapExecutor: executor})

	res := call(t, h.connect(t, ""), docsScript, nil)

	if !res.IsError || res.StructuredContent != nil || !strings.Contains(text(t, res), "invalid_script_result") {
		t.Fatalf("unexpected schema refusal: %+v", res)
	}
}

func TestScriptToolFlagsIncompleteDiagnosticsWithoutEchoingTheirContents(t *testing.T) {
	const (
		value             = `{"text":"report"}`
		privateDiagnostic = "private-call-data"
		diagnosticHint    = " If execute is available, run the saved script there to get diagnostics. A new run may give a different result."
	)
	tests := []struct {
		name    string
		result  runner.Result
		warning string
	}{
		{
			name: "caught failure",
			result: runner.Result{Calls: []runner.CallSummary{
				{Name: "legacy_search_docs", Outcome: runner.OutcomeOK},
				{Name: privateDiagnostic, Outcome: runner.OutcomeError, Error: privateDiagnostic},
			}},
			warning: "Some function calls did not succeed. The result may be partial.",
		},
		{
			name:    "omitted calls",
			result:  runner.Result{OmittedCalls: 3, OmittedCallErrorFunctions: []string{privateDiagnostic}},
			warning: "The call summary omitted some calls. The result may be partial.",
		},
		{
			name:    "logs retained",
			result:  runner.Result{Logs: []string{privateDiagnostic}},
			warning: "The script produced logs.",
		},
		{
			name:    "logs truncated",
			result:  runner.Result{LogsTruncated: true},
			warning: "The script's logs were truncated.",
		},
		{
			name:   "clean result",
			result: runner.Result{Calls: []runner.CallSummary{{Name: "legacy_search_docs", Outcome: runner.OutcomeOK}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			observer := newObserver(t)
			run := tt.result
			run.OK, run.Value = true, json.RawMessage(value)
			h := start(t, setup{
				scripts: loadDocsScript(t, pinnedDocs), scriptTools: []string{docsScript}, observer: observer,
				wrapExecutor: func(server.Executor) server.Executor {
					return testExecutor(func(context.Context, runner.Request) (runner.Result, error) { return run, nil })
				},
			})

			reply := call(t, h.connect(t, ""), docsScript, nil)

			structured, err := json.Marshal(reply.StructuredContent)
			if err != nil || reply.IsError || string(structured) != value {
				t.Fatalf("structured result = %s, error=%v, isError=%v", structured, err, reply.IsError)
			}
			wantTexts := []string{value}
			if tt.warning != "" {
				wantTexts = append(wantTexts, "Warning: "+tt.warning+diagnosticHint)
			}
			var gotTexts []string
			var bytes int
			for _, block := range reply.Content {
				message, ok := block.(*mcp.TextContent)
				if !ok || strings.Contains(message.Text, privateDiagnostic) {
					t.Fatal("unexpected content block or leaked diagnostic data")
				}
				gotTexts = append(gotTexts, message.Text)
				bytes += len(message.Text)
			}
			if !slices.Equal(gotTexts, wantTexts) {
				t.Errorf("text blocks = %q, want %q", gotTexts, wantTexts)
			}
			wantSample(t, scrape(t, observer), `pneumatube_reply_bytes_sum{outcome="ok"}`, float64(bytes))
		})
	}
}

func TestScriptToolListChangesWhenADependencyChanges(t *testing.T) {
	h := start(t, setup{scripts: loadDocsScript(t, pinnedDocs), scriptTools: []string{docsScript}, hideCoreTools: true})
	missing := withoutDocsTool(h.tools)
	h.srv.SetTools(missing)
	changes := make(chan struct{}, 1)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changes <- struct{}{}:
			default:
			}
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.url}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	assertList := func(want ...string) {
		t.Helper()
		list, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		if !slices.Equal(names, want) {
			t.Fatalf("listed tools = %v, want %v", names, want)
		}
	}
	waitChange := func() {
		t.Helper()
		select {
		case <-changes:
		case <-ctx.Done():
			t.Fatal("no tools/list_changed notification")
		}
	}
	assertList()
	h.srv.SetTools(h.tools)
	waitChange()
	assertList(docsScript)
	h.srv.SetTools(missing)
	waitChange()
	assertList()
	if result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: docsScript}); err == nil && !result.IsError {
		t.Fatalf("unavailable script could be called: %+v", result)
	}
}

func TestScriptToolCancelsWhenTheHTTPRequestDisconnects(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	executor := func(server.Executor) server.Executor {
		return testExecutor(func(ctx context.Context, _ runner.Request) (runner.Result, error) {
			close(started)
			<-ctx.Done()
			close(stopped)
			return runner.Result{Error: &runner.ErrorInfo{Type: runner.ErrTypeCanceled}}, nil
		})
	}
	h := start(t, setup{scripts: loadDocsScript(t, pinnedDocs), scriptTools: []string{docsScript}, wrapExecutor: executor})
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	requestCtx, disconnect := context.WithCancel(ctx)
	defer disconnect()
	body := `{"jsonrpc":"2.0","id":101,"method":"tools/call","params":{"name":"` + docsScript + `","arguments":{}}}`
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, h.url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2025-11-25")
	done := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if res != nil {
			_ = res.Body.Close() // the test cares only that the request disconnected
		}
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("request returned before starting the runner: %v", err)
	case <-ctx.Done():
		t.Fatal("script tool did not reach the runner")
	}

	disconnect()

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("script runner still active after the HTTP caller disconnected")
	}
}
