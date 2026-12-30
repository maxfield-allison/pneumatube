// Package terminal escapes control characters in text written by command-line tools.
package terminal

import (
	"bytes"
	"io"
	"unicode"
	"unicode/utf8"
)

// Writer escapes controls in formatted UTF-8 output. It uses JSON escapes so the same
// writer can handle plain text and JSON without changing values read by a JSON decoder.
type Writer struct{ Destination io.Writer }

func (w Writer) Write(p []byte) (int, error) {
	first := bytes.IndexFunc(p, escapeControl)
	if first < 0 {
		return w.Destination.Write(p)
	}
	const digits = "0123456789abcdef"
	escaped := append(make([]byte, 0, len(p)), p[:first]...)
	for tail := p[first:]; len(tail) > 0; {
		r, width := utf8.DecodeRune(tail)
		if escapeControl(r) {
			escaped = append(escaped, '\\', 'u', '0', '0', digits[r>>4], digits[r&0xf])
		} else {
			escaped = append(escaped, tail[:width]...)
		}
		tail = tail[width:]
	}
	n, err := w.Destination.Write(escaped)
	if err != nil {
		return 0, err
	}
	if n != len(escaped) {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

func escapeControl(r rune) bool {
	return unicode.IsControl(r) && r != '\n' && r != '\t'
}
