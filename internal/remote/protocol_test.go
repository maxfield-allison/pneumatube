package remote

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestLineReaderSplitsFramesAndTrimsTheNewline(t *testing.T) {
	t.Parallel()
	lr := newLineReader(strings.NewReader("{\"a\":1}\n{\"b\":2}\r\n"), 100)

	first, err1 := lr.next()
	second, err2 := lr.next()
	_, err3 := lr.next()

	if err1 != nil || err2 != nil || string(first) != `{"a":1}` || string(second) != `{"b":2}` {
		t.Fatalf("got %q (%v) and %q (%v), want the two frames", first, err1, second, err2)
	}
	if !errors.Is(err3, io.EOF) {
		t.Fatalf("third read error = %v, want io.EOF", err3)
	}
}

func TestLineReaderRefusesALineOverTheBound(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		max   int
		want  error
	}{
		{"one byte over the bound", strings.Repeat("x", 11) + "\n", 10, errFrameTooLarge},
		{"far over the bound, longer than the read buffer", strings.Repeat("x", 3*lineBufferBytes) + "\n", 100, errFrameTooLarge},
		{"over the bound with no newline yet", strings.Repeat("x", 3*lineBufferBytes), 100, errFrameTooLarge},
		{"cut off before the newline", `{"a":`, 100, io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lr := newLineReader(strings.NewReader(tt.input), tt.max)

			_, err := lr.next()

			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestLineReaderAcceptsALineAtTheBound(t *testing.T) {
	t.Parallel()
	lr := newLineReader(strings.NewReader(strings.Repeat("x", 10)+"\n"), 10)

	line, err := lr.next()

	if err != nil || len(line) != 10 {
		t.Fatalf("got %d bytes and %v, want 10 bytes and no error", len(line), err)
	}
}
