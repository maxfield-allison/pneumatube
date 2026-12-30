package preview

import "testing"

func TestFixtureRejectsAmbiguousOrInvalidPolicies(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"no reads", `{"writes":[]}`},
		{"no writes", `{"reads":{}}`},
		{"unknown field", `{"reads":{},"writes":[],"other":null}`},
		{"wrong field case", `{"Reads":{},"writes":[]}`},
		{"duplicate field", `{"reads":{},"reads":{},"writes":[]}`},
		{"duplicate read", `{"reads":{"lookup":1,"lookup":2},"writes":[]}`},
		{"duplicate write", `{"reads":{},"writes":["change","change"]}`},
		{"read write overlap", `{"reads":{"lookup":null},"writes":["lookup"]}`},
		{"invalid read name", `{"reads":{"return":null},"writes":[]}`},
		{"invalid write name", `{"reads":{},"writes":["__hidden"]}`},
		{"invalid read value", `{"reads":{"lookup":NaN},"writes":[]}`},
		{"invalid UTF-8", "{\"reads\":{\"lookup\":\"\xff\"},\"writes\":[]}"},
		{"null reads", `{"reads":null,"writes":[]}`},
		{"null writes", `{"reads":{},"writes":null}`},
		{"wrong writes type", `{"reads":{},"writes":{}}`},
		{"non-string write name", `{"reads":{},"writes":[1]}`},
		{"trailing data", `{"reads":{},"writes":[]} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseFixture([]byte(tc.data)); err == nil {
				t.Fatal("expected the fixture to be rejected")
			}
		})
	}
}
