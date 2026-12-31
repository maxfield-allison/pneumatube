package server_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExecuteWarnsWhenJSONParseRoundsAnInteger(t *testing.T) {
	h := start(t, setup{withDeno: true})
	session := h.connect(t, "")

	for _, test := range []struct{ language, code, want string }{
		{"typescript", `return JSON.parse("9007199254740993");`, `9007199254740992`},
		{"javascript", `return {ids: [JSON.parse("-9007199254740993"), 1e21, "9007199254740993"]};`, `{"ids":[-9007199254740992,1e+21,"9007199254740993"]}`},
	} {
		t.Run(test.language, func(t *testing.T) {
			result := call(t, session, "execute", map[string]any{"language": test.language, "code": test.code})
			var got reply
			if err := json.Unmarshal([]byte(text(t, result)), &got); err != nil {
				t.Fatalf("decode execute reply: %v", err)
			}
			if !got.OK || string(got.Result) != test.want {
				t.Fatalf("reply = %+v, want the original runner result %s", got, test.want)
			}
			if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "safe integer range") {
				t.Errorf("warnings = %q, want one safe integer warning", got.Warnings)
			}
		})
	}
}

func TestExecuteWarnsWhenAReaderMayRoundAPythonInteger(t *testing.T) {
	h := start(t, setup{withPython: true})
	session := h.connect(t, "")

	result := call(t, session, "execute", map[string]any{"language": "python", "code": `[9007199254740993, str(9007199254740993)]`})

	var got reply
	if err := json.Unmarshal([]byte(text(t, result)), &got); err != nil {
		t.Fatalf("decode execute reply: %v", err)
	}
	if !got.OK || string(got.Result) != `[9007199254740993,"9007199254740993"]` {
		t.Fatalf("reply = %+v, want the exact integer", got)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "may round it when it reads the reply") {
		t.Errorf("warnings = %q, want one warning about the reader", got.Warnings)
	}
}
