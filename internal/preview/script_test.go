package preview

import (
	"strings"
	"testing"
)

func TestScriptRejectsAmbiguousBindingsCallsAndArguments(t *testing.T) {
	fixture, err := ParseFixture([]byte(`{"reads":{"get_guest":{}},"writes":["create_snapshot"]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		source string
	}{
		{"later binding", `await create_snapshot({guest: guest.id}); const guest = await get_guest({});`},
		{"duplicate binding", `const guest = 1; const guest = 2;`},
		{"fixture name binding", `const get_guest = 1;`},
		{"duplicate escaped key", `await create_snapshot({id: 1, "i\u0064": 2});`},
		{"prototype argument key", `await create_snapshot({__proto__: null});`},
		{"escaped prototype argument key", `await create_snapshot({"\u005f_proto__": null});`},
		{"trailing argument comma", `await create_snapshot({id: 1,});`},
		{"object value", `await create_snapshot({guest: {id: 1}});`},
		{"method lookup", `const guest = await get_guest({}); await create_snapshot({id: guest.id()});`},
		{"bracket lookup", `const guest = await get_guest({}); await create_snapshot({id: guest["id"]});`},
		{"loose comparison", `if (1 == "1") await create_snapshot({});`},
		{"nonfinite number", `await create_snapshot({id: 1e400});`},
		{"implicit semicolon", "return\n"},
		{"bare carriage return in comment", "// ignored\rreturn await create_snapshot({});"},
		{"Unicode line separator in comment", "// ignored\u2028return await create_snapshot({});"},
		{"Unicode paragraph separator in comment", "// ignored\u2029return await create_snapshot({});"},
		{"line break before return value", "return\n41;"},
		{"CRLF before returned call", "return\r\nawait create_snapshot({});"},
		{"comment containing line break before returned call", "return /*\n */ await create_snapshot({});"},
		{"single-line comment before returned call", "return // ignored\nawait create_snapshot({});"},
		{"unclosed comment", "return; /* the rest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseScript(fixture, tc.source); err == nil || !strings.Contains(err.Error(), "unsupported preview script") {
				t.Fatalf("got %v, want a preview grammar error", err)
			}
		})
	}
}

func TestScriptAcceptsCRLFAndSameLineReturnExpression(t *testing.T) {
	fixture, err := ParseFixture([]byte(`{"reads":{},"writes":["create_snapshot"]}`))
	if err != nil {
		t.Fatal(err)
	}
	source := "// first statement\r\nreturn /* explanation */ await create_snapshot({});\r\n"
	script, err := ParseScript(fixture, source)
	if err != nil || script.source != source || !strings.HasSuffix(script.code, "return await create_snapshot({});\n") {
		t.Fatalf("got error %v, want CRLF accepted with original source preserved", err)
	}
}
