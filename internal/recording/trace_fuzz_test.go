package recording

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const traceHead = `{"version":1,"language":"typescript","source_sha256":"0000000000000000000000000000000000000000000000000000000000000000",`

// FuzzParseTrace feeds arbitrary bytes to the loader of a recording file. A trace that loads must
// survive being written the way Publish writes it and loaded again, with the same content.
func FuzzParseTrace(f *testing.F) {
	for _, seed := range traceSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		first, err := parse(data)
		if err != nil {
			return
		}
		body, err := encodeJSON(first)
		if err != nil {
			t.Fatalf("encoding a loaded trace: %v", err)
		}
		second, err := parse(body)
		if err != nil {
			t.Fatalf("a loaded trace did not load again: %v\nbody: %s", err, body)
		}
		if !sameTrace(first, second) {
			t.Fatalf("trace changed across a write and load\nfirst:  %+v\nsecond: %+v", first, second)
		}
		again, err := encodeJSON(second)
		if err != nil || !bytes.Equal(body, again) {
			t.Fatalf("encoding is not stable: %v\n%s\n%s", err, body, again)
		}
	})
}

// FuzzCanonicalArguments checks that argument normalization never panics and is idempotent, since
// replay compares the normalized arguments of a recorded call with those of a live one.
func FuzzCanonicalArguments(f *testing.F) {
	for _, seed := range []string{
		`{}`, `{"a":1,"b":[true,null,"x"]}`, `{"b":1,"a":2}`, `{"a":1,"a":2}`, `[]`, `null`, `1`, `"text"`,
		`{"s":"😀"}`, `{"s":"\ud83d"}`, `{"s":"\ude00\ud83d"}`, `{"s":"\\ud83d"}`, `{"s":"\u0000"}`,
		`{"n":1e999}`, `{"n":123456789012345678901234567890}`, `{"s":"<>&"}`,
		"{\"s\":\"\xff\"}", strings.Repeat(`{"a":`, 5000) + `1` + strings.Repeat(`}`, 5000), ``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		first, err := canonicalArguments(data)
		if err != nil {
			return
		}
		second, err := canonicalArguments(first)
		if err != nil || !bytes.Equal(first, second) {
			t.Fatalf("normalizing twice changed the arguments: %v\n%s\n%s", err, first, second)
		}
	})
}

func sameTrace(a, b *Trace) bool {
	if a.Version != b.Version || a.Language != b.Language || a.SourceSHA256 != b.SourceSHA256 ||
		!reflect.DeepEqual(a.Functions, b.Functions) || len(a.Calls) != len(b.Calls) {
		return false
	}
	for i := range a.Calls {
		x, y := a.Calls[i], b.Calls[i]
		if x.Function != y.Function || x.errorText != y.errorText ||
			!bytes.Equal(x.Arguments, y.Arguments) || !sameJSON(x.Result, y.Result) || !sameJSON(x.Error, y.Error) {
			return false
		}
	}
	return true
}

// sameJSON compares two raw values ignoring insignificant whitespace.
func sameJSON(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y bytes.Buffer
	if json.Compact(&x, a) != nil || json.Compact(&y, b) != nil {
		return false
	}
	return bytes.Equal(x.Bytes(), y.Bytes())
}

func traceSeeds() []string {
	return []string{
		traceHead + `"functions":[],"calls":[]}`,
		traceHead + `"functions":["get_count"],"calls":[{"function":"get_count","arguments":{"b":1,"a":[1,2]},"result":{"n": 42}}]}`,
		traceHead + `"functions":["a","b"],"calls":[{"function":"a","arguments":{},"error":"it failed"},{"function":"b","arguments":{"x":"<&>"},"result":null}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{"s":"😀"},"result":"ok"}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{"s":"\ud83d"},"result":"ok"}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{},"error":"\ud83d"}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{},"error":null,"result":1}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{},"result":1,"result":2}]}`,
		traceHead + `"functions":["a","a"],"calls":[]}`,
		traceHead + `"functions":["__x"],"calls":[]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":null,"result":1}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":[],"result":1}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{"k":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `},"result":1}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{},"result":` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{"n":1e999},"result":1}]}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{},"result":1}]}` + `{}`,
		traceHead + `"functions":["a"],"calls":[{"function":"a","arguments":{},"result":"` + "\x00\xff" + `"}]}`,
		`{"version":1,"language":"typescript","source_sha256":"xyz","functions":[],"calls":[]}`,
		`{"version":2}`, `[]`, `null`, ``, `{`, `{"version":1,"unknown":true}`,
	}
}
