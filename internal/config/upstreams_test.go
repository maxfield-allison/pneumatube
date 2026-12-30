package config_test

import (
	"strings"
	"testing"
)

const namedUpstreams = `upstreams:
  - name: alpha
    url: http://example.test/mcp
  - name: beta
    command: ["/path/to/server", "--stdio"]
`

func TestLoadValidatesNamedUpstreamBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"mixed", minimal + namedUpstreams, "either upstream or upstreams"},
		{"empty", "upstreams: []\n", "must contain 1 to 8 sources"},
		{"ambiguous prefix", strings.Replace(namedUpstreams, "name: beta", "name: beta__one", 1), "upstreams[1].name"},
		{"duplicate", strings.Replace(namedUpstreams, "name: beta", "name: alpha", 1), "duplicates upstream"},
		{"both transports", namedUpstreams + "    url: http://example.test/mcp\n", "exactly one of url and command"},
		{"relative command", strings.Replace(namedUpstreams, "/path/to/server", "./server", 1), "absolute executable"},
		{"stdio headers", namedUpstreams + "    headers: {Authorization: {env: TOKEN}}\n", "headers requires an HTTP url"},
		{"unknown profile source", namedUpstreams + "profiles: {small: {upstreams: [other]}}\n", "contains an unknown name"},
		{"empty profile source set", namedUpstreams + "profiles: {small: {upstreams: []}}\n", "needs 1 to 8 configured names"},
		{"legacy profile subset", minimal + "profiles: {small: {upstreams: [demo]}}\n", "requires top-level upstreams"},
		{"named wildcard write", namedUpstreams + "policy: {allow_writes: ['alpha__update_*']}\n", "policy.allow_writes"},
		{"named profile wildcard write", namedUpstreams + "profiles: {small: {policy: {allow_writes: ['beta__update_*']}}}\n", "policy.allow_writes"},
		{"named wildcard read", namedUpstreams + "policy: {reads: ['alpha__list_*']}\n", "policy.reads: exact canonical function name required"},
		{"named profile wildcard read", namedUpstreams + "profiles: {small: {policy: {reads: ['beta__list_*']}}}\n", "profiles.small"},
		{"named read and write grant", namedUpstreams + "policy: {reads: [alpha__list_a], allow_writes: [alpha__list_a]}\n", "policy.reads: \"alpha__list_a\" is also in policy.allow_writes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, tc.yaml, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want %q", err, tc.want)
			}
		})
	}
}
