package catalogue

import (
	"fmt"
	"strings"
)

// StubFormat says how much of a function describe writes.
type StubFormat string

// The stub formats. The zero value, the empty string, is not a format: a caller that has no
// preference passes FormatFull.
const (
	// FormatFull writes the typed stub: argument and result types, descriptions and notes.
	FormatFull StubFormat = "full"
	// FormatCompact writes one line per function: the signature, the return shape and the first
	// sentence of the description. It is for models with a small context window.
	FormatCompact StubFormat = "compact"
)

// MaxReturnShapeRunes bounds the return shape in a compact line.
const MaxReturnShapeRunes = 120

// unknownShape is the compact return shape of a function nobody has described.
const unknownShape = "unknown"

// ParseStubFormat reads a format name, ignoring case and surrounding space.
func ParseStubFormat(s string) (StubFormat, error) {
	switch f := StubFormat(strings.ToLower(strings.TrimSpace(s))); f {
	case FormatFull, FormatCompact:
		return f, nil
	}
	return "", fmt.Errorf("unknown format %q: use full or compact", s)
}

// StubIn returns the stub for f in the language and format. Any format other than FormatCompact
// is the full stub, so Stub(lang) and StubIn(lang, FormatFull) are the same text.
func (f *Function) StubIn(lang Language, format StubFormat) string {
	if format == FormatCompact {
		return f.Compact(lang)
	}
	return f.Stub(lang)
}

// Compact returns the one-line form describe writes in the compact format:
//
//	name(arguments) -> return shape - first sentence of the description
//
// The arguments are as search prints them. The return shape is the output schema on one line, or
// the operator's hint, or "unknown". Nothing is expanded: no interfaces and no per-argument notes.
func (f *Function) Compact(lang Language) string {
	line := f.signatureCall(lang) + " -> " + f.returnShape(lang)
	if summary := summaryOf(f.Description); summary != "" {
		line += " - " + summary
	}
	return line
}

// returnShape writes what f returns on one line for the compact format.
func (f *Function) returnShape(lang Language) string {
	if shape, known := f.knownReturnShape(lang); known {
		return shape
	}
	return unknownShape
}

// knownReturnShape is the one-line return shape from the output schema or the operator's hint.
// known is false when neither says what f returns.
func (f *Function) knownReturnShape(lang Language) (shape string, known bool) {
	switch {
	case f.output != nil && lang == Python:
		shape = pyShapeDialect.typeOf(f.output, 0)
	case f.output != nil:
		shape = tsDialect.typeOf(f.output, 0)
	case f.Hint != nil && f.Hint.Returns != "":
		shape = f.Hint.shape()
	default:
		return "", false
	}
	return flatten(shape, MaxReturnShapeRunes), true
}

// compactFooter tells a model how to get more than the compact format shows.
func compactFooter(lang Language) string {
	return lang.commentPrefix() + ` Compact view. Ask describe for one name with format "full" for argument types and notes.`
}
