// Package secret holds a value that must never reach a log line, an error message or terminal
// output by accident.
package secret

import "log/slog"

// redacted is what every formatting path prints in place of the value.
const redacted = "[redacted]"

// Value is a secret string. Every formatting path (fmt verbs, slog, JSON and YAML encoding)
// prints "[redacted]"; the only way to read the text is Reveal, which makes each use visible
// in review.
type Value struct {
	text string
}

// New wraps text as a secret.
func New(text string) Value { return Value{text: text} }

// Reveal returns the secret text. Call it only where the value is sent to the system it
// authenticates against.
func (v Value) Reveal() string { return v.text }

// IsEmpty reports whether the value holds no text.
func (v Value) IsEmpty() bool { return v.text == "" }

// String implements fmt.Stringer.
func (Value) String() string { return redacted }

// GoString implements fmt.GoStringer, which %#v uses.
func (Value) GoString() string { return redacted }

// LogValue implements slog.LogValuer.
func (Value) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText implements encoding.TextMarshaler, which encoding/json uses.
func (Value) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// MarshalYAML implements the YAML marshaler interface.
func (Value) MarshalYAML() (any, error) { return redacted, nil }
