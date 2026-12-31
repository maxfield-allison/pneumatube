// Package terminal escapes characters that can change how a terminal shows the text written
// by command-line tools.
package terminal

import (
	"bytes"
	"io"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Writer escapes control characters, text-direction controls, line and paragraph separators
// and bytes that are not valid UTF-8. It uses JSON escapes so the same writer can handle
// plain text and JSON without changing values read by a JSON decoder.
//
// A character split between two calls to Write is held until it is complete, so call Flush
// after the last Write. A Writer is safe for concurrent use and must not be copied.
type Writer struct {
	Destination io.Writer

	mu      sync.Mutex
	pending []byte // the start of a character that the last Write did not finish
}

// Write reports len(p) on success, including any bytes held for the next call. For unescaped
// input with nothing held, it returns the destination's byte count and error. Otherwise a failed
// write reports zero and keeps only what earlier calls left held.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pending) == 0 && utf8.Valid(p) && bytes.IndexFunc(p, needsEscape) < 0 {
		return w.Destination.Write(p)
	}
	input := p
	if len(w.pending) > 0 {
		input = append(append([]byte(nil), w.pending...), p...)
	}
	escaped := make([]byte, 0, len(input))
	for len(input) > 0 && utf8.FullRune(input) {
		r, width := utf8.DecodeRune(input)
		switch {
		case r == utf8.RuneError && width == 1:
			escaped = appendEscape(escaped, utf8.RuneError)
		case needsEscape(r):
			escaped = appendEscape(escaped, r)
		default:
			escaped = append(escaped, input[:width]...)
		}
		input = input[width:]
	}
	if err := w.send(escaped); err != nil {
		return 0, err
	}
	w.pending = append([]byte(nil), input...)
	return len(p), nil
}

// Flush writes an escape for each byte of a character that was never completed.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var escaped []byte
	for range w.pending {
		escaped = appendEscape(escaped, utf8.RuneError)
	}
	if err := w.send(escaped); err != nil {
		return err
	}
	w.pending = nil
	return nil
}

func (w *Writer) send(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	n, err := w.Destination.Write(p)
	if err != nil {
		return err
	}
	if n != len(p) {
		return io.ErrShortWrite
	}
	return nil
}

// appendEscape appends the JSON escape of a character in the Basic Multilingual Plane.
func appendEscape(dst []byte, r rune) []byte {
	const digits = "0123456789abcdef"
	return append(dst, '\\', 'u', digits[r>>12&0xf], digits[r>>8&0xf], digits[r>>4&0xf], digits[r&0xf])
}

// needsEscape leaves other format characters alone: joined emoji need U+200D.
func needsEscape(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return unicode.In(r, unicode.Cc, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
}
