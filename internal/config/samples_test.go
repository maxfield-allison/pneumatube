package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/config"
)

func TestSamplesAreOffUnlessADirectoryIsNamed(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatal(err)
	}
	if cfg.Samples.Enabled() || cfg.Samples != (config.Samples{}) {
		t.Errorf("samples = %+v, want none", cfg.Samples)
	}
}

func TestSamplesTakeDefaultsAndReadARelativeDirectoryFromTheConfigurationFile(t *testing.T) {
	cfg, err := load(t, minimal+"samples:\n  dir: kept\n", nil)

	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Samples.Dir) || filepath.Base(cfg.Samples.Dir) != "kept" || cfg.Samples.Every != 20 || cfg.Samples.Keep != 50 {
		t.Errorf("samples = %+v, want an absolute path ending in kept, every 20 and keep 50", cfg.Samples)
	}
}

func TestSamplesReadTheirSettingsFromTheFileAndTheEnvironment(t *testing.T) {
	cfg, err := load(t, minimal+"samples:\n  dir: /var/lib/samples\n  every: 5\n  keep: 7\n", env{"PNEUMATUBE_SAMPLES_KEEP": "9"})

	if err != nil {
		t.Fatal(err)
	}
	if want := (config.Samples{Dir: "/var/lib/samples", Every: 5, Keep: 9}); cfg.Samples != want {
		t.Errorf("samples = %+v, want %+v", cfg.Samples, want)
	}
}

func TestLoadRejectsBadSamplesValuesAndNamesEachKey(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"every without a directory", "samples:\n  every: 5\n", "samples: every and keep need samples.dir"},
		{"every below one", "samples:\n  dir: kept\n  every: -1\n", "samples.every must be between 1 and 1000000, got -1"},
		{"keep above the limit", "samples:\n  dir: kept\n  keep: 1001\n", "samples.keep must be between 1 and 1000, got 1001"},
		{"result handles", "samples:\n  dir: kept\nprofiles:\n  analysis:\n    result_handles: true\n", `profile "analysis": result_handles requires samples.dir to be empty`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := load(t, minimal+tt.yaml, nil); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load returned %v, want an error holding %q", err, tt.want)
			}
		})
	}
}
