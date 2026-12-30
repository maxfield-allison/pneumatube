package preview

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// A preview program is parsed as this grammar and regenerated for the runner. The original
// source is never executed. Bindings and fixture tools occupy distinct namespaces internally.
// statement = "const" name "=" (value | call) ";" | call ";" | return
//
//	| "if" "(" condition ")" (call ";" | return)
//
// return    = "return" [value | call] ";"
// call      = "await" tool "(" "{" [key ":" value {"," key ":" value}] "}" ")"
// condition = "!" value | value [("===" | "!==" | "<" | "<=" | ">" | ">=") value]
// value     = json-scalar | binding ["." field]
// Names and fields are lower-case ASCII identifiers. Keys can also be quoted JSON strings.
var scriptToken = regexp.MustCompile(`^(?:[a-z_][a-z_0-9]*|-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"|===|!==|<=|>=|[{}().,:;!=<>])`)

// Script is a validated preview program. Only the generated code reaches the runner.
type Script struct {
	source  string
	code    string
	fixture Fixture
}

const scriptHelpers = `
const __previewScalar = (value) => {
  const kind = typeof value;
  if (value === null || kind === "boolean" || kind === "string" || Number.isFinite(value)) return value;
  throw new Error("preview requires a JSON scalar");
};
const __previewField = (value, field) => {
  if (value === null || typeof value !== "object" || Array.isArray(value) || !Object.hasOwn(value, field)) {
    throw new Error("preview requires an own field of a bound JSON object");
  }
  return __previewScalar(value[field]);
};
const __previewNumber = (value) => {
  if (Number.isFinite(value)) return value;
  throw new Error("preview ordering comparisons require finite numbers");
};
`

// ParseScript checks the full script and resolves function names against the fixture before the
// sandbox starts. It retains the exact input bytes for the preview digest.
func ParseScript(fixture Fixture, source string) (Script, error) {
	if len(source) > runner.DefaultMaxCodeBytes || !utf8.ValidString(source) {
		return Script{}, fmt.Errorf("preview script must be valid UTF-8 and at most %d bytes", runner.DefaultMaxCodeBytes)
	}
	if strings.ContainsAny(source, "\u2028\u2029") || strings.Contains(strings.ReplaceAll(source, "\r\n", ""), "\r") {
		return Script{}, fmt.Errorf("unsupported preview script: use LF or CRLF line endings")
	}
	p := scriptParser{rest: source, line: 1, fixture: fixture, bindings: make(map[string]string)}
	p.advance()
	var code strings.Builder
	code.WriteString(scriptHelpers)
	for p.err == nil && p.token != "" {
		code.WriteString(p.statement())
	}
	if p.err != nil {
		return Script{}, p.err
	}
	if code.Len() > runner.DefaultMaxCodeBytes {
		return Script{}, fmt.Errorf("generated preview script exceeds %d bytes", runner.DefaultMaxCodeBytes)
	}
	return Script{source: source, code: code.String(), fixture: fixture}, nil
}

type scriptParser struct {
	rest     string
	token    string
	line     int
	err      error
	fixture  Fixture
	bindings map[string]string
}

func (p *scriptParser) advance() {
	p.token = ""
	if p.err != nil {
		return
	}
	for {
		trimmed := strings.TrimLeft(p.rest, " \t\r\n")
		p.line += strings.Count(p.rest[:len(p.rest)-len(trimmed)], "\n")
		p.rest = trimmed
		switch {
		case strings.HasPrefix(p.rest, "//"):
			_, rest, newline := strings.Cut(p.rest, "\n")
			p.rest = rest
			if newline {
				p.line++
			}
		case strings.HasPrefix(p.rest, "/*"):
			comment, rest, found := strings.Cut(p.rest[2:], "*/")
			if !found {
				p.reject("expected the end of the block comment")
				return
			}
			p.line += strings.Count(comment, "\n")
			p.rest = rest
		default:
			if p.rest == "" {
				return
			}
			p.token = scriptToken.FindString(p.rest)
			if p.token == "" {
				p.reject("unsupported token")
				return
			}
			p.rest = p.rest[len(p.token):]
			return
		}
	}
}

func (p *scriptParser) reject(message string) {
	if p.err == nil {
		p.err = fmt.Errorf("unsupported preview script at line %d: %s", p.line, message)
	}
}

func (p *scriptParser) take(token string) bool {
	if p.err != nil || p.token != token {
		return false
	}
	p.advance()
	return true
}

func (p *scriptParser) expect(token string) {
	if !p.take(token) {
		p.reject("expected " + token)
	}
}

func (p *scriptParser) statement() string {
	switch {
	case p.take("const"):
		return p.binding()
	case p.take("if"):
		p.expect("(")
		condition := p.condition()
		p.expect(")")
		return "if (" + condition + ") {" + p.callOrReturn() + "}\n"
	default:
		return p.callOrReturn()
	}
}

func (p *scriptParser) binding() string {
	name := p.identifier()
	if runner.ValidateFunctionName(name) != nil || p.bindings[name] != "" || p.fixture.hasTool(name) {
		p.reject("expected a new binding name distinct from fixture functions")
	}
	p.expect("=")
	value := p.valueOrCall()
	p.expect(";")
	binding := "__previewValue" + strconv.Itoa(len(p.bindings))
	p.bindings[name] = binding
	return "const " + binding + " = " + value + ";\n"
}

func (p *scriptParser) callOrReturn() string {
	line := p.line
	if p.take("return") {
		if p.take(";") {
			return "return;\n"
		}
		if p.line != line {
			p.reject("keep the return expression on the same line as return")
		}
		value := p.valueOrCall()
		p.expect(";")
		return "return " + value + ";\n"
	}
	if !p.take("await") {
		p.reject("expected an awaited fixture call or return")
		return ""
	}
	call := p.call()
	p.expect(";")
	return call + ";\n"
}

func (p *scriptParser) valueOrCall() string {
	if p.take("await") {
		return p.call()
	}
	return p.value()
}

func (p *scriptParser) call() string {
	name := p.identifier()
	if !p.fixture.hasTool(name) {
		p.reject("expected a function listed in the fixture")
	}
	p.expect("(")
	p.expect("{")
	values := make(map[string]bool)
	var args []string
	for p.err == nil && p.token != "}" {
		key, literal := p.key()
		if key == "__proto__" {
			p.reject("argument keys cannot use __proto__")
		}
		if values[key] {
			p.reject("expected a unique argument key")
		}
		values[key] = true
		p.expect(":")
		value := p.value()
		args = append(args, literal+": "+value)
		if !p.take(",") {
			break
		}
		if p.token == "}" {
			p.reject("expected an argument after the comma")
		}
	}
	p.expect("}")
	p.expect(")")
	return "await " + name + "({" + strings.Join(args, ", ") + "})"
}

func (p *scriptParser) identifier() string {
	token := p.token
	if token == "" || (token[0] != '_' && (token[0] < 'a' || token[0] > 'z')) {
		p.reject("expected a lower-case identifier")
		return ""
	}
	p.advance()
	return token
}

func (p *scriptParser) key() (name, literal string) {
	if strings.HasPrefix(p.token, `"`) {
		literal = p.token
		if err := json.Unmarshal([]byte(literal), &name); err != nil {
			p.reject("expected a JSON object key")
		}
		p.advance()
		return name, literal
	}
	name = p.identifier()
	return name, strconv.Quote(name)
}

func (p *scriptParser) value() string {
	token := p.token
	if token == "" {
		p.reject("expected a JSON scalar or binding")
		return ""
	}
	switch {
	case token == "true", token == "false", token == "null", token[0] == '"':
		p.advance()
		return token
	case token[0] == '-' || (token[0] >= '0' && token[0] <= '9'):
		if _, err := strconv.ParseFloat(token, 64); err != nil {
			p.reject("expected a finite JSON number")
		}
		p.advance()
		return token
	}
	name := p.identifier()
	binding, ok := p.bindings[name]
	if !ok {
		p.reject("expected an earlier binding or a JSON scalar")
	}
	if p.take(".") {
		return "__previewField(" + binding + ", " + strconv.Quote(p.identifier()) + ")"
	}
	return "__previewScalar(" + binding + ")"
}

func (p *scriptParser) condition() string {
	if p.take("!") {
		return "!" + p.value()
	}
	left := p.value()
	op := p.token
	switch op {
	case "===", "!==":
		p.advance()
		return left + " " + op + " " + p.value()
	case "<", "<=", ">", ">=":
		p.advance()
		return "__previewNumber(" + left + ") " + op + " __previewNumber(" + p.value() + ")"
	default:
		return left
	}
}
