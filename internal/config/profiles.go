package config

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/policy"
	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

// DefaultProfileName names the implicit profile, which the top-level settings describe. A file
// cannot define a profile of this name.
const DefaultProfileName = "default"

// profileNamePattern is the shape of a profile name: it becomes a path segment of the endpoint.
var profileNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// fieldNotFound picks the key out of the YAML decoder's "field x not found in type y" message.
var fieldNotFound = regexp.MustCompile(`field (\S+) not found`)

// ProfileSpec is what the file says about one named profile. A field left out is inherited from
// the top-level settings, one field at a time. A policy replaces the top-level policy
// whole; direct tools and script libraries require independent opt-in.
type ProfileSpec struct {
	// Upstreams is a subset of the top-level named upstreams. Nil inherits all.
	Upstreams []string `yaml:"upstreams"`
	// DirectTools opts this named profile in independently of top-level exposure.
	DirectTools   []string            `yaml:"direct_tools"`
	ScriptTools   scriptToolSelection `yaml:"script_tools"`
	HideCoreTools bool                `yaml:"hide_core_tools"`
	// Policy, when present, replaces the top-level policy: its lists are not merged with the
	// top-level lists, and an empty policy means the read-only default.
	Policy *Policy `yaml:"policy"`
	// DefaultLanguage is the language a call that names none gets.
	DefaultLanguage catalogue.Language `yaml:"default_language"`
	// Stubs is how much of a function describe writes for this profile.
	Stubs catalogue.StubFormat `yaml:"stubs"`
	// SearchRoutes overrides the top-level setting when set.
	SearchRoutes Optional[bool] `yaml:"search_routes"`
	// NextStepHints overrides the top-level setting when set.
	NextStepHints Optional[bool] `yaml:"next_step_hints"`
	// HintsFile replaces the top-level hints file. A relative path is read from the directory of
	// the configuration file.
	HintsFile string `yaml:"hints_file"`
	// ScriptLibraryFile enables a reviewed library only in this named profile.
	ScriptLibraryFile string `yaml:"script_library_file"`
	// ResultHandles independently enables storage and retrieval in this named profile.
	ResultHandles bool `yaml:"result_handles"`
	// Limits overrides any of the per-script limits, max_concurrent_scripts as a lower cap
	// inside the process-wide pool, and the queue settings for this profile's scripts. connect_timeout and max_response_bytes belong to the
	// upstream connections, so a profile cannot set them.
	Limits Limits `yaml:"limits"`
	// Token is the inbound bearer token of this profile's endpoint. Without one the profile uses
	// the top-level server.token.
	Token *HeaderSource `yaml:"token"`
}

// profileSpecs is the profiles section. It decodes each profile strictly on its own, so that an
// unknown key is reported with the name of the profile it is in.
type profileSpecs map[string]ProfileSpec

// UnmarshalYAML implements yaml.Unmarshaler.
func (p *profileSpecs) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return errors.New("profiles must be a mapping of profile name to its settings")
	}
	specs := make(profileSpecs, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		name := node.Content[i].Value
		if _, dup := specs[name]; dup {
			return fmt.Errorf("profiles.%s is defined twice", name)
		}
		spec, err := decodeProfileSpec(name, node.Content[i+1])
		if err != nil {
			return err
		}
		specs[name] = spec
	}
	*p = specs
	return nil
}

// decodeProfileSpec reads one profile with unknown keys refused.
func decodeProfileSpec(name string, node *yaml.Node) (ProfileSpec, error) {
	var spec ProfileSpec
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return spec, nil // "small:" with nothing under it is a profile that changes nothing
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return spec, fmt.Errorf("profiles.%s is not valid: %w", name, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		if m := fieldNotFound.FindStringSubmatch(err.Error()); m != nil {
			return spec, fmt.Errorf("profiles.%s: unknown key %q", name, m[1])
		}
		return spec, fmt.Errorf("profiles.%s is not valid: %w", name, err)
	}
	return spec, nil
}

// Profile is one named view of the upstream with every setting resolved: the profile's own value
// where it set one and the top-level value otherwise. Direct tools and script libraries
// opt in independently. The implicit profile is built from the top-level settings alone.
type Profile struct {
	// DirectTools opts this profile into exact direct functions.
	DirectTools     []string
	ScriptTools     []string
	HideCoreTools   bool
	Name            string
	Upstreams       []string
	DefaultLanguage catalogue.Language
	Stubs           catalogue.StubFormat
	SearchRoutes    bool
	NextStepHints   bool
	// Limits holds every limit with its default applied. Fields that belong to the upstream
	// connection are the top-level values.
	Limits Limits
	Policy Policy
	// HintsFile is the configured path, as written.
	HintsFile string
	// Scripts holds this profile's saved scripts. Named profiles opt in independently.
	Scripts []scriptlibrary.Entry
	// ResultHandles is true only when this profile opted in.
	ResultHandles bool

	filter    *policy.Filter
	hints     *catalogue.Hints
	hintsPath string
	// token is the profile's own token source; nil means it uses the top-level one.
	token *HeaderSource
}

// Filter returns the policy filter of the profile. It is never nil after Load.
func (p *Profile) Filter() *policy.Filter { return p.filter }

// Hints returns the return-shape hints of the profile, or nil when it has none.
func (p *Profile) Hints() *catalogue.Hints { return p.hints }

// HintsPath returns the path the hints file resolved to, or an empty string when there is none.
func (p *Profile) HintsPath() string { return p.hintsPath }

// OwnsToken reports whether the profile sets its own inbound token, as opposed to using the
// top-level one.
func (p *Profile) OwnsToken() bool { return p.token != nil }

// Profiles returns every profile, the default one first and the rest in name order.
func (c *Config) Profiles() []*Profile { return c.resolved }

// ProfileNames lists the profile names in the order Profiles returns them.
func (c *Config) ProfileNames() []string {
	names := make([]string, len(c.resolved))
	for i, p := range c.resolved {
		names[i] = p.Name
	}
	return names
}

// Profile returns the named profile, or the default one for an empty name. An unknown name is an
// error that lists the names there are.
func (c *Config) Profile(name string) (*Profile, error) {
	if name == "" {
		name = DefaultProfileName
	}
	for _, p := range c.resolved {
		if p.Name == name {
			return p, nil
		}
	}
	return nil, fmt.Errorf("unknown profile %q; known profiles: %s", name, strings.Join(c.ProfileNames(), ", "))
}

// ResolveProfileToken reads the inbound token that guards the profile's endpoint: its own when it
// sets one, the top-level server.token otherwise. It returns false when neither exists. Like
// ResolveToken it is separate from Load, so that commands that do not serve need no token. A nil
// lookup reads the process environment.
func (c *Config) ResolveProfileToken(p *Profile, lookup LookupEnv) (secret.Value, bool, error) {
	if p.token == nil {
		return c.ResolveToken(lookup)
	}
	return resolveToken("profiles."+p.Name+".token", p.token, lookup)
}

// resolveProfiles builds the default profile and every named one from the loaded settings and
// reports each problem with the profile's name. It runs after the top-level settings are
// validated, because a profile inherits them.
func (c *Config) resolveProfiles() []error {
	var problems []error
	if err := policy.ValidateDirectTools(c.DirectTools); err != nil {
		problems = append(problems, err)
	}
	scripts, err := c.loadScriptLibrary("script_library_file", c.ScriptLibraryFile)
	if err != nil {
		problems = append(problems, err)
	}
	scriptTools, err := c.ScriptTools.resolve(scripts, c.DirectTools)
	if err != nil {
		problems = append(problems, err)
	}
	c.resolved = []*Profile{{
		Name: DefaultProfileName, DefaultLanguage: c.DefaultLanguage, Stubs: c.Stubs, Limits: c.Limits,
		Policy: c.Policy, HintsFile: c.HintsFile, filter: c.filter, hints: c.hintsFound, hintsPath: c.hintsPath,
		SearchRoutes: c.SearchRoutes.Value, NextStepHints: c.NextStepHints.Value,
		Scripts: scripts, DirectTools: append([]string(nil), c.DirectTools...), ResultHandles: c.ResultHandles,
		ScriptTools: scriptTools, HideCoreTools: c.HideCoreTools,
	}}
	for _, name := range sortedKeys(c.ProfileSpecs) {
		prefix := "profiles." + name
		if err := checkProfileName(name); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", prefix, err))
			continue
		}
		p, errs := c.resolveProfile(name, c.ProfileSpecs[name])
		problems = append(problems, errs...)
		c.resolved = append(c.resolved, p)
	}
	if c.Samples.Enabled() {
		for _, p := range c.resolved {
			if p.ResultHandles {
				problems = append(problems, fmt.Errorf("profile %q: result_handles requires samples.dir to be empty", p.Name))
			}
		}
	}
	if c.Log.DebugPayloads {
		for _, p := range c.resolved {
			if p.ResultHandles {
				problems = append(problems, fmt.Errorf("profile %q: result_handles requires log.debug_payloads to be false", p.Name))
			}
		}
	}
	return problems
}

func checkProfileName(name string) error {
	switch {
	case name == DefaultProfileName:
		return fmt.Errorf("the name %q is reserved for the profile the top-level settings describe", DefaultProfileName)
	case !profileNamePattern.MatchString(name):
		return fmt.Errorf("the name %q must be 1 to 32 characters: lower-case letters, digits and \"-\"", name)
	}
	return nil
}

// resolveProfile applies one profile's settings over the top-level ones.
func (c *Config) resolveProfile(name string, spec ProfileSpec) (*Profile, []error) {
	prefix := "profiles." + name
	problems := c.validateSourceSelection(prefix, spec.Upstreams)
	if err := policy.ValidateDirectTools(spec.DirectTools); err != nil {
		problems = append(problems, fmt.Errorf("%s: %w", prefix, err))
	}
	p := &Profile{
		Name: name, DefaultLanguage: c.DefaultLanguage, Stubs: c.Stubs, Policy: c.Policy, DirectTools: append([]string(nil), spec.DirectTools...),
		HintsFile: c.HintsFile, filter: c.filter, hints: c.hintsFound, hintsPath: c.hintsPath, token: spec.Token,
		Upstreams: spec.Upstreams, ResultHandles: spec.ResultHandles,
		SearchRoutes:  spec.SearchRoutes.OrDefault(c.SearchRoutes.Value).Value,
		NextStepHints: spec.NextStepHints.OrDefault(c.NextStepHints.Value).Value,
	}
	if spec.DefaultLanguage != "" {
		p.DefaultLanguage = spec.DefaultLanguage
		if _, err := catalogue.ParseLanguage(string(spec.DefaultLanguage)); err != nil {
			problems = append(problems, fmt.Errorf("%s.default_language: %w", prefix, err))
		}
	}
	if spec.Stubs != "" {
		p.Stubs = spec.Stubs
		if _, err := catalogue.ParseStubFormat(string(spec.Stubs)); err != nil {
			problems = append(problems, fmt.Errorf("%s.stubs: %w", prefix, err))
		}
	}
	if spec.Policy != nil {
		p.Policy = *spec.Policy
		filter, err := policy.New(policy.Config{
			Allow: p.Policy.Allow, Deny: p.Policy.Deny, AllowWrites: p.Policy.AllowWrites, Reads: p.Policy.Reads,
			ExactAllowWrites: c.Upstreams != nil,
		})
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", prefix, err))
		}
		p.filter = filter
	}
	if spec.HintsFile != "" {
		p.HintsFile = spec.HintsFile
		hints, path, err := c.readHints(prefix+".hints_file", spec.HintsFile)
		if err != nil {
			problems = append(problems, err)
		}
		p.hints, p.hintsPath = hints, path
	}
	scripts, err := c.loadScriptLibrary(prefix+".script_library_file", spec.ScriptLibraryFile)
	if err != nil {
		problems = append(problems, err)
	}
	p.Scripts = scripts
	p.ScriptTools, err = spec.ScriptTools.resolve(scripts, p.DirectTools)
	if err != nil {
		problems = append(problems, fmt.Errorf("%s: %w", prefix, err))
	}
	p.HideCoreTools = spec.HideCoreTools
	problems = append(problems, validateToken(prefix+".token", spec.Token)...)
	limits, errs := c.Limits.withOverrides(spec.Limits, prefix+".limits")
	p.Limits = limits
	return p, append(problems, errs...)
}

func (c *Config) loadScriptLibrary(key, path string) ([]scriptlibrary.Entry, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.dir, path)
	}
	scripts, err := scriptlibrary.Load(path)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", key, path, err)
	}
	return scripts, nil
}

// withOverrides returns the limits with each non-zero field of over applied, and the problems
// with those fields. A zero field means the profile did not set it, except for the queue
// settings, where zero is a value and an unset one is told apart. The two limits that belong
// to the shared upstream connection cannot be set, and two others cannot exceed the top-level
// value: call_timeout, because the connection ends a call at that time whatever a script is
// allowed, and max_concurrent_scripts, because the top-level value sizes the pool every profile
// shares.
func (l Limits) withOverrides(over Limits, prefix string) (Limits, []error) {
	problems := checkLimitFields(over.fields(prefix), true)
	shared := "belongs to the one upstream connection every profile shares; set it at the top level"
	if over.ConnectTimeout != 0 {
		problems = append(problems, fmt.Errorf("%s.connect_timeout cannot be set for a profile: it %s", prefix, shared))
	}
	if over.MaxResponseBytes != 0 {
		problems = append(problems, fmt.Errorf("%s.max_response_bytes cannot be set for a profile: it %s", prefix, shared))
	}
	if over.CallTimeout > l.CallTimeout {
		problems = append(problems, fmt.Errorf("%s.call_timeout %s exceeds the top-level %s, which is the longest the shared upstream connection waits for a call", prefix, over.CallTimeout, l.CallTimeout))
	}
	problems = append(problems, over.outputCeilings(prefix)...)
	problems = append(problems, over.validateQueue(prefix)...)
	if over.MaxParallelCalls > maxParallelCallsCeiling {
		problems = append(problems, fmt.Errorf("%s.max_parallel_calls must not exceed %d", prefix, maxParallelCallsCeiling))
	}
	if over.MaxConcurrentScripts > l.MaxConcurrentScripts {
		problems = append(problems, fmt.Errorf("%s.max_concurrent_scripts %d exceeds the top-level %d, the size of the pool every profile shares", prefix, over.MaxConcurrentScripts, l.MaxConcurrentScripts))
	}
	setDuration := func(dst *time.Duration, v time.Duration) {
		if v != 0 {
			*dst = v
		}
	}
	setInt := func(dst *int, v int) {
		if v != 0 {
			*dst = v
		}
	}
	setDuration(&l.WallTime, over.WallTime)
	setDuration(&l.CallTimeout, over.CallTimeout)
	setInt(&l.MaxCalls, over.MaxCalls)
	setInt(&l.MaxParallelCalls, over.MaxParallelCalls)
	setInt(&l.MaxCodeBytes, over.MaxCodeBytes)
	setInt(&l.MaxResultBytes, over.MaxResultBytes)
	setInt(&l.MaxLogBytes, over.MaxLogBytes)
	setInt(&l.MaxConcurrentScripts, over.MaxConcurrentScripts)
	l.QueueWait = over.QueueWait.Or(l.QueueWait)
	l.MaxQueuedScripts = over.MaxQueuedScripts.Or(l.MaxQueuedScripts)
	return l, problems
}
