package config_test

import (
	"strings"
	"testing"
)

func TestLoadStartsServingWithoutAnAnsweringRunnerUnlessRequireAtStartIsSet(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       bool
	}{
		{"by default", "", nil, false},
		{"a key with no value", "runners:\n  require_at_start:\n", nil, false},
		{"on in the file", "runners:\n  require_at_start: true\n", nil, true},
		{"off in the file", "runners:\n  require_at_start: false\n", nil, false},
		{"the variable turns it on", "", env{"PNEUMATUBE_RUNNERS_REQUIRE_AT_START": "true"}, true},
		{"the variable beats the file", "runners:\n  require_at_start: true\n", env{"PNEUMATUBE_RUNNERS_REQUIRE_AT_START": "false"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Runners.RequireAtStart != tt.want {
				t.Errorf("runners.require_at_start = %v, want %v", cfg.Runners.RequireAtStart, tt.want)
			}
		})
	}
}

func TestLoadRefusesARequireAtStartThatIsNotTrueOrFalse(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       string
	}{
		{"a word in the file", "runners:\n  require_at_start: sometimes\n", nil, "cannot unmarshal !!str `sometimes` into bool"},
		{"a word in the variable", "", env{"PNEUMATUBE_RUNNERS_REQUIRE_AT_START": "sometimes"}, `PNEUMATUBE_RUNNERS_REQUIRE_AT_START: "sometimes" is not true or false`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+tt.yaml, tt.env)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}
