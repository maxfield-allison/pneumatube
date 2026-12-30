package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/config"
)

// tokenConfig loads a configuration whose Authorization header comes from the file at tokenFile.
func tokenConfig(t *testing.T, tokenFile string) (*config.Config, error) {
	t.Helper()
	yaml := minimal + "  headers:\n    Authorization:\n      file: " + tokenFile + "\n      prefix: \"Bearer \"\n"
	return config.Load(writeFile(t, t.TempDir(), "c.yaml", yaml), env(nil).lookup)
}

func TestReloadHeadersReadsATokenFileThatWasRewritten(t *testing.T) {
	dir := t.TempDir()
	tokenFile := writeFile(t, dir, "token", "first-token\n")
	cfg, err := tokenConfig(t, tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "token", "second-token\n")

	reloaded, err := cfg.Upstream.ReloadHeaders()

	if err != nil || len(reloaded) != 1 || reloaded[0].Name != "Authorization" || reloaded[0].Value.Reveal() != "Bearer second-token" {
		t.Fatalf("reloaded = %v, err = %v, want Authorization holding the new token", reloaded, err)
	}
	if got := cfg.Upstream.ResolvedHeaders()[0].Value.Reveal(); got != "Bearer first-token" {
		t.Errorf("the loaded headers now hold %q, want them left as Load read them", got)
	}
}

func TestReloadHeadersReadsTheFileVariantOfAnEnvironmentHeader(t *testing.T) {
	dir := t.TempDir()
	tokenFile := writeFile(t, dir, "token", "first-token\n")
	e := env{"UPSTREAM_TOKEN_FILE": tokenFile}
	yaml := minimal + "  headers:\n    Authorization: {env: UPSTREAM_TOKEN}\n"
	cfg, err := config.Load(writeFile(t, dir, "c.yaml", yaml), e.lookup)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "token", "second-token\n")

	reloaded, err := cfg.Upstream.ReloadHeaders()

	if err != nil || reloaded[0].Value.Reveal() != "second-token" {
		t.Fatalf("reloaded = %v, err = %v, want the rewritten file's value", reloaded, err)
	}
}

func TestReloadHeadersGivesNothingForAnUpstreamWithoutHeaders(t *testing.T) {
	cfg, err := load(t, minimal, nil)
	if err != nil {
		t.Fatal(err)
	}

	reloaded, err := cfg.Upstream.ReloadHeaders()

	if err != nil || reloaded != nil {
		t.Fatalf("reloaded = %v, err = %v, want neither", reloaded, err)
	}
}

func TestTokenFileProblemsAreClearAtStartAndAfterwards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, path string)
		want   string
	}{
		{"missing", func(t *testing.T, path string) { remove(t, path) }, "no such file"},
		{"empty", func(t *testing.T, path string) { writeTo(t, path, "\n") }, "is empty"},
		{"unreadable", func(t *testing.T, path string) {
			if os.Geteuid() == 0 {
				t.Skip("a file mode does not stop root from reading")
			}
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
		}, "permission denied"},
	} {
		t.Run(tc.name+" after start", func(t *testing.T) {
			tokenFile := writeFile(t, t.TempDir(), "token", "the-token-value\n")
			cfg, err := tokenConfig(t, tokenFile)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(t, tokenFile)

			_, err = cfg.Upstream.ReloadHeaders()

			assertTokenFileError(t, err, tokenFile, tc.want)
		})
		t.Run(tc.name+" at start", func(t *testing.T) {
			tokenFile := writeFile(t, t.TempDir(), "token", "the-token-value\n")
			tc.mutate(t, tokenFile)

			_, err := tokenConfig(t, tokenFile)

			assertTokenFileError(t, err, tokenFile, tc.want)
		})
	}
}

// assertTokenFileError checks that err names the header, the file and the cause, and no value.
func assertTokenFileError(t *testing.T, err error, tokenFile, cause string) {
	t.Helper()
	if err == nil {
		t.Fatal("no error, want one that names the token file")
	}
	for _, want := range []string{"Authorization", tokenFile, cause} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "the-token-value") {
		t.Errorf("error %q holds the token value", err)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func writeTo(t *testing.T, path, content string) {
	t.Helper()
	writeFile(t, filepath.Dir(path), filepath.Base(path), content)
}
