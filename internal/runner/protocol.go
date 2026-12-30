package runner

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
)

// Frame types the runner sends on stdout.
const (
	frameReady = "ready"
	frameLog   = "log"
	frameCall  = "call"
	frameDone  = "done"
	frameError = "error"
)

const (
	nonceBytes     = 32
	readBufferSize = 64 << 10
	// jsonEscapeFactor is the worst-case growth of a string when JSON-escaped (\u00XX per byte).
	jsonEscapeFactor = 6
	frameSlackBytes  = 4096
)

// initFrame is the one line the supervisor sends on the runner's stdin before anything else.
type initFrame struct {
	Nonce     string     `json:"nonce"`
	Language  Language   `json:"language"`
	Code      string     `json:"code"`
	Functions []string   `json:"functions"`
	Limits    initLimits `json:"limits"`
}

// initLimits are the limits a runner program needs to know. The supervisor enforces every one
// again; the program applies them so that it can stop early and so that its own second layer
// (Monty's limits) sits behind the supervisor's. The Deno runner ignores the last two.
type initLimits struct {
	WallMS         int64 `json:"wallMs"`
	MaxResultChars int   `json:"maxResultChars"`
	MaxLogChars    int   `json:"maxLogChars"`
	MaxArgsChars   int   `json:"maxArgsChars"`
	MaxHeapMiB     int   `json:"maxHeapMiB"`
	MaxCalls       int   `json:"maxCalls"`
}

// retFrame carries one call result back to the runner on stdin. Kind, Retry and RetryAfterMS are
// set only on a failed call that has guidance. If the fields are absent or ignored, the script
// sees only the message.
type retFrame struct {
	Type         string          `json:"t"`
	ID           int             `json:"id"`
	OK           bool            `json:"ok"`
	Value        json.RawMessage `json:"value,omitempty"`
	Error        string          `json:"error,omitempty"`
	Kind         guidance.Kind   `json:"kind,omitempty"`
	Retry        guidance.Retry  `json:"retry,omitempty"`
	RetryAfterMS int64           `json:"retryAfterMs,omitempty"`
}

// frame is one line from the runner's stdout. Only the fields of its type are meaningful, and
// every field of a call, done or error frame came from the untrusted script.
type frame struct {
	Nonce   string `json:"n"`
	Type    string `json:"t"`
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Big     bool   `json:"big"`
	Args    string `json:"args"`
	Text    string `json:"x"`
	Cut     bool   `json:"cut"`
	Result  string `json:"result"`
	Line    int    `json:"line"`
	ErrType string `json:"etype"`
	Message string `json:"message"`
}

// newNonce returns a fresh random nonce for one execution.
func newNonce() (string, error) {
	buf := make([]byte, nonceBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating the execution nonce: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// frameReader turns the runner's stdout into authenticated frames. The script can write to the
// same stream, so a line counts only if it is a JSON object whose nonce matches; every other
// line, including an over-long one, is counted in ignored and dropped.
type frameReader struct {
	r       *bufio.Reader
	nonce   []byte
	maxLine int
	ignored *atomic.Int64
	guest   *guestFrameState
}

func newFrameReader(r io.Reader, nonce string, maxLine int, ignored *atomic.Int64) *frameReader {
	return &frameReader{r: bufio.NewReaderSize(r, readBufferSize), nonce: []byte(nonce), maxLine: maxLine, ignored: ignored}
}

// next returns the next authenticated frame, or io.EOF when the stream ends.
func (fr *frameReader) next() (frame, error) {
	for {
		line, err := fr.readLine()
		if err != nil {
			return frame{}, err
		}
		if fr.guest != nil {
			return fr.guest.decode(line, string(fr.nonce))
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue // the runner starts every frame with a newline; blank lines are not output
		}
		var f frame
		if json.Unmarshal(line, &f) != nil || subtle.ConstantTimeCompare([]byte(f.Nonce), fr.nonce) != 1 {
			fr.ignored.Add(1)
			continue
		}
		return f, nil
	}
}

// readLine returns one line without its newline. A line longer than maxLine is consumed and
// reported as an empty slice after being counted, so the caller sees it as nothing to parse.
func (fr *frameReader) readLine() ([]byte, error) {
	var line []byte
	tooLong := false
	for {
		chunk, err := fr.r.ReadSlice('\n')
		if !tooLong {
			line = append(line, chunk...)
			tooLong = len(line) > fr.maxLine
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if tooLong {
				line = nil // keep consuming to the end of the line without holding it
			}
			continue
		}
		if tooLong {
			if fr.guest != nil {
				return nil, errors.New("oversized CPython guest frame")
			}
			fr.ignored.Add(1)
			line = nil
		}
		if err != nil && len(line) == 0 {
			return nil, err
		}
		if fr.guest != nil && err != nil {
			return nil, err
		}
		return bytes.TrimRight(line, "\r\n"), nil
	}
}
