package scriptlibrary_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
)

// secretValue stands for an argument value, which no message may repeat.
const secretValue = "s3cret-argument-value"

const rolloutSchema = `{"type":"object","additionalProperties":false,"required":["application"],"properties":{
	"application":{"type":"string","maxLength":30,"pattern":"^[a-z-]+$"},
	"mode":{"enum":["fast","full"]},
	"limit":{"type":"integer","minimum":1,"maximum":10},
	"filter":{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"type":"string"}}},
	"names":{"type":"array","maxItems":2,"items":{"type":"string","minLength":2}},
	"labels":{"type":"object","additionalProperties":{"type":"string"}},
	"since":{"anyOf":[{"type":"string"},{"type":"null"}]}}}`

func loadWithInput(t *testing.T, schema string) scriptlibrary.Entry {
	t.Helper()
	dir := t.TempDir()
	source := "return {};\n"
	if err := os.WriteFile(filepath.Join(dir, "count.ts"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"version":1,"scripts":[{"name":"script_count","description":"Count.","owner":"test",
		"source":"count.ts","sha256":"%x","functions":[],
		"input_schema":%s,"output_schema":{"type":"object"}}]}`, sha256.Sum256([]byte(source)), schema)
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := scriptlibrary.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return entries[0]
}

func TestBindSaysWhatIsWrongWithTheArgumentsWithoutRepeatingTheirValues(t *testing.T) {
	entry := loadWithInput(t, rolloutSchema)
	tests := []struct {
		name      string
		arguments string
		want      []string
	}{
		{"a misnamed field", `{"name":"` + secretValue + `"}`,
			[]string{`missing required field "application"`, `unexpected field "name"`}},
		{"a wrong type", `{"application":["` + secretValue + `"]}`, []string{`"application": expected string, got array`}},
		{"a long string", `{"application":"` + strings.Repeat("a", 31) + `"}`, []string{`"application": expected at most 30 characters`}},
		{"a pattern", `{"application":"` + strings.ToUpper(secretValue) + `"}`, []string{`"application": expected a string matching "^[a-z-]+$"`}},
		{"an enum", `{"application":"a","mode":"` + secretValue + `"}`, []string{`"mode": expected one of "fast", "full"`}},
		{"a fraction", `{"application":"a","limit":2.5}`, []string{`"limit": expected integer, got number`}},
		{"a minimum", `{"application":"a","limit":0}`, []string{`"limit": expected at least 1`}},
		{"a maximum", `{"application":"a","limit":987654}`, []string{`"limit": expected at most 10`}},
		{"a nested missing and unexpected field", `{"application":"a","filter":{"knd":"` + secretValue + `"}}`,
			[]string{`missing required field "filter.kind"`, `unexpected field "filter.knd"`}},
		{"an array item", `{"application":"a","names":["ok","x"]}`, []string{`"names[1]": expected at least 2 characters`}},
		{"too many items", `{"application":"a","names":["aa","bb","cc"]}`, []string{`"names": expected at most 2 items, got 3`}},
		{"a map value, whose key is data", `{"application":"a","labels":{"` + secretValue + `":1}}`,
			[]string{`"labels.*": expected string, got integer`}},
		{"a choice of forms", `{"application":"a","since":5}`, []string{`"since": expected string or null, got integer`}},
		{"not an object", `["` + secretValue + `"]`, []string{"arguments must be a JSON object, got array", `missing required field "application"`}},
		{"omitted", ``, []string{`schema: missing required field "application". Accepted`}},
		{"null", `null`, []string{`schema: missing required field "application". Accepted`}},
		{"a string", `"` + secretValue + `"`, []string{"arguments must be a JSON object, got string"}},
		{"a number", `987654`, []string{"arguments must be a JSON object, got integer"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := entry.Bind(json.RawMessage(tt.arguments))

			if err == nil {
				t.Fatal("the arguments were accepted")
			}
			message := err.Error()
			for _, want := range append(tt.want, `Accepted fields: "application" (required, string), "filter"`) {
				if !strings.Contains(message, want) {
					t.Errorf("message %q lacks %q", message, want)
				}
			}
			for _, value := range []string{secretValue, strings.ToUpper(secretValue), "987654", strings.Repeat("a", 31)} {
				if strings.Contains(message, value) {
					t.Errorf("message repeats an argument value: %q", message)
				}
			}
		})
	}
}

func TestBindBoundsAndCleansTheFieldNamesItRepeats(t *testing.T) {
	entry := loadWithInput(t, rolloutSchema)
	// A line break, a terminal escape and a right-to-left override, and one very long name.
	hostile := "bad\n" + string(rune(0x1b)) + "[31m" + string(rune(0x202e)) + "name"
	fields := map[string]int{hostile: 1, strings.Repeat("a", 5000): 1}
	for i := range 500 {
		fields[fmt.Sprintf("extra_%03d", i)] = 1
	}
	arguments, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	_, err = entry.Bind(arguments)

	if err == nil {
		t.Fatal("the arguments were accepted")
	}
	message := err.Error()
	if len(message) > 1200 {
		t.Errorf("message has %d bytes", len(message))
	}
	if i := strings.IndexFunc(message, func(r rune) bool { return !unicode.IsPrint(r) }); i >= 0 {
		t.Errorf("message has an unprintable character at byte %d: %q", i, message)
	}
	if strings.Contains(message, strings.Repeat("a", 100)) {
		t.Errorf("message repeats a long field name whole: %q", message)
	}
	for _, want := range []string{`missing required field "application"`, "more", `Accepted fields: "application" (required, string)`} {
		if !strings.Contains(message, want) {
			t.Errorf("message %q lacks %q", message, want)
		}
	}
}

func TestBindNamesTheAcceptedFieldsWhenItCannotNameTheBrokenRule(t *testing.T) {
	entry := loadWithInput(t, `{"type":"object","properties":{"a":{"type":"string"}},"not":{"required":["a"]}}`)

	_, err := entry.Bind(json.RawMessage(`{"a":"` + secretValue + `"}`))

	want := `arguments do not match the saved script input schema: they break a rule of the schema. Accepted fields: "a" (string)`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestBindTakesOmittedOrNullArgumentsAsAnEmptyObject(t *testing.T) {
	entry := loadWithInput(t, `{"type":"object","properties":{"node":{"type":"string"}},"required":[],"additionalProperties":false}`)
	for _, arguments := range []string{"", "null", " null ", "{}"} {
		t.Run("arguments "+arguments, func(t *testing.T) {
			code, err := entry.Bind(json.RawMessage(arguments))

			if err != nil || !strings.HasPrefix(code, `const args = JSON.parse("{}");`+"\n") {
				t.Fatalf("code = %q, error = %v", code, err)
			}
		})
	}
}

const mergeRequestsSchema = `{"type":"object","additionalProperties":false,"required":["merge_requests"],"properties":{
	"merge_requests":{"type":"array","minItems":1,"maxItems":2,"items":{"type":"object","additionalProperties":false,
		"required":["project","iid"],"properties":{"project":{"type":"string"},"iid":{"type":"integer"},"notes":{"type":"boolean"}}}}}}`

func TestBindShowsTheItemShapeAndTheCounts(t *testing.T) {
	entry := loadWithInput(t, mergeRequestsSchema)
	const accepted = `Accepted fields: "merge_requests" (required, array of {project: string, iid: integer, notes?: boolean})`
	item := `{"project":"` + secretValue + `","iid":1}`
	tests := []struct {
		name      string
		arguments string
		want      []string
	}{
		{"flat fields instead of the list", `{"project":"` + secretValue + `","iids":[1,2]}`,
			[]string{`missing required field "merge_requests"`, `unexpected field "iids"`, `unexpected field "project"`}},
		{"more items than allowed", `{"merge_requests":[` + item + "," + item + "," + item + `]}`,
			[]string{`"merge_requests": expected at most 2 items, got 3`}},
		{"fewer items than allowed", `{"merge_requests":[]}`, []string{`"merge_requests": expected at least 1 items, got 0`}},
		{"an item of the wrong type", `{"merge_requests":[` + item + `,7]}`, []string{`"merge_requests[1]": expected object, got integer`}},
		{"a field of the wrong type in an item", `{"merge_requests":[{"project":"a","iid":"` + secretValue + `"}]}`,
			[]string{`"merge_requests[0].iid": expected integer, got string`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := entry.Bind(json.RawMessage(tt.arguments))

			if err == nil {
				t.Fatal("the arguments were accepted")
			}
			for _, want := range append(tt.want, accepted) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("message %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), secretValue) {
				t.Errorf("message repeats an argument value: %q", err)
			}
		})
	}
}

func TestBindShowsAScalarItemType(t *testing.T) {
	entry := loadWithInput(t, `{"type":"object","properties":{"iids":{"type":"array","items":{"type":"integer"}}}}`)

	_, err := entry.Bind(json.RawMessage(`{"iids":[1,"` + secretValue + `"]}`))

	want := `arguments do not match the saved script input schema: "iids[1]": expected integer, got string. Accepted fields: "iids" (array of integer)`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
