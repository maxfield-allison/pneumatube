package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
)

func TestLoadKeepsAnUpstreamDegradedForAMinuteAfterAFailureByDefault(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := config.Set(time.Minute); cfg.Resilience.DegradedWindow != want {
		t.Errorf("degraded_window = %+v, want %+v", cfg.Resilience.DegradedWindow, want)
	}
}

func TestLoadReadsTheDegradedWindowFromTheFileAndTheEnvironmentWinsOverIt(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       time.Duration
	}{
		{"the file", "resilience:\n  degraded_window: 5m\n", nil, 5 * time.Minute},
		{"the smallest", "resilience:\n  degraded_window: 1s\n", nil, time.Second},
		{"the largest", "resilience:\n  degraded_window: 1h\n", nil, time.Hour},
		{"a key with no value", "resilience:\n  degraded_window:\n", nil, time.Minute},
		{"the variable beats the file", "resilience:\n  degraded_window: 5m\n", env{"PNEUMATUBE_RESILIENCE_DEGRADED_WINDOW": "20s"}, 20 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Resilience.DegradedWindow != config.Set(tt.want) {
				t.Errorf("degraded_window = %+v, want %s", cfg.Resilience.DegradedWindow, tt.want)
			}
		})
	}
}

func TestLoadRefusesADegradedWindowOutsideOneSecondToOneHourAndNamesTheKey(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       string
	}{
		{"zero", "resilience:\n  degraded_window: 0\n", nil, "resilience.degraded_window must be between 1s and 1h0m0s, got 0s"},
		{"under a second", "resilience:\n  degraded_window: 500ms\n", nil, "resilience.degraded_window must be between 1s and 1h0m0s, got 500ms"},
		{"over an hour", "resilience:\n  degraded_window: 61m\n", nil, "resilience.degraded_window must be between 1s and 1h0m0s, got 1h1m0s"},
		{"not a duration", "resilience:\n  degraded_window: soon\n", nil, "cannot unmarshal !!str `soon` into time.Duration"},
		{"a variable that is not a duration", "", env{"PNEUMATUBE_RESILIENCE_DEGRADED_WINDOW": "soon"}, `PNEUMATUBE_RESILIENCE_DEGRADED_WINDOW: "soon" is not a duration such as 2s`},
		{"a variable above an hour", "", env{"PNEUMATUBE_RESILIENCE_DEGRADED_WINDOW": "2h"}, "resilience.degraded_window must be between 1s and 1h0m0s, got 2h0m0s"},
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

func TestLoadAddsAStatusToErrorsByDefaultAndTheFileAndEnvironmentCanTurnItOff(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       bool
	}{
		{"by default", "", nil, true},
		{"a key with no value", "resilience:\n  status_on_errors:\n", nil, true},
		{"off in the file", "resilience:\n  status_on_errors: false\n", nil, false},
		{"on in the file", "resilience:\n  status_on_errors: true\n", nil, true},
		{"the variable turns it off", "", env{"PNEUMATUBE_RESILIENCE_STATUS_ON_ERRORS": "false"}, false},
		{"the variable beats the file", "resilience:\n  status_on_errors: false\n", env{"PNEUMATUBE_RESILIENCE_STATUS_ON_ERRORS": "true"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Resilience.StatusOnErrors != config.Set(tt.want) {
				t.Errorf("status_on_errors = %+v, want %v", cfg.Resilience.StatusOnErrors, tt.want)
			}
		})
	}
}

func TestLoadRefusesAStatusOnErrorsThatIsNotTrueOrFalse(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       string
	}{
		{"a word in the file", "resilience:\n  status_on_errors: sometimes\n", nil, "cannot unmarshal !!str `sometimes` into bool"},
		{"a word in the variable", "", env{"PNEUMATUBE_RESILIENCE_STATUS_ON_ERRORS": "sometimes"}, `PNEUMATUBE_RESILIENCE_STATUS_ON_ERRORS: "sometimes" is not true or false`},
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

func TestLoadRefreshesTheCatalogueAtMostEvery30SecondsForAnUnknownToolByDefault(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := config.Set(30 * time.Second); cfg.Resilience.UnknownToolRefreshInterval != want {
		t.Errorf("unknown_tool_refresh_interval = %+v, want %+v", cfg.Resilience.UnknownToolRefreshInterval, want)
	}
}

func TestLoadReadsTheUnknownToolRefreshIntervalFromTheFileAndTheEnvironmentWinsOverIt(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       time.Duration
	}{
		{"the file", "resilience:\n  unknown_tool_refresh_interval: 2m\n", nil, 2 * time.Minute},
		{"zero turns it off", "resilience:\n  unknown_tool_refresh_interval: 0\n", nil, 0},
		{"the largest", "resilience:\n  unknown_tool_refresh_interval: 1h\n", nil, time.Hour},
		{"a key with no value", "resilience:\n  unknown_tool_refresh_interval:\n", nil, 30 * time.Second},
		{"the variable beats the file", "resilience:\n  unknown_tool_refresh_interval: 2m\n", env{"PNEUMATUBE_RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL": "5s"}, 5 * time.Second},
		{"the variable can turn it off", "", env{"PNEUMATUBE_RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL": "0"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Resilience.UnknownToolRefreshInterval != config.Set(tt.want) {
				t.Errorf("unknown_tool_refresh_interval = %+v, want %s", cfg.Resilience.UnknownToolRefreshInterval, tt.want)
			}
		})
	}
}

func TestLoadRefusesAnUnknownToolRefreshIntervalBelowZeroOrAboveAnHourAndNamesTheKey(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       string
	}{
		{"negative", "resilience:\n  unknown_tool_refresh_interval: -1s\n", nil, "resilience.unknown_tool_refresh_interval must be between 0 (off) and 1h0m0s, got -1s"},
		{"over an hour", "resilience:\n  unknown_tool_refresh_interval: 61m\n", nil, "resilience.unknown_tool_refresh_interval must be between 0 (off) and 1h0m0s, got 1h1m0s"},
		{"not a duration", "resilience:\n  unknown_tool_refresh_interval: soon\n", nil, "cannot unmarshal !!str `soon` into time.Duration"},
		{"a variable that is not a duration", "", env{"PNEUMATUBE_RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL": "soon"}, `PNEUMATUBE_RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL: "soon" is not a duration such as 2s`},
		{"a variable above an hour", "", env{"PNEUMATUBE_RESILIENCE_UNKNOWN_TOOL_REFRESH_INTERVAL": "2h"}, "resilience.unknown_tool_refresh_interval must be between 0 (off) and 1h0m0s, got 2h0m0s"},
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

func TestLoadLeavesTheStatusToolOffByDefaultAndTheFileAndEnvironmentCanTurnItOn(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       bool
	}{
		{"by default", "", nil, false},
		{"on in the file", "server:\n  status_tool: true\n", nil, true},
		{"off in the file", "server:\n  status_tool: false\n", nil, false},
		{"the variable turns it on", "", env{"PNEUMATUBE_SERVER_STATUS_TOOL": "true"}, true},
		{"the variable beats the file", "server:\n  status_tool: true\n", env{"PNEUMATUBE_SERVER_STATUS_TOOL": "false"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Server.StatusTool != tt.want {
				t.Errorf("status_tool = %v, want %v", cfg.Server.StatusTool, tt.want)
			}
		})
	}
}

func TestLoadRefusesAStatusToolThatIsNotTrueOrFalse(t *testing.T) {
	_, err := load(t, minimal, env{"PNEUMATUBE_SERVER_STATUS_TOOL": "maybe"})

	if err == nil || !strings.Contains(err.Error(), `PNEUMATUBE_SERVER_STATUS_TOOL: "maybe" is not true or false`) {
		t.Fatalf("err = %v, want it to name the variable and say it is not true or false", err)
	}
}
