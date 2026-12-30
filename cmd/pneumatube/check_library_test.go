package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/denotest"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// writeLibrary writes a manifest of three saved scripts beside the configuration: one that pins
// the fake's adjusted tool, one that names the adjusted function without a pin, and one that
// depends on a function the read-only default hides.
func writeLibrary(t *testing.T, cfg string) {
	t.Helper()
	dir := filepath.Dir(cfg)
	source := "return {};\n"
	writeTemp(t, dir, "empty.ts", source)
	entry := func(name, functions string) string {
		return fmt.Sprintf(`{"name":%q,"description":"A saved script.","owner":"test","source":"empty.ts","sha256":"%x","functions":%s,
			"input_schema":{"type":"object"},"output_schema":{"type":"object"}}`, name, sha256.Sum256([]byte(source)), functions)
	}
	writeTemp(t, dir, "manifest.json", `{"version":1,"scripts":[`+
		entry("script_docs_pinned", `[{"function":"legacy_search_docs","tool":"legacy-Search.Docs"}]`)+","+
		entry("script_docs_unpinned", `["legacy_search_docs"]`)+","+
		entry("script_needs_write", `["create_item"]`)+`]}`)
}

func TestCheckListsEachSavedScriptWithTheReasonItIsUnavailable(t *testing.T) {
	denotest.Require(t)
	cfg := writeConfig(t, startFake(t, cliSecret), "script_library_file: manifest.json\n")
	writeLibrary(t, cfg)

	code, stdout, stderr := runCLI("check", "--config", cfg)

	want := `script library, profile default: 1 of 3 saved scripts available
  script_docs_pinned: available
  script_docs_unpinned: unavailable: function "legacy_search_docs": name was adjusted and no tool is pinned
  script_needs_write: unavailable: function "create_item": not visible
`
	if code != 0 || stderr != "" || !strings.Contains(stdout, want) {
		t.Fatalf("code=%d stderr=%q stdout=\n%s\nwant it to contain\n%s", code, stderr, stdout, want)
	}
}

func TestCheckSaysTypeScriptCannotRunWhenNoRunnerServesIt(t *testing.T) {
	t.Chdir(t.TempDir()) // no repository above the working directory, and no variable: no Deno
	t.Setenv(runner.DenoEnvVar, "")
	cfg := writeConfig(t, startFake(t, cliSecret), "script_library_file: manifest.json\n")
	writeLibrary(t, cfg)

	_, stdout, _ := runCLI("check", "--config", cfg)

	want := `script library, profile default: 0 of 3 saved scripts available
  script_docs_pinned: unavailable: TypeScript cannot run
  script_docs_unpinned: unavailable: TypeScript cannot run
  script_needs_write: unavailable: TypeScript cannot run
`
	if !strings.Contains(stdout, want) {
		t.Fatalf("stdout =\n%s\nwant it to contain\n%s", stdout, want)
	}
}

func TestCheckSaysNothingAboutALibraryWhenNoProfileHasOne(t *testing.T) {
	cfg := writeConfig(t, startFake(t, cliSecret), "")

	_, stdout, _ := runCLI("check", "--config", cfg)

	if strings.Contains(stdout, "script library") {
		t.Fatalf("stdout =\n%s\nwant no script library section", stdout)
	}
}

func TestCheckRejectsSavedScriptDependencyReservedForResultHandles(t *testing.T) {
	path := writeConfig(t, "https://fixture.invalid/mcp", "result_handles: true\nscript_library_file: manifest.json\n")
	dir := filepath.Dir(path)
	source := "return {};\n"
	writeTemp(t, dir, "empty.ts", source)
	writeTemp(t, dir, "manifest.json", fmt.Sprintf(`{"version":1,"scripts":[{"name":"script_handle",
		"description":"A saved script.","owner":"test","source":"empty.ts","sha256":"%x",
		"functions":["pneumatube_read_handle"],"input_schema":{"type":"object"},"output_schema":{"type":"object"}}]}`, sha256.Sum256([]byte(source))))
	cfg, err := config.Load(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &session{cfg: cfg, tools: []upstream.Tool{{
		Name: "pneumatube_read_handle", HasAnnotations: true,
		Annotations: upstream.Annotations{ReadOnly: true},
	}}}
	var stdout bytes.Buffer
	printScriptLibraries(&stdout, s, cfg.Profiles(), true)

	want := `script_handle: unavailable: function "pneumatube_read_handle": not visible`
	if !strings.Contains(stdout.String(), want) {
		t.Fatalf("script report = %q, want it to contain %q", stdout.String(), want)
	}
}
