package runner

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

const fuzzNonce = "fuzz-nonce"

// FuzzFrameReader feeds arbitrary bytes to the reader of a runner's stdout. A frame comes from
// an untrusted script, so the reader must end on any input, never panic, return only frames that
// carry the nonce, and hold no frame whose text is longer than the line bound.
func FuzzFrameReader(f *testing.F) {
	for _, seed := range frameReaderSeeds() {
		f.Add([]byte(seed), uint8(0))
		f.Add([]byte(seed), uint8(1))
	}
	f.Fuzz(func(t *testing.T, data []byte, mode uint8) {
		const maxLine = 256
		var ignored atomic.Int64
		fr := newFrameReader(bytes.NewReader(data), fuzzNonce, maxLine, &ignored)
		if mode%2 == 1 {
			fr.guest = &guestFrameState{maxFrames: 8}
		}
		// Every call consumes at least one byte or ends the stream, so len(data)+1 calls suffice.
		for range len(data) + 1 {
			got, err := fr.next()
			if err != nil {
				return
			}
			if got.Nonce != fuzzNonce {
				t.Fatalf("frame with nonce %q was accepted", got.Nonce)
			}
			if n := len(got.Name) + len(got.Args) + len(got.Text) + len(got.Result) + len(got.ErrType) + len(got.Message); n > maxLine {
				t.Fatalf("frame holds %d bytes of text from a line bounded at %d", n, maxLine)
			}
		}
		t.Fatalf("reader returned frames beyond the %d bytes it was given", len(data))
	})
}

// FuzzReadLine checks the line bound directly: no returned line is longer than the bound, and
// the reader reaches the end of any stream.
func FuzzReadLine(f *testing.F) {
	for _, seed := range frameReaderSeeds() {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		const maxLine = 100
		var ignored atomic.Int64
		fr := newFrameReader(bytes.NewReader(data), fuzzNonce, maxLine, &ignored)
		for range len(data) + 1 {
			line, err := fr.readLine()
			if err != nil {
				return
			}
			if len(line) > maxLine {
				t.Fatalf("returned a line of %d bytes; the bound is %d", len(line), maxLine)
			}
		}
		t.Fatalf("reader returned lines beyond the %d bytes it was given", len(data))
	})
}

func frameReaderSeeds() []string {
	valid := `{"n":"` + fuzzNonce + `","t":"`
	return []string{
		valid + `ready"}` + "\n",
		valid + `log","x":"hello"}` + "\n",
		valid + `call","id":1,"name":"get_count","big":false,"args":"{}"}` + "\n",
		valid + `done","cut":false,"result":"{\"n\":42}"}` + "\n",
		valid + `error","etype":"TypeError","message":"bad shape","line":2}` + "\n",
		`{"t":"ready"}` + "\n" + valid + `log","x":"after"}`, // no trailing newline
		"\n\r\n\r\r\n",
		"not json\n" + valid + `log","x":"a"}` + "\r\n",
		strings.Repeat("x", 1<<16),                              // one line past the bound, no newline
		strings.Repeat("{", 1<<12) + "\n",                       // deep nesting
		strings.Repeat("[", 1<<12) + "\n",                       // deep nesting
		valid + `log","x":"` + "\x00\x00\xff\xfe" + `"}` + "\n", // NUL bytes and invalid UTF-8
		valid + `log","n":"other","x":"dup"}` + "\n",            // duplicate key
		`{"n":"` + fuzzNonce + `","t":"call","id":99999999999999999999,"name":1}` + "\n",
		`{"t":"ready"}` + "\n" + `{"t":"call","id":1,"name":"a","args":"{}","big":false}` + "\n",
		`{"t":"error","etype":"E","message":"m","line":-1}` + "\n",
	}
}

// endlessLine is a stream of one byte value with no newline, as a script that never ends its line
// would write. It stops after limit bytes.
type endlessLine struct{ left int }

func (e *endlessLine) Read(p []byte) (int, error) {
	if e.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), e.left)
	for i := range p[:n] {
		p[i] = 'x'
	}
	e.left -= n
	return n, nil
}

func TestFrameReaderHoldsNoMoreThanItsBoundForAnEndlessLine(t *testing.T) {
	const (
		streamBytes = 256 << 20
		maxLine     = 1 << 20
		allocBudget = 16 << 20
	)
	var ignored atomic.Int64
	fr := newFrameReader(&endlessLine{left: streamBytes}, fuzzNonce, maxLine, &ignored)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	_, err := fr.next()

	runtime.ReadMemStats(&after)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("next error = %v, want io.EOF after the line was dropped", err)
	}
	if ignored.Load() != 1 {
		t.Errorf("ignored = %d, want 1 for the over-long line", ignored.Load())
	}
	if grown := after.TotalAlloc - before.TotalAlloc; grown > allocBudget {
		t.Errorf("reading a %d byte line allocated %d bytes; the bound is %d", streamBytes, grown, maxLine)
	}
}
