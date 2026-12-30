package scriptlibrary

import "fmt"

// ValidateToolNames checks an exact tool selection against the profile's library and MCP tool names.
func ValidateToolNames(names []string, entries []Entry, direct []string) error {
	if len(names) > maxScripts {
		return fmt.Errorf("script_tools permits at most %d scripts", maxScripts)
	}
	const builtIn = "built-in"
	reserved := map[string]string{"search": builtIn, "describe": builtIn, "execute": builtIn, "status": builtIn}
	for _, name := range direct {
		reserved["direct_"+name] = "direct"
	}
	library := make(map[string]bool, len(entries))
	for _, entry := range entries {
		library[entry.Name] = true
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		switch {
		case reserved[name] != "":
			return fmt.Errorf("script_tools name %q conflicts with a %s tool", name, reserved[name])
		case !ValidName(name):
			return fmt.Errorf("script_tools requires exact saved script names, got %q", name)
		case seen[name]:
			return fmt.Errorf("script_tools contains duplicate script %q", name)
		case !library[name]:
			return fmt.Errorf("script_tools names script %q, which is missing from the library", name)
		}
		seen[name] = true
	}
	return nil
}
