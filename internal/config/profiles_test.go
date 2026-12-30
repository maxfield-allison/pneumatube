package config_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/config"
)

// topLevel sets every inheritable setting, so that a test can see which of them a profile changed.
const topLevel = minimal + `default_language: python
stubs: compact
limits:
  wall_time: 20s
  call_timeout: 4s
  max_calls: 30
  max_parallel_calls: 6
  max_code_bytes: 5000
  max_result_bytes: 6000
  max_log_bytes: 7000
  max_concurrent_scripts: 3
policy:
  allow: ["list_*"]
  deny: [list_secrets]
  allow_writes: [create_item]
server:
  token:
    env: TOP_TOKEN
`

func loadProfile(t *testing.T, yaml, name string) *config.Profile {
	t.Helper()
	cfg, err := load(t, yaml, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p, err := cfg.Profile(name)
	if err != nil {
		t.Fatalf("Profile(%q): %v", name, err)
	}
	return p
}

func TestProfileInheritsEachSettingItDoesNotSet(t *testing.T) {
	p := loadProfile(t, topLevel+"profiles:\n  small: {}\n", "small")

	wantLimits := config.Limits{WallTime: 20 * time.Second, CallTimeout: 4 * time.Second, ConnectTimeout: 15 * time.Second,
		MaxCalls: 30, MaxParallelCalls: 6, MaxCodeBytes: 5000, MaxResultBytes: 6000, MaxLogBytes: 7000, MaxResponseBytes: 4 << 20, MaxConcurrentScripts: 3,
		QueueWait: config.Set(2 * time.Second), MaxQueuedScripts: config.Set(16)}
	wantPolicy := config.Policy{Allow: []string{"list_*"}, Deny: []string{"list_secrets"}, AllowWrites: []string{"create_item"}}
	if p.DefaultLanguage != catalogue.Python || p.Stubs != catalogue.FormatCompact || p.Limits != wantLimits ||
		!reflect.DeepEqual(p.Policy, wantPolicy) || p.OwnsToken() || p.Filter() == nil {
		t.Fatalf("profile = %+v, want every top-level value and no token of its own", p)
	}
}

func TestResultHandlesAreAnIndependentProfileOptIn(t *testing.T) {
	cfg, err := load(t, minimal+`result_handles: true
profiles:
  analysis:
    result_handles: true
  ordinary: {}
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range cfg.Profiles() {
		want := profile.Name == config.DefaultProfileName || profile.Name == "analysis"
		if profile.ResultHandles != want {
			t.Errorf("profile %q handles enabled = %t, want %t", profile.Name, profile.ResultHandles, want)
		}
	}
}

func TestResultHandlesRejectDebugPayloadsFromTheEnvironment(t *testing.T) {
	_, err := load(t, minimal+`profiles:
  analysis:
    result_handles: true
`, env{"PNEUMATUBE_LOG_DEBUG_PAYLOADS": "true"})
	if err == nil || !strings.Contains(err.Error(), `profile "analysis": result_handles requires log.debug_payloads to be false`) {
		t.Fatalf("Load returned %v, want refusal of payload logging with result handles", err)
	}
}

func TestProfileOverridesOneSettingAndKeepsTheRest(t *testing.T) {
	hints := writeFile(t, t.TempDir(), "hints.yaml", goodHints)
	tests := []struct {
		name  string
		extra string
		check func(p *config.Profile) bool
	}{
		{"default language", "    default_language: typescript\n", func(p *config.Profile) bool {
			return p.DefaultLanguage == catalogue.TypeScript && p.Stubs == catalogue.FormatCompact
		}},
		{"stubs", "    stubs: full\n", func(p *config.Profile) bool {
			return p.Stubs == catalogue.FormatFull && p.DefaultLanguage == catalogue.Python
		}},
		{"one limit", "    limits:\n      max_calls: 5\n", func(p *config.Profile) bool {
			return p.Limits.MaxCalls == 5 && p.Limits.WallTime == 20*time.Second && p.Limits.MaxCodeBytes == 5000
		}},
		{"parallel calls", "    limits:\n      max_parallel_calls: 2\n", func(p *config.Profile) bool {
			return p.Limits.MaxParallelCalls == 2 && p.Limits.MaxCalls == 30 && p.Limits.CallTimeout == 4*time.Second
		}},
		{"every per-script limit", "    limits:\n      wall_time: 30s\n      call_timeout: 2s\n      max_calls: 5\n      max_parallel_calls: 2\n      max_code_bytes: 100\n      max_result_bytes: 200\n      max_log_bytes: 300\n      max_concurrent_scripts: 1\n", func(p *config.Profile) bool {
			l := p.Limits
			return l.WallTime == 30*time.Second && l.CallTimeout == 2*time.Second && l.MaxCalls == 5 && l.MaxParallelCalls == 2 && l.MaxCodeBytes == 100 &&
				l.MaxResultBytes == 200 && l.MaxLogBytes == 300 && l.MaxConcurrentScripts == 1 && l.ConnectTimeout == 15*time.Second
		}},
		{"hints file", "    hints_file: " + hints + "\n", func(p *config.Profile) bool {
			_, found := p.Hints().For("get_report")
			return found && p.HintsPath() == hints && p.Limits.MaxCalls == 30
		}},
		{"token", "    token:\n      env: SMALL_TOKEN\n", func(p *config.Profile) bool { return p.OwnsToken() && p.DefaultLanguage == catalogue.Python }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := loadProfile(t, topLevel+"profiles:\n  small:\n"+tt.extra, "small")

			if !tt.check(p) {
				t.Fatalf("profile = %+v, want only %s changed", p, tt.name)
			}
		})
	}
}

func TestProfileInheritsTheTopLevelHintsAndTheEnvironmentOverrides(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "hints.yaml", goodHints)
	path := writeFile(t, dir, "c.yaml", minimal+"hints_file: hints.yaml\nprofiles:\n  small: {}\n")

	cfg, err := config.Load(path, env{"PNEUMATUBE_STUBS": "compact", "PNEUMATUBE_LIMITS_MAX_CALLS": "9"}.lookup)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p, _ := cfg.Profile("small")
	if _, found := p.Hints().For("get_report"); !found || p.HintsPath() != filepath.Join(dir, "hints.yaml") ||
		p.Stubs != catalogue.FormatCompact || p.Limits.MaxCalls != 9 {
		t.Fatalf("profile = %+v, want the top-level hints and the environment's values", p)
	}
}

func TestProfilePolicyCarriesItsOwnReadsAndTheTopLevelReadsDoNotLeakIn(t *testing.T) {
	yaml := minimal + "policy:\n  reads: [list_a]\nprofiles:\n  mine:\n    policy:\n      reads: [list_b]\n  bare:\n    policy: {}\n  inherits: {}\n"

	mine := loadProfile(t, yaml, "mine")
	bare := loadProfile(t, yaml, "bare")
	inherits := loadProfile(t, yaml, "inherits")

	if !reflect.DeepEqual(mine.Policy.Reads, []string{"list_b"}) || len(bare.Policy.Reads) != 0 || !reflect.DeepEqual(inherits.Policy.Reads, []string{"list_a"}) {
		t.Fatalf("reads = %v, %v, %v, want [list_b], none and [list_a]", mine.Policy.Reads, bare.Policy.Reads, inherits.Policy.Reads)
	}
}

func TestProfilePolicyRejectsAReadsEntryThatAlsoGrantsAWrite(t *testing.T) {
	_, err := load(t, minimal+"profiles:\n  mine:\n    policy:\n      reads: [get_item]\n      allow_writes: [get_item]\n", nil)

	if err == nil || !strings.Contains(err.Error(), "profiles.mine") || !strings.Contains(err.Error(), "policy.reads") {
		t.Fatalf("err = %v, want the profile and the overlap named", err)
	}
}

func TestProfilePolicyReplacesTheTopLevelPolicyWholeInsteadOfMerging(t *testing.T) {
	yaml := topLevel + "profiles:\n  only-allow:\n    policy:\n      allow: [get_*]\n  empty:\n    policy: {}\n"

	only := loadProfile(t, yaml, "only-allow")
	empty := loadProfile(t, yaml, "empty")
	top := loadProfile(t, yaml, "default")

	if want := (config.Policy{Allow: []string{"get_*"}}); !reflect.DeepEqual(only.Policy, want) {
		t.Errorf("only-allow policy = %+v, want %+v with the top-level deny and allow_writes gone", only.Policy, want)
	}
	if !reflect.DeepEqual(empty.Policy, config.Policy{}) {
		t.Errorf("empty policy = %+v, want an empty policy, not the top-level one", empty.Policy)
	}
	if !reflect.DeepEqual(top.Policy.Deny, []string{"list_secrets"}) {
		t.Errorf("default policy = %+v, want the top-level one untouched", top.Policy)
	}
}

func TestProfileRejectsAnUnknownKeyAndNamesTheProfileAndTheKey(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"top-level key of the profile", "profiles:\n  small:\n    defalt_language: python\n", `profiles.small: unknown key "defalt_language"`},
		{"key inside limits", "profiles:\n  small:\n    limits:\n      wall_tme: 5s\n", `profiles.small: unknown key "wall_tme"`},
		{"key inside policy", "profiles:\n  big:\n    policy:\n      alow: [x]\n", `profiles.big: unknown key "alow"`},
		{"a setting that only exists at the top level", "profiles:\n  small:\n    server: {}\n", `profiles.small: unknown key "server"`},
		{"profiles is not a mapping", "profiles: [small]\n", "profiles must be a mapping"},
		{"a profile defined twice", "profiles:\n  small: {}\n  small: {}\n", "profiles.small is defined twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+tt.yaml, nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestProfileRejectsABadOrReservedName(t *testing.T) {
	tests := []struct{ name, key, want string }{
		{"reserved", "default", `profiles.default: the name "default" is reserved`},
		{"upper case", "Small", `profiles.Small: the name "Small" must be 1 to 32 characters`},
		{"underscore", "my_profile", "lower-case letters, digits"},
		{"space", `"my profile"`, "lower-case letters, digits"},
		{"slash", `"a/b"`, "lower-case letters, digits"},
		{"too long", strings.Repeat("a", 33), "1 to 32 characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+"profiles:\n  "+tt.key+": {}\n", nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestProfileAcceptsTheEdgesOfTheNameRule(t *testing.T) {
	cfg, err := load(t, minimal+"profiles:\n  a: {}\n  "+strings.Repeat("z", 32)+": {}\n  0-9-x: {}\n", nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"default", "0-9-x", "a", strings.Repeat("z", 32)}
	if got := cfg.ProfileNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("names = %v, want %v with default first and the rest in order", got, want)
	}
}

func TestProfileRejectsLimitsThatBelongToTheSharedConnectionOrExceedACeiling(t *testing.T) {
	tests := []struct{ name, limits, want string }{
		{"connect timeout", "connect_timeout: 1s", "profiles.small.limits.connect_timeout cannot be set for a profile"},
		{"response bytes", "max_response_bytes: 100", "profiles.small.limits.max_response_bytes cannot be set for a profile"},
		{"call timeout above the top level", "call_timeout: 9s", "profiles.small.limits.call_timeout 9s exceeds the top-level 4s"},
		{"concurrency above the top level", "max_concurrent_scripts: 4", "profiles.small.limits.max_concurrent_scripts 4 exceeds the top-level 3"},
		{"parallel calls above the ceiling", "max_parallel_calls: 1001", "profiles.small.limits.max_parallel_calls must not exceed 1000"},
		{"negative parallel calls", "max_parallel_calls: -1", "profiles.small.limits.max_parallel_calls must be greater than zero"},
		{"negative limit", "max_calls: -2", "profiles.small.limits.max_calls must be greater than zero"},
		{"negative duration", "wall_time: -1s", "profiles.small.limits.wall_time must be longer than zero"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, topLevel+"profiles:\n  small:\n    limits:\n      "+tt.limits+"\n", nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestProfileInheritsTheQueueSettingsAndOverridesEachOnItsOwnIncludingWithZero(t *testing.T) {
	tests := []struct {
		name, limits string
		wait         time.Duration
		queued       int
	}{
		{"inherits both", "", 7 * time.Second, 25},
		{"its own wait", "queue_wait: 1s", time.Second, 25},
		{"its own places", "max_queued_scripts: 3", 7 * time.Second, 3},
		{"a larger queue than the top level", "queue_wait: 5m\n      max_queued_scripts: 10000", 5 * time.Minute, 10000},
		{"no wait turns its queue off", "queue_wait: 0", 0, 25},
		{"no places turns its queue off", "max_queued_scripts: 0", 7 * time.Second, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yaml := strings.Replace(topLevel, "  max_concurrent_scripts: 3\n", "  max_concurrent_scripts: 3\n  queue_wait: 7s\n  max_queued_scripts: 25\n", 1)
			body := "profiles:\n  small:\n    limits:\n      " + tt.limits + "\n"
			if tt.limits == "" {
				body = "profiles:\n  small: {}\n"
			}

			p := loadProfile(t, yaml+body, "small")

			if p.Limits.QueueWait != config.Set(tt.wait) || p.Limits.MaxQueuedScripts != config.Set(tt.queued) {
				t.Errorf("queue_wait = %+v, max_queued_scripts = %+v, want %s and %d", p.Limits.QueueWait, p.Limits.MaxQueuedScripts, tt.wait, tt.queued)
			}
		})
	}
}

func TestProfileRefusesQueueSettingsOutsideTheirBoundsAndNamesTheProfileKey(t *testing.T) {
	tests := []struct{ name, limits, want string }{
		{"negative wait", "queue_wait: -2s", "profiles.small.limits.queue_wait must be between 0 and 5m0s, got -2s"},
		{"wait above the ceiling", "queue_wait: 10m", "profiles.small.limits.queue_wait must be between 0 and 5m0s, got 10m0s"},
		{"negative places", "max_queued_scripts: -4", "profiles.small.limits.max_queued_scripts must be between 0 and 10000, got -4"},
		{"places above the ceiling", "max_queued_scripts: 10001", "profiles.small.limits.max_queued_scripts must be between 0 and 10000, got 10001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, topLevel+"profiles:\n  small:\n    limits:\n      "+tt.limits+"\n", nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestProfileInheritsTheQueueSettingsTheEnvironmentSet(t *testing.T) {
	cfg, err := load(t, topLevel+"profiles:\n  small: {}\n", env{"PNEUMATUBE_LIMITS_QUEUE_WAIT": "0", "PNEUMATUBE_LIMITS_MAX_QUEUED_SCRIPTS": "9"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	p, err := cfg.Profile("small")

	if err != nil {
		t.Fatal(err)
	}
	if p.Limits.QueueWait != config.Set(time.Duration(0)) || p.Limits.MaxQueuedScripts != config.Set(9) {
		t.Errorf("queue_wait = %+v, max_queued_scripts = %+v, want the environment's 0 and 9 inherited", p.Limits.QueueWait, p.Limits.MaxQueuedScripts)
	}
}

func TestProfileAllowsACallTimeoutAndConcurrencyEqualToTheTopLevel(t *testing.T) {
	p := loadProfile(t, topLevel+"profiles:\n  small:\n    limits:\n      call_timeout: 4s\n      max_concurrent_scripts: 3\n", "small")

	if p.Limits.CallTimeout != 4*time.Second || p.Limits.MaxConcurrentScripts != 3 {
		t.Fatalf("limits = %+v, want the values at the ceiling accepted", p.Limits)
	}
}

func TestProfileReportsBadValuesWithTheProfileKeyAndAcceptsNothingElseWrong(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"language", "default_language: cobol", `profiles.small.default_language: unknown language "cobol"`},
		{"stubs", "stubs: tiny", `profiles.small.stubs: unknown format "tiny"`},
		{"policy pattern", "policy:\n      deny: [\"x[\"]", `profiles.small: policy.deny: "x[" is not a valid pattern`},
		{"hints file", "hints_file: absent.yaml", "profiles.small.hints_file:"},
		{"token with two sources", "token: {env: A, file: /b}", "profiles.small.token needs exactly one of env and file"},
		{"token with a prefix", "token: {env: A, prefix: \"Bearer \"}", "profiles.small.token.prefix is not used"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, minimal+"profiles:\n  small:\n    "+tt.body+"\n", nil)

			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestProfileTokenIsItsOwnWhenSetAndTheTopLevelOneOtherwise(t *testing.T) {
	cfg, err := load(t, topLevel+"profiles:\n  own:\n    token:\n      env: OWN_TOKEN\n  shared: {}\n", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	e := env{"TOP_TOKEN": "top-placeholder", "OWN_TOKEN": "own-placeholder"}
	own, _ := cfg.Profile("own")
	shared, _ := cfg.Profile("shared")
	def, _ := cfg.Profile("")

	gotOwn, okOwn, errOwn := cfg.ResolveProfileToken(own, e.lookup)
	gotShared, okShared, errShared := cfg.ResolveProfileToken(shared, e.lookup)
	gotDef, okDef, errDef := cfg.ResolveProfileToken(def, e.lookup)

	if errOwn != nil || errShared != nil || errDef != nil || !okOwn || !okShared || !okDef {
		t.Fatalf("errors %v %v %v ok %v %v %v, want three tokens", errOwn, errShared, errDef, okOwn, okShared, okDef)
	}
	if gotOwn.Reveal() != "own-placeholder" || gotShared.Reveal() != "top-placeholder" || gotDef.Reveal() != "top-placeholder" {
		t.Fatalf("tokens own=%q shared=%q default=%q, want own, then the top-level one twice", gotOwn.Reveal(), gotShared.Reveal(), gotDef.Reveal())
	}
}

func TestProfileTokenErrorNamesTheProfileAndNeverTheValue(t *testing.T) {
	cfg, err := load(t, minimal+"profiles:\n  small:\n    token:\n      env: SMALL_TOKEN\n", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	small, _ := cfg.Profile("small")

	_, _, err = cfg.ResolveProfileToken(small, env{}.lookup)

	if err == nil || !strings.Contains(err.Error(), "profiles.small.token: environment variable SMALL_TOKEN is not set") {
		t.Fatalf("error = %v, want the profile and the variable named", err)
	}
}

func TestProfileLookupWithNoNameIsTheDefaultAndAnUnknownNameListsTheKnownOnes(t *testing.T) {
	cfg, err := load(t, minimal+"profiles:\n  small: {}\n  big: {}\n", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	def, defErr := cfg.Profile("")
	_, err = cfg.Profile("tiny")

	if defErr != nil || def.Name != "default" {
		t.Errorf("Profile(\"\") = %v, %v, want the default profile", def, defErr)
	}
	if err == nil || !strings.Contains(err.Error(), `unknown profile "tiny"; known profiles: default, big, small`) {
		t.Errorf("error = %v, want the known names listed", err)
	}
}

func TestAFileWithNoProfilesHasOnlyTheDefaultOne(t *testing.T) {
	cfg, err := load(t, minimal, nil)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.ProfileNames(); !reflect.DeepEqual(got, []string{"default"}) {
		t.Fatalf("names = %v, want just default", got)
	}
}

func TestSearchRoutesAndNextStepHintsDefaultOnAndProfilesCanDisableThem(t *testing.T) {
	cfg, err := load(t, minimal+`profiles:
  inherited: {}
  disabled:
    search_routes: false
    next_step_hints: false
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cfg.Profiles() {
		want := p.Name != "disabled"
		if p.SearchRoutes != want || p.NextStepHints != want {
			t.Errorf("profile %s has search routes %t and next step hints %t, want each %t",
				p.Name, p.SearchRoutes, p.NextStepHints, want)
		}
	}
}

func TestProfileCanReenableHintsDisabledByTheEnvironment(t *testing.T) {
	cfg, err := load(t, minimal+`search_routes: true
next_step_hints: true
profiles:
  inherited: {}
  enabled:
    search_routes: true
    next_step_hints: true
`, env{
		"PNEUMATUBE_SEARCH_ROUTES":   "false",
		"PNEUMATUBE_NEXT_STEP_HINTS": "false",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cfg.Profiles() {
		want := p.Name == "enabled"
		if p.SearchRoutes != want || p.NextStepHints != want {
			t.Errorf("profile %s has search routes %t and next step hints %t, want each %t",
				p.Name, p.SearchRoutes, p.NextStepHints, want)
		}
	}
}
