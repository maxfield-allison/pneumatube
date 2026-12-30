package scriptlibrary_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
)

// writeManifest writes a one-script manifest whose functions array is the given JSON and returns its path.
func writeManifest(t *testing.T, functions string) string {
	t.Helper()
	dir := t.TempDir()
	source := "return {};\n"
	if err := os.WriteFile(filepath.Join(dir, "count.ts"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"version":1,"scripts":[{"name":"script_count","description":"Count.","owner":"test",
		"source":"count.ts","sha256":"%x","functions":%s,
		"input_schema":{"type":"object"},"output_schema":{"type":"object"}}]}`, sha256.Sum256([]byte(source)), functions)
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadReadsBothFunctionForms(t *testing.T) {
	path := writeManifest(t, `["list_widgets", {"function":"list_items","tool":"list-items"}, {"function":"same","tool":"same"}]`)

	entries, err := scriptlibrary.Load(path)

	if err != nil {
		t.Fatal(err)
	}
	want := []scriptlibrary.Dependency{{Function: "list_widgets"}, {Function: "list_items", Tool: "list-items"}, {Function: "same", Tool: "same"}}
	if !slices.Equal(entries[0].Functions, want) {
		t.Fatalf("functions = %+v, want %+v", entries[0].Functions, want)
	}
}

func TestLoadRefusesAFunctionThatIsNeitherFormOrIsAMalformedObject(t *testing.T) {
	tests := []struct {
		name      string
		functions string
		want      string
	}{
		{"a number", `[3]`, "a function must be a string or an object"},
		{"null", `[null]`, "a function must be a string or an object"},
		{"an array", `[["a"]]`, "a function must be a string or an object"},
		{"an object with an unknown field", `[{"function":"a_b","tool":"a-b","note":"x"}]`, `unknown field "note"`},
		{"an object with a misspelled tool field", `[{"function":"a_b","tols":"a-b"}]`, `unknown field "tols"`},
		{"an object with a repeated key", `[{"function":"a_b","tool":"a-b","tool":"a-b"}]`, `duplicate field "tool"`},
		{"an object with a non-canonical key", `[{"function":"a_b","Tool":"a-b"}]`, `unknown field "Tool"`},
		{"an object without a tool", `[{"function":"a_b"}]`, `needs "function" and a non-empty "tool"`},
		{"an object without a function", `[{"tool":"a-b"}]`, `needs "function" and a non-empty "tool"`},
		{"an object with an empty tool", `[{"function":"a_b","tool":""}]`, `needs "function" and a non-empty "tool"`},
		{"an object whose function is not a name", `[{"function":"A-b","tool":"a-b"}]`, `invalid or duplicate function "A-b"`},
		{"an object whose tool is not a string", `[{"function":"a_b","tool":3}]`, "function object"},
		{"a duplicate within one form", `["a_b","a_b"]`, `invalid or duplicate function "a_b"`},
		{"a duplicate across the two forms", `["a_b",{"function":"a_b","tool":"a-b"}]`, `invalid or duplicate function "a_b"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := scriptlibrary.Load(writeManifest(t, tt.functions))

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestLoadRequiresUniqueCanonicalManifestFields(t *testing.T) {
	for _, tt := range []struct{ old, replacement, want string }{
		{`"version":1`, `"version":1,"version":1`, `duplicate field "version"`},
		{`"version":1`, `"Version":1`, `unknown field "Version"`},
		{`"name":"script_count"`, `"name":"script_count","name":"script_count"`, `duplicate field "name"`},
		{`"name":"script_count"`, `"Name":"script_count"`, `unknown field "Name"`},
	} {
		t.Run(tt.want, func(t *testing.T) {
			path := writeManifest(t, `[]`)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), tt.old, tt.replacement, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = scriptlibrary.Load(path)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}
