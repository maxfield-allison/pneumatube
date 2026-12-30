package policy

import (
	"fmt"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// ValidateDirectTools checks a bounded allowlist of exact normalized function names.
// Seven bytes are reserved for direct_ within MCP's 128-byte name limit.
func ValidateDirectTools(names []string) error {
	if len(names) > 32 {
		return fmt.Errorf("direct_tools permits at most 32 functions")
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if len(name) > 121 || runner.ValidateFunctionName(name) != nil {
			return fmt.Errorf("direct_tools requires exact normalized function names of at most 121 bytes")
		}
		if seen[name] {
			return fmt.Errorf("direct_tools contains duplicate function %q", name)
		}
		seen[name] = true
	}
	return nil
}

// AllowsDirectWrite requires an exact allow_writes entry. Glob policy remains supported
// for scripts; it cannot authorize an independently exposed direct write tool.
func (f *Filter) AllowsDirectWrite(name string) bool {
	if f == nil {
		return false
	}
	for _, allowed := range f.cfg.AllowWrites {
		if allowed == name {
			return true
		}
	}
	return false
}
