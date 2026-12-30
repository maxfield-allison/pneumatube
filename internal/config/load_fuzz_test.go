package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/config"
)

// FuzzLoad loads arbitrary YAML with arbitrary PNEUMATUBE_* overrides. A configuration that loads
// must load to the same value every time, and must pass its own validation again.
func FuzzLoad(f *testing.F) {
	for _, seed := range loadSeeds() {
		f.Add([]byte(seed.yaml), seed.env)
	}
	for _, path := range []string{"../../examples/profiles/pneumatube.yaml", "../../deploy/compose/pneumatube.yaml"} {
		if data, err := os.ReadFile(path); err == nil {
			f.Add(data, "PNEUMATUBE_SERVER_TOKEN=x\nPNEUMATUBE_SMALL_TOKEN=y")
		}
	}
	dir := f.TempDir()
	path := filepath.Join(dir, "pneumatube.yaml")
	f.Fuzz(func(t *testing.T, data []byte, envText string) {
		if readsOutsideTheDirectory(data) {
			return // the input names a file to read; a fuzz target must not follow it
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		lookup := fuzzEnv(envText)
		first, err := config.Load(path, lookup)
		if err != nil {
			return
		}
		second, err := config.Load(path, lookup)
		if err != nil {
			t.Fatalf("a configuration that loaded did not load the second time: %v", err)
		}
		if !sameValue(reflect.ValueOf(first), reflect.ValueOf(second), map[[2]uintptr]bool{}) {
			t.Fatalf("loading the same file twice gave different configurations:\n%+v\n%+v", first, second)
		}
		l := first.Limits.Runner()
		if l.WallTime <= 0 || l.CallTimeout <= 0 || l.MaxCalls <= 0 || l.MaxParallelCalls <= 0 || l.MaxCodeBytes <= 0 || l.MaxResultBytes <= 0 || l.MaxLogBytes <= 0 {
			t.Fatalf("a loaded configuration holds a non-positive limit: %+v", l)
		}
	})
}

// sameValue compares two values by what they hold. It follows pointers and interfaces to what
// they point at, reads unexported fields, and ignores function values (a loaded Config keeps
// the environment lookup it resolved against, and a func is never equal to another under
// reflect.DeepEqual). Every other field kind must match exactly.
func sameValue(a, b reflect.Value, visited map[[2]uintptr]bool) bool {
	if a.Kind() != b.Kind() || a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return true
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		pair := [2]uintptr{a.Pointer(), b.Pointer()}
		if visited[pair] {
			return true
		}
		visited[pair] = true
		return sameValue(a.Elem(), b.Elem(), visited)
	case reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return sameValue(a.Elem(), b.Elem(), visited)
	case reflect.Struct:
		for i := range a.NumField() {
			if !sameValue(a.Field(i), b.Field(i), visited) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if a.Kind() == reflect.Slice && a.IsNil() != b.IsNil() || a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !sameValue(a.Index(i), b.Index(i), visited) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.IsNil() != b.IsNil() || a.Len() != b.Len() {
			return false
		}
		for _, key := range a.MapKeys() {
			other := b.MapIndex(key)
			if !other.IsValid() || !sameValue(a.MapIndex(key), other, visited) {
				return false
			}
		}
		return true
	case reflect.Bool:
		return a.Bool() == b.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return a.Int() == b.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return a.Uint() == b.Uint()
	case reflect.Float32, reflect.Float64:
		return a.Float() == b.Float()
	case reflect.String:
		return a.String() == b.String()
	default:
		return false // a kind this helper does not know must fail loudly, not pass
	}
}

// fuzzEnv reads NAME=value lines as an environment. A _FILE variable is dropped, because it
// names a file to read.
func fuzzEnv(text string) config.LookupEnv {
	env := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok && !strings.HasSuffix(name, "_FILE") {
			env[name] = value
		}
	}
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

// readsOutsideTheDirectory reports whether a file-reading key of the configuration holds a path
// with a directory part, which could point at a device or a pipe the fuzz run would block on.
func readsOutsideTheDirectory(data []byte) bool {
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil {
		return false
	}
	return nodeNamesAPath(&doc, 0)
}

func nodeNamesAPath(n *yaml.Node, depth int) bool {
	if n == nil || depth > 200 {
		return n != nil
	}
	if n.Kind == yaml.AliasNode {
		return nodeNamesAPath(n.Alias, depth+1)
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			switch n.Content[i].Value {
			case "file", "hints_file", "script_library_file":
				if v := n.Content[i+1]; v.Kind != yaml.ScalarNode || strings.ContainsAny(v.Value, "/\\") {
					return true
				}
			}
		}
	}
	for _, child := range n.Content {
		if nodeNamesAPath(child, depth+1) {
			return true
		}
	}
	return false
}

type loadSeed struct {
	yaml string
	env  string
}

func loadSeeds() []loadSeed {
	const head = "upstream:\n  name: demo\n  url: https://tools.example.com/mcp\n"
	return []loadSeed{
		{head, ""},
		{head + "limits:\n  wall_time: 5s\n  max_calls: 10\n", "PNEUMATUBE_LIMITS_MAX_CALLS=7\nPNEUMATUBE_STUBS=compact"},
		{head + "runners:\n  deno: runner:7600\n  python: local\n", "PNEUMATUBE_RUNNERS_PYTHON=host:1"},
		{head + "profiles:\n  small:\n    stubs: compact\n    limits:\n      max_calls: 3\n", ""},
		{head + "limits:\n  max_result_bytes: 1\n  max_log_bytes: 1\n", ""},
		{head + "limits:\n  max_parallel_calls: 1001\n", ""},
		{head + "limits:\n  max_response_bytes: 9223372036854775807\n", ""},
		{head + "limits:\n  wall_time: 9223372036854775807ns\n  call_timeout: -1s\n", ""},
		{head + "limits:\n  max_calls: -1\n", "PNEUMATUBE_LIMITS_MAX_CALLS=99999999999999999999"},
		{head + "limits:\n  wall_time: 10s\n  wall_time: 20s\n", ""}, // duplicate key
		{head + "upstream: &a {name: x, url: \"http://u\"}\nupstreams: [*a, *a]\n", ""},
		{"upstream: &a [*a]\n", ""},
		{"a: &a [*a, *a, *a]\nupstream: *a\n", ""},
		{"upstream:\n  name: \"\x00\"\n  url: \"\xff\"\n", "PNEUMATUBE_UPSTREAM_NAME=\x00"},
		{head + "server:\n  listen: \"[::1]:8787\"\n  token:\n    env: TOKEN_VAR\n", "TOKEN_VAR=secret"},
		{head + "server:\n  listen: 0.0.0.0:8787\n", ""},
		{head + "upstream:\n  headers:\n    Authorization: {env: X, prefix: \"Bearer \"}\n", "X=y"},
		{head + "profiles: {default: {}, \"A b\": {}}\n", ""},
		{head + "profiles:\n" + strings.Repeat("  p:\n", 1) + "    policy: {allow: [\"[\"]}\n", ""},
		{"upstreams:\n  - {name: a, url: \"http://a\"}\n  - {name: a__b, command: [\"/bin/x\"]}\n", ""},
		{"", ""}, {"---\n", ""}, {"[]", ""}, {"null", ""}, {"\t", ""}, {strings.Repeat("[", 10000), ""}, {"upstream: !!binary YQ==\n", ""},
	}
}

// The supervisor sizes its stdout line bound as six times the larger of these two limits, so
// both have a ceiling of 16 MiB, the same one the CPython launcher enforces.
func TestLoadRefusesResultAndLogLimitsTheRunnerCannotFrame(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		env  env
		want string
	}{
		{"result limit at the ceiling", "limits:\n  max_result_bytes: 16777216\n", nil, ""},
		{"log limit at the ceiling", "limits:\n  max_log_bytes: 16777216\n", nil, ""},
		{"result limit one byte over", "limits:\n  max_result_bytes: 16777217\n", nil, "limits.max_result_bytes must not exceed 16777216"},
		{"log limit one byte over", "limits:\n  max_log_bytes: 16777217\n", nil, "limits.max_log_bytes must not exceed 16777216"},
		{"result limit of 2^62", "limits:\n  max_result_bytes: 4611686018427387904\n", nil, "limits.max_result_bytes must not exceed 16777216"},
		{"log limit over the ceiling from the environment", "", env{"PNEUMATUBE_LIMITS_MAX_LOG_BYTES": "16777217"}, "limits.max_log_bytes must not exceed 16777216"},
		{"result limit at the ceiling from the environment", "", env{"PNEUMATUBE_LIMITS_MAX_RESULT_BYTES": "16777216"}, ""},
		{"profile result limit one byte over", "profiles:\n  small:\n    limits:\n      max_result_bytes: 16777217\n", nil, "profiles.small.limits.max_result_bytes must not exceed 16777216"},
		{"profile log limit at the ceiling", "profiles:\n  small:\n    limits:\n      max_log_bytes: 16777216\n", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+tt.yaml, tt.env)

			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("Load: %v", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("Load error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestSameValueIgnoresFunctionsButNotContent(t *testing.T) {
	type holder struct {
		Name   string
		Lookup func(string) string
		Inner  *struct{ N int }
	}
	first := holder{Name: "a", Lookup: func(string) string { return "x" }, Inner: &struct{ N int }{1}}
	same := holder{Name: "a", Lookup: func(string) string { return "y" }, Inner: &struct{ N int }{1}}
	otherName := holder{Name: "b", Lookup: first.Lookup, Inner: first.Inner}
	otherInner := holder{Name: "a", Lookup: first.Lookup, Inner: &struct{ N int }{2}}

	for name, tt := range map[string]struct {
		other holder
		want  bool
	}{"a different func": {same, true}, "a different string": {otherName, false}, "a different pointee": {otherInner, false}} {
		if got := sameValue(reflect.ValueOf(&first), reflect.ValueOf(&tt.other), map[[2]uintptr]bool{}); got != tt.want {
			t.Errorf("%s: sameValue = %v, want %v", name, got, tt.want)
		}
	}
}
