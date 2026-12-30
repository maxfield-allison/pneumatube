// Package recording stores the completed tool exchanges of one script run.
package recording

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	maxBytes     = 8 << 20
	maxCalls     = 1000
	maxFunctions = 5000
	maxError     = 2000
)

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Trace is the version 1 record-and-replay format.
type Trace struct {
	Version      int             `json:"version"`
	Language     runner.Language `json:"language"`
	SourceSHA256 string          `json:"source_sha256"`
	Functions    []string        `json:"functions"`
	Calls        []Call          `json:"calls"`
}

// Call records one exchange. Exactly one of Result and Error is present.
type Call struct {
	Function  string          `json:"function"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     json.RawMessage `json:"error,omitempty"`
	errorText string
}

// Load reads and validates a complete version 1 trace from a regular file.
func Load(path string) (*Trace, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, fmt.Errorf("recording must be a regular file no larger than %d bytes", maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	return parse(body)
}

// parse validates the bytes of one version 1 trace.
func parse(body []byte) (*Trace, error) {
	if len(body) > maxBytes {
		return nil, fmt.Errorf("recording exceeds %d bytes", maxBytes)
	}
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("recording must be UTF-8 JSON")
	}
	var trace Trace
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&trace); err != nil {
		return nil, fmt.Errorf("invalid recording: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected one recording object")
	}
	if err := trace.validate(); err != nil {
		return nil, err
	}
	return &trace, nil
}

func (t *Trace) validate() error {
	if t.Version != 1 {
		return fmt.Errorf("unsupported recording version %d", t.Version)
	}
	if _, ok := runner.EngineFor(t.Language); !ok || !sha256Pattern.MatchString(t.SourceSHA256) {
		return fmt.Errorf("recording needs a supported language and source SHA-256")
	}
	if t.Functions == nil || t.Calls == nil || len(t.Functions) > maxFunctions || len(t.Calls) > maxCalls {
		return fmt.Errorf("recording needs arrays with at most %d functions and %d calls", maxFunctions, maxCalls)
	}
	names := make(map[string]bool, len(t.Functions))
	for _, name := range t.Functions {
		if runner.ValidateFunctionName(name) != nil || names[name] {
			return fmt.Errorf("invalid or repeated recording function %q", name)
		}
		names[name] = true
	}
	for i := range t.Calls {
		call := &t.Calls[i]
		if !names[call.Function] || (call.Result == nil) == (call.Error == nil) {
			return fmt.Errorf("recording call %d needs a known function and one outcome", i+1)
		}
		if call.Error != nil &&
			(call.Error[0] != '"' || json.Unmarshal(call.Error, &call.errorText) != nil || len(call.errorText) > maxError) {
			return fmt.Errorf("recording call %d has an invalid error message", i+1)
		}
		if len(call.Result) > runner.MaxCallResultBytes || (call.Result != nil && !json.Valid(call.Result)) {
			return fmt.Errorf("recording call %d has an invalid or oversized result", i+1)
		}
		args, err := canonicalArguments(call.Arguments)
		if err != nil {
			return fmt.Errorf("recording call %d: %w", i+1, err)
		}
		call.Arguments = args
	}
	return nil
}

func canonicalArguments(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > runner.MaxCallArgsBytes || !json.Valid(raw) {
		return nil, fmt.Errorf("invalid or oversized JSON arguments")
	}
	if !utf8.Valid(raw) || !pairedSurrogates(raw) {
		return nil, fmt.Errorf("argument strings must encode Unicode scalar values")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var args map[string]any
	if err := dec.Decode(&args); err != nil || args == nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	data, err := encodeJSON(args)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	if len(data) > runner.MaxCallArgsBytes {
		return nil, fmt.Errorf("normalized JSON arguments exceed the call limit")
	}
	return data, nil
}

// pairedSurrogates scans valid JSON before Go's decoder can replace a lone
// surrogate escape with U+FFFD. It skips escaped backslashes and accepts
// supplementary characters encoded as a high/low pair.
func pairedSurrogates(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		unit, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		switch {
		case unit >= 0xdc00 && unit <= 0xdfff:
			return false
		case unit >= 0xd800 && unit <= 0xdbff:
			if len(raw) <= i+6 || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, _ := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func encodeJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
