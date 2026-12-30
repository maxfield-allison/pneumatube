package config_test

import (
	"strings"
	"testing"
)

func TestLoadServesMetricsOnLoopbackOnlyUnlessRemoteIsAllowed(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		wantRemote bool
		wantErr    string
	}{
		{"loopback needs no permission", "observability:\n  metrics_listen: 127.0.0.1:9464\n", nil, false, ""},
		{"a wildcard is refused by default", "observability:\n  metrics_listen: 0.0.0.0:9464\n", nil, false, "observability.metrics_listen requires a numeric loopback address"},
		{"a wildcard is refused when remote is false", "observability:\n  metrics_listen: 0.0.0.0:9464\n  metrics_allow_remote: false\n", nil, false, "observability.metrics_listen requires a numeric loopback address"},
		{"a host name is refused by default", "observability:\n  metrics_listen: localhost:9464\n", nil, false, "observability.metrics_listen requires a numeric loopback address"},
		{"a wildcard is accepted when remote is allowed", "observability:\n  metrics_listen: 0.0.0.0:9464\n  metrics_allow_remote: true\n", nil, true, ""},
		{"an IPv6 wildcard is accepted when remote is allowed", "observability:\n  metrics_listen: \"[::]:9464\"\n  metrics_allow_remote: true\n", nil, true, ""},
		{"an empty host is accepted when remote is allowed", "observability:\n  metrics_listen: \":9464\"\n  metrics_allow_remote: true\n", nil, true, ""},
		{"a malformed address is still refused when remote is allowed", "observability:\n  metrics_listen: nine-four-six-four\n  metrics_allow_remote: true\n", nil, true, "observability.metrics_listen:"},
		{"a bad port is still refused when remote is allowed", "observability:\n  metrics_listen: 0.0.0.0:70000\n  metrics_allow_remote: true\n", nil, true, "has no valid port"},
		{"the variable allows a wildcard from the file", "observability:\n  metrics_listen: 0.0.0.0:9464\n", env{"PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE": "true"}, true, ""},
		{"the variable beats the file", "observability:\n  metrics_listen: 0.0.0.0:9464\n  metrics_allow_remote: true\n", env{"PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE": "false"}, false, "observability.metrics_listen requires a numeric loopback address"},
		{"a variable that is not a boolean", "", env{"PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE": "sometimes"}, false, `PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE: "sometimes" is not true or false`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load error = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Observability.MetricsAllowRemote != tt.wantRemote {
				t.Errorf("metrics_allow_remote = %t, want %t", cfg.Observability.MetricsAllowRemote, tt.wantRemote)
			}
		})
	}
}

func TestLoadKeepsMetricsLoopbackOnlyByDefault(t *testing.T) {
	cfg, err := load(t, minimal+"observability:\n  metrics_listen: 127.0.0.1:9464\n", nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Observability.MetricsAllowRemote {
		t.Error("metrics_allow_remote = true, want false when nothing sets it")
	}
}

func TestLoadRefusesRemoteMetricsWithNoListenAddressAndSaysSo(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
	}{
		{"set in the file", "observability:\n  metrics_allow_remote: true\n", nil},
		{"set by the variable", "", env{"PNEUMATUBE_OBSERVABILITY_METRICS_ALLOW_REMOTE": "true"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+tt.yaml, tt.env)

			if err == nil || !strings.Contains(err.Error(), "observability.metrics_allow_remote needs observability.metrics_listen") {
				t.Fatalf("Load error = %v, want one that says metrics_allow_remote needs metrics_listen", err)
			}
		})
	}
}

func TestLoadGivesTheUsageMetricsTheirDefaults(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	usage := cfg.Observability.Usage()
	if usage.DisableFunctionLabels || usage.FunctionLabelLimit != 200 || usage.BytesPerToken != 4 || usage.InputPrice != nil || usage.OutputPrice != nil {
		t.Errorf("usage settings = %+v, want function labels on, a limit of 200, 4 bytes per token and no price", usage)
	}
}

func TestLoadReadsTheUsageMetricsFromTheFileAndTheVariablesOverrideIt(t *testing.T) {
	file := "observability:\n  function_labels: false\n  function_label_limit: 50\n  bytes_per_token: 3.5\n" +
		"  input_price_per_million_tokens: 3\n  output_price_per_million_tokens: 15\n"
	tests := []struct {
		name, yaml string
		env        env
		check      func(t *testing.T, got usageSettings)
	}{
		{"the file", file, nil, func(t *testing.T, got usageSettings) {
			if !got.disableLabels || got.limit != 50 || got.bytesPerToken != 3.5 || got.input != 3 || got.output != 15 {
				t.Errorf("usage settings = %+v, want labels off, 50, 3.5, 3 and 15", got)
			}
		}},
		{"the variables beat the file", file, env{
			"PNEUMATUBE_OBSERVABILITY_FUNCTION_LABELS":                 "true",
			"PNEUMATUBE_OBSERVABILITY_FUNCTION_LABEL_LIMIT":            "7",
			"PNEUMATUBE_OBSERVABILITY_BYTES_PER_TOKEN":                 "2",
			"PNEUMATUBE_OBSERVABILITY_INPUT_PRICE_PER_MILLION_TOKENS":  "1.25",
			"PNEUMATUBE_OBSERVABILITY_OUTPUT_PRICE_PER_MILLION_TOKENS": "0",
		}, func(t *testing.T, got usageSettings) {
			if got.disableLabels || got.limit != 7 || got.bytesPerToken != 2 || got.input != 1.25 || got.output != 0 {
				t.Errorf("usage settings = %+v, want labels on, 7, 2, 1.25 and a price of zero", got)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := load(t, minimal+tt.yaml, tt.env)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			usage := cfg.Observability.Usage()
			if usage.InputPrice == nil || usage.OutputPrice == nil {
				t.Fatalf("usage prices = %v and %v, want both set", usage.InputPrice, usage.OutputPrice)
			}

			tt.check(t, usageSettings{usage.DisableFunctionLabels, usage.FunctionLabelLimit, usage.BytesPerToken, *usage.InputPrice, *usage.OutputPrice})
		})
	}
}

// usageSettings is the part of the usage configuration the tests above compare.
type usageSettings struct {
	disableLabels                bool
	limit                        int
	bytesPerToken, input, output float64
}

func TestLoadRefusesUsageMetricSettingsOutOfRange(t *testing.T) {
	tests := []struct {
		name, yaml string
		env        env
		wantErr    string
	}{
		{"a limit of zero", "observability:\n  function_label_limit: 0\n", nil, "observability.function_label_limit must be between 1 and 1000, got 0"},
		{"a limit over the ceiling", "observability:\n  function_label_limit: 1001\n", nil, "observability.function_label_limit must be between 1 and 1000, got 1001"},
		{"zero bytes per token", "observability:\n  bytes_per_token: 0\n", nil, "observability.bytes_per_token must be finite and greater than zero"},
		{"negative bytes per token", "observability:\n  bytes_per_token: -4\n", nil, "observability.bytes_per_token must be finite and greater than zero"},
		{"a negative input price", "observability:\n  input_price_per_million_tokens: -1\n", nil, "observability.input_price_per_million_tokens must be finite and not negative"},
		{"a negative output price from the variable", "", env{"PNEUMATUBE_OBSERVABILITY_OUTPUT_PRICE_PER_MILLION_TOKENS": "-2"}, "observability.output_price_per_million_tokens must be finite and not negative"},
		{"a variable that is not a number", "", env{"PNEUMATUBE_OBSERVABILITY_BYTES_PER_TOKEN": "four"}, `PNEUMATUBE_OBSERVABILITY_BYTES_PER_TOKEN: "four" is not a number`},
		{"a variable that is not a boolean", "", env{"PNEUMATUBE_OBSERVABILITY_FUNCTION_LABELS": "sometimes"}, `PNEUMATUBE_OBSERVABILITY_FUNCTION_LABELS: "sometimes" is not true or false`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+tt.yaml, tt.env)

			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}
