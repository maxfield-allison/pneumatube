package server

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDropLoggedResult(t *testing.T) {
	tests := []struct {
		name   string
		logs   []string
		result string
		want   []string
	}{
		{"whitespace only", []string{`{ "a": 1, "b": 2 }`, "diagnostic", `{"a":1,"b":2}`}, `{"a":1,"b":2}`, []string{"diagnostic"}},
		{"reordered keys", []string{`{"b":2,"a":1}`}, `{"a":1,"b":2}`, []string{`{"b":2,"a":1}`}},
		{"printed string", []string{"answer", `"answer"`}, `"answer"`, []string{}},
		{"large integer", []string{"9007199254740992", "9007199254740993"}, "9007199254740993", []string{"9007199254740992"}},
		{"diagnostic after JSON", []string{`{"id":3} received`}, `{"id":3}`, []string{`{"id":3} received`}},
		{"null result", []string{"null"}, "null", []string{"null"}},
		{"duplicate keys", []string{`{"id":1,"id":2}`}, `{"id":2}`, []string{`{"id":1,"id":2}`}},
		{"malformed Unicode in result", []string{"�", `"\ud801"`}, `"\ud800"`, []string{"�", `"\ud801"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dropLoggedResult(tt.logs, json.RawMessage(tt.result))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("logs = %q, want %q", got, tt.want)
			}
		})
	}
}
