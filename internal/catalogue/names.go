package catalogue

import (
	"strconv"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// MaxFunctionNameLen bounds a generated function name. It is well under the runner's own limit
// so that a collision suffix always fits.
const MaxFunctionNameLen = 64

// reservedSuffix is appended to a name that would shadow a language keyword or builtin.
const reservedSuffix = "_tool"

// shadowedNames are lower-case names that a function declared as a script global would hide:
// Python keywords and builtins, globals present in the Deno worker, and words with a special
// meaning in TypeScript. Names the JavaScript grammar reserves are checked by the runner.
var shadowedNames = toSet(
	// Python keywords and soft keywords.
	"and", "as", "assert", "async", "await", "break", "class", "continue", "def", "del", "elif",
	"else", "except", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda",
	"nonlocal", "not", "or", "pass", "raise", "return", "try", "while", "with", "yield", "match",
	"case", "type",
	// Python builtins.
	"abs", "all", "any", "ascii", "bin", "bool", "breakpoint", "bytearray", "bytes", "callable",
	"chr", "classmethod", "compile", "complex", "delattr", "dict", "dir", "divmod", "enumerate",
	"eval", "exec", "filter", "float", "format", "frozenset", "getattr", "globals", "hasattr",
	"hash", "help", "hex", "id", "input", "int", "isinstance", "issubclass", "iter", "len", "list",
	"locals", "map", "max", "memoryview", "min", "next", "object", "oct", "open", "ord", "pow",
	"print", "property", "range", "repr", "reversed", "round", "set", "setattr", "slice", "sorted",
	"staticmethod", "str", "sum", "super", "tuple", "vars", "zip", "exit", "quit",
	// Globals of the Deno worker and the JavaScript language.
	"undefined", "console", "fetch", "crypto", "performance", "navigator",
	"location", "self", "window", "atob", "btoa", "close", "name", "escape", "unescape", "process",
	"require",
	// The helper that Python scripts call to read a failed call's kind and retry answer. A tool
	// of this name would hide it.
	"call_error_info",
	// TypeScript words that change how a declaration reads.
	"declare", "interface", "namespace", "abstract", "readonly", "keyof", "infer", "unknown",
	"never", "satisfies",
)

func toSet(words ...string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, w := range words {
		set[w] = true
	}
	return set
}

// isReserved reports whether name cannot be used as a function name as it is.
func isReserved(name string) bool {
	return shadowedNames[name] || runner.ValidateFunctionName(name) != nil
}

// sanitizeName lower-cases a tool name into [a-z0-9_]: a lower-to-upper boundary becomes an
// underscore ("listIssues" is "list_issues"), every other character outside the set becomes an
// underscore, runs of underscores collapse, edge underscores go, a leading digit gets an
// underscore in front, and the length is capped. An empty result becomes "tool".
func sanitizeName(tool string) string {
	var b strings.Builder
	prev := rune(0)
	for _, r := range tool {
		switch {
		case r >= 'A' && r <= 'Z':
			if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') {
				b.WriteByte('_')
			}
			b.WriteRune(r - 'A' + 'a')
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		prev = r
	}
	name := collapseUnderscores(b.String())
	name = strings.Trim(name, "_")
	if name == "" {
		name = "tool"
	}
	if name[0] >= '0' && name[0] <= '9' {
		name = "_" + name
	}
	return truncateName(name, MaxFunctionNameLen)
}

func collapseUnderscores(s string) string {
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	return s
}

// truncateName cuts name to maxLen bytes. It works on bytes because sanitized names are ASCII.
func truncateName(name string, maxLen int) string {
	if len(name) <= maxLen {
		return name
	}
	return strings.TrimRight(name[:maxLen], "_")
}

// nameSet holds the names given out so far. Every claim on one set uses the same separator and
// length limit.
type nameSet struct {
	// taken maps each name to the last suffix number tried for it as a base, so tools that share
	// a base do not retry the suffixes already taken.
	taken map[string]int
	// walked holds, for each numbering, the last number tried in it. Different long bases can be
	// cut to one stem and so share a numbering, and a range walked for one is taken for all.
	walked map[numbering]int
	// probes counts the suffixed names looked up, which is the cost of resolving collisions.
	probes int
}

// numbering is the run of suffixed names that have one stem, separator included, and one suffix
// length.
type numbering struct {
	stem      string
	suffixLen int
}

func newNameSet(size int) *nameSet {
	return &nameSet{taken: make(map[string]int, size), walked: map[numbering]int{}}
}

// claim returns base when it is free, otherwise base_2, base_3 and so on, and marks the result
// taken. The suffix always fits within maxLen bytes.
func (s *nameSet) claim(base, sep string, maxLen int) string {
	last, used := s.taken[base]
	if !used {
		s.taken[base] = 1
		return base
	}
	candidate := base
	for used {
		last++
		number := strconv.Itoa(last)
		suffixLen := len(sep) + len(number)
		run := numbering{stem: truncateName(base, maxLen-suffixLen) + sep, suffixLen: suffixLen}
		// Every number of this run up to done is taken: go on after it.
		if done := s.walked[run]; done >= last {
			last = done
			continue
		}
		s.walked[run] = last
		candidate = run.stem + number
		s.probes++
		_, used = s.taken[candidate]
	}
	s.taken[base] = last
	s.taken[candidate] = 1
	return candidate
}

// pascalCase turns a function name into a type-name stem: "list_issues" is "ListIssues". A
// stem that would start with a digit or be empty gets a "T" in front.
func pascalCase(name string) string {
	var b strings.Builder
	for _, seg := range strings.Split(name, "_") {
		if seg == "" {
			continue
		}
		b.WriteString(strings.ToUpper(seg[:1]))
		b.WriteString(seg[1:])
	}
	stem := b.String()
	if stem == "" || (stem[0] >= '0' && stem[0] <= '9') {
		stem = "T" + stem
	}
	return stem
}
