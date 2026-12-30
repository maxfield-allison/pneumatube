package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
)

const maxUpstreams = 8

var namespacePattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}$`)

// Sources gives the configured upstreams selected by a profile. Nil selects all sources.
func (c *Config) Sources(names []string) []Upstream {
	if c.Upstreams == nil {
		return []Upstream{c.Upstream}
	}
	var selected []Upstream
	for _, source := range c.Upstreams {
		if names == nil || slices.Contains(names, source.Name) {
			selected = append(selected, source)
		}
	}
	return selected
}

// UpstreamLabel identifies the active catalogue in operator output. Each tool in a named
// catalogue carries its own upstream name.
func (c *Config) UpstreamLabel() string {
	if c.Upstreams != nil {
		return "upstreams"
	}
	return c.Upstream.Name
}

func (c *Config) validateUpstreams() []error {
	var problems []error
	if c.Upstreams == nil {
		u := c.Upstream
		switch {
		case u.Name == "":
			problems = append(problems, fmt.Errorf("upstream.name is required (or set %sUPSTREAM_NAME)", EnvPrefix))
		case !upstreamNamePattern.MatchString(u.Name):
			problems = append(problems, fmt.Errorf("upstream.name %q must be 1 to 32 characters: a lower-case letter, then lower-case letters, digits, \"_\" or \"-\"", u.Name))
		}
		return append(problems, u.validateTransport("upstream")...)
	}
	if u := c.Upstream; u.Name != "" || u.URL != "" || u.Command != nil || u.Headers != nil || u.WatchChanges != nil {
		problems = append(problems, errors.New("configure either upstream or upstreams"))
	}
	if len(c.Upstreams) == 0 || len(c.Upstreams) > maxUpstreams {
		return append(problems, fmt.Errorf("upstreams must contain 1 to %d sources", maxUpstreams))
	}
	seen := make(map[string]bool)
	for i, u := range c.Upstreams {
		prefix := fmt.Sprintf("upstreams[%d]", i)
		switch {
		case !namespacePattern.MatchString(u.Name):
			problems = append(problems, fmt.Errorf("%s.name needs 1 to 32 lower-case ASCII letters or digits and must start with a letter", prefix))
		case seen[u.Name]:
			problems = append(problems, fmt.Errorf("%s.name duplicates upstream %q", prefix, u.Name))
		}
		seen[u.Name] = true
		problems = append(problems, u.validateTransport(prefix)...)
	}
	return problems
}

func (u Upstream) validateTransport(prefix string) []error {
	var problems []error
	switch {
	case u.Command == nil:
		if u.URL == "" && prefix != "upstream" {
			problems = append(problems, fmt.Errorf("%s needs a url or command", prefix))
		} else if err := validateURL(prefix, u.URL); err != nil {
			problems = append(problems, err)
		}
		return append(problems, u.validateHeaders(prefix)...)
	case u.URL != "":
		problems = append(problems, fmt.Errorf("%s needs exactly one of url and command", prefix))
	}
	if len(u.Command) == 0 || !filepath.IsAbs(u.Command[0]) {
		problems = append(problems, fmt.Errorf("%s.command must start with an absolute executable path", prefix))
	}
	for _, arg := range u.Command {
		if hasControlChars(arg) {
			problems = append(problems, fmt.Errorf("%s.command must not contain control characters", prefix))
			break
		}
	}
	if len(u.Headers) != 0 {
		problems = append(problems, fmt.Errorf("%s.headers requires an HTTP url", prefix))
	}
	return problems
}

func (c *Config) resolveUpstreamHeaders(lookup LookupEnv) error {
	if c.Upstreams == nil {
		return c.Upstream.resolveHeaders("upstream", lookup)
	}
	var problems []error
	for i := range c.Upstreams {
		problems = append(problems, c.Upstreams[i].resolveHeaders(fmt.Sprintf("upstreams[%d]", i), lookup))
	}
	return errors.Join(problems...)
}

func (c *Config) validateSourceSelection(prefix string, names []string) []error {
	if names == nil {
		return nil
	}
	if c.Upstreams == nil {
		return []error{fmt.Errorf("%s.upstreams requires top-level upstreams", prefix)}
	}
	if len(names) == 0 || len(names) > maxUpstreams {
		return []error{fmt.Errorf("%s.upstreams needs 1 to %d configured names", prefix, maxUpstreams)}
	}
	var problems []error
	seen := make(map[string]bool)
	for _, name := range names {
		if !slices.ContainsFunc(c.Upstreams, func(u Upstream) bool { return u.Name == name }) {
			problems = append(problems, fmt.Errorf("%s.upstreams contains an unknown name", prefix))
		} else if seen[name] {
			problems = append(problems, fmt.Errorf("%s.upstreams repeats %q", prefix, name))
		}
		seen[name] = true
	}
	return problems
}
