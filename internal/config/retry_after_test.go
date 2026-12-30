package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
)

func TestLoadTellsAModelToWaitFiveSecondsByDefault(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := config.Set(5 * time.Second); cfg.Resilience.RetryAfter != want {
		t.Errorf("retry_after = %+v, want %+v", cfg.Resilience.RetryAfter, want)
	}
}

func TestLoadReadsTheRetryAfterFromTheFileAndTheEnvironmentWinsOverIt(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       time.Duration
	}{
		{"the file", "resilience:\n  retry_after: 1500ms\n", nil, 1500 * time.Millisecond},
		{"zero leaves the wait out", "resilience:\n  retry_after: 0\n", nil, 0},
		{"the largest", "resilience:\n  retry_after: 5m\n", nil, 5 * time.Minute},
		{"a key with no value", "resilience:\n  retry_after:\n", nil, 5 * time.Second},
		{"the variable beats the file", "resilience:\n  retry_after: 2s\n", env{"PNEUMATUBE_RESILIENCE_RETRY_AFTER": "10s"}, 10 * time.Second},
		{"the variable can leave the wait out", "resilience:\n  retry_after: 2s\n", env{"PNEUMATUBE_RESILIENCE_RETRY_AFTER": "0"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Resilience.RetryAfter != config.Set(tt.want) {
				t.Errorf("retry_after = %+v, want %s", cfg.Resilience.RetryAfter, tt.want)
			}
		})
	}
}

func TestLoadRefusesARetryAfterBelowZeroOrAboveFiveMinutesAndNamesTheKey(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		want       string
	}{
		{"negative", "resilience:\n  retry_after: -1s\n", nil, "resilience.retry_after must be between 0 (leave the wait out) and 5m0s, got -1s"},
		{"over five minutes", "resilience:\n  retry_after: 301s\n", nil, "resilience.retry_after must be between 0 (leave the wait out) and 5m0s, got 5m1s"},
		{"not a duration", "resilience:\n  retry_after: soon\n", nil, "cannot unmarshal !!str `soon` into time.Duration"},
		{"a variable that is not a duration", "", env{"PNEUMATUBE_RESILIENCE_RETRY_AFTER": "soon"}, `PNEUMATUBE_RESILIENCE_RETRY_AFTER: "soon" is not a duration such as 2s`},
		{"a variable above five minutes", "", env{"PNEUMATUBE_RESILIENCE_RETRY_AFTER": "10m"}, "resilience.retry_after must be between 0 (leave the wait out) and 5m0s, got 10m0s"},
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
