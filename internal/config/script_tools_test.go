package config_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScriptToolsResolveAgainstEachProfilesOwnLibrary(t *testing.T) {
	library, err := filepath.Abs("../../examples/script-library/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := load(t, minimal+fmt.Sprintf(`script_library_file: %q
script_tools: [script_proxmox_inventory]
hide_core_tools: true
profiles:
  ready:
    script_library_file: %q
    script_tools: "all"
  omitted: {}
`, library, library), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range cfg.Profiles() {
		var names []string
		if profile.Name != "omitted" {
			names = []string{"script_proxmox_inventory"}
		}
		if !slices.Equal(profile.ScriptTools, names) || profile.HideCoreTools != (profile.Name == "default") {
			t.Errorf("%s: script tools = %v, hide core tools = %v", profile.Name, profile.ScriptTools, profile.HideCoreTools)
		}
	}
}

func TestLoadRejectsInvalidScriptToolSelections(t *testing.T) {
	library, err := filepath.Abs("../../examples/script-library/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		extra, want string
	}{
		{"script_tools: script_proxmox_inventory", "must be a list"},
		{"script_tools: [true]", "list entries must be script names"},
		{"script_tools: [script_missing]", "missing from the library"},
		{"script_tools: [script_*]", "requires exact saved script names"},
		{"script_tools: [script_proxmox_inventory, script_proxmox_inventory]", "duplicate script"},
		{"script_tools: [" + strings.Repeat("script_proxmox_inventory, ", 33) + "]", "at most 32"},
		{"script_tools: [execute]", `"execute" conflicts with a built-in tool`},
		{"direct_tools: [echo]\nscript_tools: [direct_echo]", `"direct_echo" conflicts with a direct tool`},
		{"profiles:\n  ready:\n    script_tools: [script_proxmox_inventory]", "profiles.ready: script_tools"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			_, err := load(t, minimal+fmt.Sprintf("script_library_file: %q\n%s\n", library, tc.extra), nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load returned %v, want %q", err, tc.want)
			}
		})
	}
}
