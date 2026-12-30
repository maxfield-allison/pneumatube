package config_test

import (
	"reflect"
	"strings"
	"testing"
)

func TestDirectToolListsAreValidatedBeforeServingAndDoNotInherit(t *testing.T) {
	cfg, err := load(t, minimal+"direct_tools: [list_items]\nprofiles:\n  plain: {}\n  chosen:\n    direct_tools: [get_user]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]string{"default": {"list_items"}, "plain": nil, "chosen": {"get_user"}} {
		profile, err := cfg.Profile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(profile.DirectTools, want) {
			t.Fatalf("%s direct_tools=%v want=%v", name, profile.DirectTools, want)
		}
	}
	for _, value := range []string{"[\"*\"]", "[read, read]", "[READ]", "[__hidden]", "[" + strings.Repeat("a", 122) + "]"} {
		for _, yaml := range []string{"direct_tools: " + value + "\n", "profiles:\n  bad:\n    direct_tools: " + value + "\n"} {
			if _, err := load(t, minimal+yaml, nil); err == nil || !strings.Contains(err.Error(), "direct_tools") {
				t.Fatalf("accepted %q: %v", yaml, err)
			}
		}
	}
}
