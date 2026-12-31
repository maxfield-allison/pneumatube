package terminal

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestWriterEscapesControlsAndPreservesPlainText(t *testing.T) {
	var output strings.Builder
	writer := &Writer{Destination: &output}
	input := "café\t雪\n\x00\r\x1b\x1f\x7f\u0080\u009f literal \\u001b"
	want := "café\t雪\n" + `\u0000\u000d\u001b\u001f\u007f\u0080\u009f literal \u001b`

	n, err := io.WriteString(writer, input)

	if err != nil || n != len(input) || output.String() != want {
		t.Errorf("write = %d, %v and output = %q; want %d bytes and %q", n, err, output.String(), len(input), want)
	}
}

func TestWriterEscapesDirectionControlsSeparatorsAndInvalidBytes(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{name: "Arabic letter mark", input: "a\u061cb", want: `a\u061cb`},
		{name: "directional marks", input: "\u200e\u200f", want: `\u200e\u200f`},
		{name: "embeddings and overrides", input: "\u202a\u202b\u202c\u202d\u202e", want: `\u202a\u202b\u202c\u202d\u202e`},
		{name: "isolates", input: "\u2066\u2067\u2068\u2069", want: `\u2066\u2067\u2068\u2069`},
		{name: "line and paragraph separators", input: "\u2028\u2029", want: `\u2028\u2029`},
		{name: "lone continuation byte", input: "a\x9bb", want: `a\ufffdb`},
		{name: "bytes that are never valid", input: "\xff\xfe", want: `\ufffd\ufffd`},
		{name: "overlong and surrogate forms", input: "\xc0\xaf\xed\xa0\x80", want: `\ufffd\ufffd\ufffd\ufffd\ufffd`},
		{name: "sequence cut off by other text", input: "\xe2\x80z", want: `\ufffd\ufffdz`},
		{
			name:  "other text",
			input: "\u05e9\u05dc\u05d5\u05dd \u0645\u0631\u062d\u0628\u0627 e\u0301 \U0001f469\u200d\U0001f4bb \ufffd",
			want:  "\u05e9\u05dc\u05d5\u05dd \u0645\u0631\u062d\u0628\u0627 e\u0301 \U0001f469\u200d\U0001f4bb \ufffd",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output strings.Builder
			writer := &Writer{Destination: &output}

			n, err := io.WriteString(writer, tt.input)

			if err != nil || n != len(tt.input) || output.String() != tt.want {
				t.Errorf("write = %d, %v and output = %q; want %d bytes and %q", n, err, output.String(), len(tt.input), tt.want)
			}
		})
	}
}

func TestWriterJoinsCharactersSplitAcrossWrites(t *testing.T) {
	var output strings.Builder
	writer := &Writer{Destination: &output}
	input := "\u96ea \U0001f469\u200d\U0001f4bb \u202e"

	for i := range len(input) {
		if n, err := writer.Write([]byte{input[i]}); n != 1 || err != nil {
			t.Fatalf("write of byte %d = %d, %v; want 1 byte", i, n, err)
		}
	}

	if want := "\u96ea \U0001f469\u200d\U0001f4bb " + `\u202e`; output.String() != want {
		t.Errorf("output = %q, want %q", output.String(), want)
	}
}

func TestWriterFlushShowsAnUnfinishedCharacter(t *testing.T) {
	var output strings.Builder
	writer := &Writer{Destination: &output}
	if n, err := io.WriteString(writer, "a\xf0\x9f"); n != 3 || err != nil {
		t.Fatalf("write = %d, %v; want 3 bytes", n, err)
	}

	err := writer.Flush()

	if want := `a\ufffd\ufffd`; err != nil || output.String() != want {
		t.Errorf("flush = %v and output = %q; want %q", err, output.String(), want)
	}
}

type failingDestination struct{ err error }

func (f failingDestination) Write(p []byte) (int, error) { return len(p) / 2, f.err }

func TestWriterReportsNoBytesWhenTheDestinationFails(t *testing.T) {
	refused := errors.New("refused")
	for name, tt := range map[string]struct{ fail, want error }{
		"error":       {fail: refused, want: refused},
		"short write": {want: io.ErrShortWrite},
	} {
		t.Run(name, func(t *testing.T) {
			writer := &Writer{Destination: failingDestination{err: tt.fail}}

			n, err := io.WriteString(writer, "a\x00b")

			if n != 0 || !errors.Is(err, tt.want) {
				t.Errorf("write = %d, %v; want 0 and %v", n, err, tt.want)
			}
		})
	}
}
