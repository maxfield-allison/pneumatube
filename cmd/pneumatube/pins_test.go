package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/version"
)

// TestDockerfileDenoPinsMatchTheMakefile guards the one place the Deno pin is written twice: a
// Dockerfile that drifted from the Makefile would ship a Deno the sandbox was not verified on.
func TestDockerfileDenoPinsMatchTheMakefile(t *testing.T) {
	makefile := readFile(t, "../../Makefile")
	dockerfile := readFile(t, "../../Dockerfile")
	tests := []struct {
		name     string
		makefile string
		docker   string
	}{
		{"version", `(?m)^DENO_VERSION := (\S+)$`, `(?m)^ARG DENO_VERSION=(\S+)$`},
		{"linux amd64 archive hash", `(?s)Linux-x86_64\)\s+DENO_TARGET := x86_64-unknown-linux-gnu\s+DENO_SHA256 := (\w+)`, `(?m)^ARG DENO_SHA256_AMD64=(\w+)$`},
		{"linux arm64 archive hash", `(?s)Linux-aarch64\)\s+DENO_TARGET := aarch64-unknown-linux-gnu\s+DENO_SHA256 := (\w+)`, `(?m)^ARG DENO_SHA256_ARM64=(\w+)$`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := submatch(t, makefile, tt.makefile, "Makefile")

			got := submatch(t, dockerfile, tt.docker, "Dockerfile")

			if got != want {
				t.Fatalf("Dockerfile has %s, Makefile has %s", got, want)
			}
		})
	}
}

// TestMontyPinIsTheSameInTheMakefileTheRequirementsFileAndTheGoConstant guards the places the
// Monty version is written: a drift would install a Monty the sandbox was not verified on.
func TestMontyPinIsTheSameInTheMakefileTheRequirementsFileAndTheGoConstant(t *testing.T) {
	makefile := readFile(t, "../../Makefile")
	requirements := readFile(t, "../../requirements-monty.txt")
	want := submatch(t, makefile, `(?m)^MONTY_VERSION := (\S+)$`, "Makefile")

	if got := submatch(t, requirements, `(?m)^pydantic-monty==(\S+) \\$`, "requirements-monty.txt"); got != want {
		t.Errorf("requirements-monty.txt pins %s, Makefile has %s", got, want)
	}
	if got := submatch(t, readFile(t, "../../requirements-monty.in"), `(?m)^pydantic-monty==(\S+)$`, "requirements-monty.in"); got != want {
		t.Errorf("requirements-monty.in pins %s, Makefile has %s", got, want)
	}
	if runner.PinnedMontyVersion != want {
		t.Errorf("runner.PinnedMontyVersion = %s, Makefile has %s", runner.PinnedMontyVersion, want)
	}
}

// TestDockerfileInstallsMontyOnlyFromTheHashedRequirements checks that the image installs from
// the committed requirements with hash checking and wheels only.
func TestDockerfileInstallsMontyOnlyFromTheHashedRequirements(t *testing.T) {
	dockerfile := readFile(t, "../../Dockerfile")

	for _, want := range []string{"--require-hashes", "--only-binary :all:", "-r /tmp/requirements-monty.txt", "COPY requirements-monty.txt"} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("Dockerfile has no %q", want)
		}
	}
}

// TestImageVersionDefaultsMatchTheSourceVersion guards the Dockerfiles' VERSION defaults, which
// label the images and override the binary's version in a build that passes no VERSION.
func TestImageVersionDefaultsMatchTheSourceVersion(t *testing.T) {
	defaults := regexp.MustCompile(`(?m)^ARG VERSION=(\S+)$`)
	for _, path := range []string{"../../Dockerfile", "../../deploy/cpython/Dockerfile"} {
		found := defaults.FindAllStringSubmatch(readFile(t, path), -1)

		if len(found) == 0 {
			t.Errorf("%s has no ARG VERSION default", path)
		}
		for _, m := range found {
			if m[1] != version.Version {
				t.Errorf("%s defaults VERSION to %s, the source has %s", path, m[1], version.Version)
			}
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func submatch(t *testing.T, text, pattern, source string) string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("%s has no match for %s", source, pattern)
	}
	return m[1]
}
