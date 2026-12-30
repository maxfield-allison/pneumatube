package terminal

import (
	"io"
	"strings"
	"testing"
)

func TestWriterEscapesControlsAndPreservesPlainText(t *testing.T) {
	var output strings.Builder
	writer := Writer{Destination: &output}
	input := "café\t雪\n\x00\r\x1b\x1f\x7f\u0080\u009f literal \\u001b"
	want := "café\t雪\n" + `\u0000\u000d\u001b\u001f\u007f\u0080\u009f literal \u001b`

	n, err := io.WriteString(writer, input)

	if err != nil || n != len(input) || output.String() != want {
		t.Errorf("write = %d, %v and output = %q; want %d bytes and %q", n, err, output.String(), len(input), want)
	}
}
