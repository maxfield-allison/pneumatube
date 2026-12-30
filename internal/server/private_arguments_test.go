package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// privateRefusal is the one sentence a run that asked for a result handle is refused with.
const privateRefusal = "the script did not produce a result that could be stored"

// privateRunServer starts a server with result handles and one saved script that requires
// "application". Its executor fails every script with a message that stands for private data.
func privateRunServer(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	source := "return {};\n"
	manifest := fmt.Sprintf(`{"version":1,"scripts":[{"name":"script_required","description":"Test.","owner":"test",
		"source":"required.ts","sha256":"%x","functions":[],"output_schema":{"type":"object"},
		"input_schema":{"type":"object","properties":{"application":{"type":"string"}},"required":["application"]}}]}`,
		sha256.Sum256([]byte(source)))
	for name, content := range map[string]string{"required.ts": source, "manifest.json": manifest} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scripts, err := scriptlibrary.Load(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	failing := func(server.Executor) server.Executor {
		return testExecutor(func(context.Context, runner.Request) (runner.Result, error) {
			return runner.Result{Error: &runner.ErrorInfo{Type: "Error", Message: "private detail"}}, nil
		})
	}
	return start(t, setup{resultHandles: true, token: inboundToken, scripts: scripts, wrapExecutor: failing})
}

func TestASavedScriptsRefusedArgumentsReadTheSameWhenTheResultIsToBeStored(t *testing.T) {
	session := privateRunServer(t).connect(t, inboundToken)
	const value = "s3cret-argument-value"
	args := map[string]any{"script": "script_required", "arguments": map[string]any{"application": []any{value}}}
	plain := callSaved(t, session, args)
	args["store_result"] = true

	stored := callSaved(t, session, args)

	if plain.Error == nil || stored.Error == nil || stored.Error.Type != "invalid_script_arguments" {
		t.Fatalf("errors = %+v and %+v, want two refusals for the arguments", plain.Error, stored.Error)
	}
	if stored.Error.Message != plain.Error.Message || strings.Contains(stored.Error.Message, value) {
		t.Errorf("message = %q, want %q, without the argument value", stored.Error.Message, plain.Error.Message)
	}
}

func TestEveryOtherFailureOfARunToBeStoredKeepsTheFixedSentence(t *testing.T) {
	session := privateRunServer(t).connect(t, inboundToken)
	tests := []struct {
		name string
		args map[string]any
	}{
		{"a saved script that is not there", map[string]any{"script": "script_private_name"}},
		{"code and a script together", map[string]any{"script": "script_required", "code": "return 1"}},
		{"code with arguments", map[string]any{"code": "return 1", "arguments": map[string]any{"application": "a"}}},
		{"a script that fails as it runs", map[string]any{"code": "return 1"}},
		{"a saved script that fails as it runs", map[string]any{"script": "script_required", "arguments": map[string]any{"application": "a"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.args["store_result"] = true

			got := callSaved(t, session, tt.args)

			if got.Error == nil || got.Error.Message != privateRefusal || got.Error.Hint != "" {
				t.Errorf("error = %+v, want the fixed sentence without a write hint", got.Error)
			}
		})
	}
}

func TestStoredResultFailuresWarnAfterAWrite(t *testing.T) {
	const filler = "return 1;"
	const write = `await create_item({title: "private title"}); `
	const hint = "Check which changes already took effect before repeating any call."
	h := start(t, setup{
		resultHandles: true, token: inboundToken, withDeno: true,
		policy: policy.Config{AllowWrites: []string{"create_item"}},
		wrapExecutor: func(inner server.Executor) server.Executor {
			return testExecutor(func(ctx context.Context, req runner.Request) (runner.Result, error) {
				if req.Code == filler {
					return runner.Result{OK: true, Value: json.RawMessage(`1`)}, nil
				}
				return inner.Execute(ctx, req)
			})
		},
	})
	session := h.connect(t, inboundToken)
	for _, tt := range []struct {
		name, code, message string
		fill                bool
	}{
		{"script failed", write + `throw new Error("private detail");`, privateRefusal, false},
		{"store full", write + `return "private result";`, "the handle store is full", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.fill {
				for range 128 {
					stored := callSaved(t, session, map[string]any{"code": filler, "store_result": true})
					if !stored.OK || stored.Handle == nil {
						t.Fatalf("could not fill the handle store: %+v", stored)
					}
				}
			}

			got := callSaved(t, session, map[string]any{"code": tt.code, "store_result": true})

			if got.Error == nil || got.Error.Message != tt.message || got.Error.Hint != hint {
				t.Fatalf("error = %+v, want message %q and hint %q", got.Error, tt.message, hint)
			}
			if got.OK || got.Handle != nil || string(got.Result) != "null" || len(got.Logs) != 0 || len(got.Calls) != 0 ||
				got.Error.Function != "" || got.Error.Source != "" || got.Error.Stub != "" {
				t.Errorf("stored failure leaked script details: %+v, error = %+v", got, got.Error)
			}
		})
	}
}

// A request the SDK would refuse quotes the refused value, so a run to be stored must not reach
// that check with "arguments" that is not an object.
func TestAMalformedRunToBeStoredNeverQuotesItsArguments(t *testing.T) {
	const value = "s3cret-argument-value"
	tests := []struct {
		name string
		args map[string]any
	}{
		{"no script", map[string]any{"arguments": value}},
		{"a null script", map[string]any{"script": nil, "arguments": value}},
		{"a number for a script", map[string]any{"script": 5, "arguments": value}},
		{"a list for a script", map[string]any{"script": []any{value}, "arguments": value}},
		{"code and no script", map[string]any{"code": "return 1", "arguments": []any{value}}},
	}
	h := privateRunServer(t)
	session := h.connect(t, inboundToken)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.args["store_result"] = true

			got := text(t, call(t, session, server.ToolExecute, tt.args))

			if strings.Contains(got, value) || !strings.Contains(got, privateRefusal) {
				t.Errorf("reply = %s, want the fixed sentence without the value", got)
			}
			if logs := h.logs.String(); strings.Contains(logs, value) {
				t.Errorf("the logs hold the value:\n%s", logs)
			}
		})
	}
}

func TestResultHandleDocumentationIncludesTheUnscopedRefusal(t *testing.T) {
	session := start(t, setup{}).connect(t, "")
	reply := callSaved(t, session, map[string]any{"code": "return 1", "store_result": true})
	const message = "result handles are unavailable for this connection"
	if reply.Error == nil || reply.Error.Type != "handle_unavailable" || reply.Error.Message != message {
		t.Fatalf("error = %+v, want handle_unavailable with %q", reply.Error, message)
	}
	docs, err := os.ReadFile("../../docs/result-handles.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docs), message) {
		t.Errorf("result-handles.md omits the unscoped connection message %q", message)
	}
}
