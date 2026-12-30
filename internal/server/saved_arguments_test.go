package server_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/server"
)

// loadArgumentScripts loads two saved scripts that call nothing: one requires no field, and one
// requires "application".
func loadArgumentScripts(t *testing.T) []scriptlibrary.Entry {
	t.Helper()
	dir := t.TempDir()
	source := "return {};\n"
	if err := os.WriteFile(filepath.Join(dir, "none.ts"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := func(name, input string) string {
		return fmt.Sprintf(`{"name":%q,"description":"Test.","owner":"test","source":"none.ts","sha256":"%x",
			"functions":[],"input_schema":%s,"output_schema":{"type":"object"}}`, name, sha256.Sum256([]byte(source)), input)
	}
	manifest := `{"version":1,"scripts":[` +
		entry("script_optional", `{"type":"object","properties":{"node":{"type":"string"}},"additionalProperties":false}`) + "," +
		entry("script_required", `{"type":"object","properties":{"application":{"type":"string"}},"required":["application"]}`) + `]}`
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := scriptlibrary.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestSavedScriptArgumentsThroughMCP(t *testing.T) {
	answer := func(server.Executor) server.Executor {
		return testExecutor(func(context.Context, runner.Request) (runner.Result, error) {
			return runner.Result{OK: true, Value: []byte(`{}`)}, nil
		})
	}
	h := start(t, setup{wrapExecutor: answer, profiles: []profileSetup{{name: "reviewed", scripts: loadArgumentScripts(t)}}})
	session := h.connectProfile(t, "reviewed", "")

	for name, args := range map[string]map[string]any{
		"omitted": {"script": "script_optional"},
		"null":    {"script": "script_optional", "arguments": nil},
	} {
		t.Run("a script with nothing required runs with arguments "+name, func(t *testing.T) {
			if reply := callSaved(t, session, args); !reply.OK {
				t.Fatalf("reply = %+v", reply.Error)
			}
		})
	}

	const value = "s3cret-argument-value"
	for _, tt := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"omitted", map[string]any{"script": "script_required"}, `missing required field "application"`},
		{"null", map[string]any{"script": "script_required", "arguments": nil}, `missing required field "application"`},
		{"an array", map[string]any{"script": "script_optional", "arguments": []any{value}}, "must be a JSON object, got array"},
		{"a string", map[string]any{"script": "script_optional", "arguments": value}, "must be a JSON object, got string"},
		{"a number", map[string]any{"script": "script_optional", "arguments": 987654}, "must be a JSON object, got integer"},
	} {
		t.Run("a refusal for arguments "+tt.name, func(t *testing.T) {
			result := call(t, session, "execute", tt.args)

			body := text(t, result)
			if !result.IsError || !strings.Contains(body, `"invalid_script_arguments"`) || !strings.Contains(body, strings.ReplaceAll(tt.want, `"`, `\"`)) {
				t.Fatalf("reply = %s, want invalid_script_arguments saying %q", body, tt.want)
			}
			if strings.Contains(body, value) || strings.Contains(body, "987654") {
				t.Errorf("reply repeats an argument value: %s", body)
			}
		})
	}
}
