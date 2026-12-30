package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/bench"
)

const maxProfileBytes = 4 << 20
const scriptLibraryKey = "script_library_file"

// readLocalProfile overlays server settings on the fixture's generated configuration. File
// references are resolved before moving the configuration to the benchmark's work directory.
func readLocalProfile(profilePath, libraryPath string) (map[string]any, string, error) {
	settings := map[string]any{}
	if profilePath != "" {
		data, err := bench.ReadLimited(profilePath, maxProfileBytes)
		if err != nil {
			return nil, "", fmt.Errorf("--pneumatube-profile-file: %w", err)
		}
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(&settings); err != nil {
			return nil, "", fmt.Errorf("--pneumatube-profile-file needs a YAML mapping: %w", err)
		}
		if settings == nil {
			return nil, "", errors.New("--pneumatube-profile-file needs a YAML mapping")
		}
		var next any
		if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
			return nil, "", errors.New("--pneumatube-profile-file needs exactly one YAML document")
		}
	}
	for _, key := range []string{"upstream", "upstreams"} {
		if _, exists := settings[key]; exists {
			return nil, "", fmt.Errorf("--pneumatube-profile-file cannot set %s: the benchmark supplies the fake upstream", key)
		}
	}
	if libraryPath != "" {
		absolute, err := filepath.Abs(libraryPath)
		if err != nil {
			return nil, "", fmt.Errorf("--script-library-file: %w", err)
		}
		settings[scriptLibraryKey] = absolute
	}
	dir, err := filepath.Abs(filepath.Dir(profilePath))
	if err != nil {
		return nil, "", fmt.Errorf("resolving the profile directory: %w", err)
	}
	// Fingerprint the original options and the contents they refer to.
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, "", fmt.Errorf("encoding profile settings: %w", err)
	}
	files := map[string]string{}
	if resolveErr := resolveProfileFiles(settings, dir, files, ""); resolveErr != nil {
		return nil, "", resolveErr
	}
	if profiles, ok := settings["profiles"].(map[string]any); ok {
		for name, entry := range profiles {
			if profile, ok := entry.(map[string]any); ok {
				if resolveErr := resolveProfileFiles(profile, dir, files, "profiles."+name+"."); resolveErr != nil {
					return nil, "", resolveErr
				}
			}
		}
	}
	fingerprint, err := json.Marshal(struct {
		Settings json.RawMessage
		Files    map[string]string
	}{data, files})
	if err != nil {
		return nil, "", fmt.Errorf("encoding the profile digest input: %w", err)
	}
	return settings, digestBytes(fingerprint), nil
}

func resolveProfileFiles(settings map[string]any, dir string, digests map[string]string, prefix string) error {
	for _, key := range []string{"hints_file", scriptLibraryKey} {
		path, ok := settings[key].(string)
		if !ok || path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		settings[key] = path
		data, err := bench.ReadLimited(path, maxProfileBytes)
		if err != nil {
			return fmt.Errorf("reading benchmark %s%s: %w", prefix, key, err)
		}
		digests[prefix+key] = digestBytes(data)
	}
	if samples, ok := settings["samples"].(map[string]any); ok {
		if path, ok := samples["dir"].(string); ok && path != "" && !filepath.IsAbs(path) {
			samples["dir"] = filepath.Join(dir, path)
		}
	}
	return nil
}

func writeLocalConfig(path, upstream string, overlay map[string]any) error {
	settings := maps.Clone(overlay)
	settings["upstream"] = map[string]any{"name": "demo", "url": upstream}
	data, err := yaml.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encoding the benchmark configuration: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("writing the benchmark configuration: %w", err)
	}
	return nil
}
