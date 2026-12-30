package preview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/maxfield-allison/pneumatube/internal/runner"
)

// Fixture provides fixed JSON read results and the names of functions that preview as writes.
type Fixture struct {
	reads  map[string]json.RawMessage
	writes []string
}

// ParseFixture accepts an object with exactly one reads object and one writes array.
// Read results are JSON values. Names must be valid and unique across both lists.
func ParseFixture(data []byte) (Fixture, error) {
	if len(data) > runner.MaxCallResultBytes {
		return Fixture{}, fmt.Errorf("fixture exceeds %d bytes", runner.MaxCallResultBytes)
	}
	if !utf8.Valid(data) {
		return Fixture{}, errors.New("fixture must be valid UTF-8 JSON")
	}
	fields, err := decodeObject(data)
	if err != nil {
		return Fixture{}, fmt.Errorf("invalid fixture: %w", err)
	}
	if len(fields) != 2 || fields["reads"] == nil || fields["writes"] == nil {
		return Fixture{}, errors.New("fixture must contain exactly reads and writes")
	}
	reads, err := decodeObject(fields["reads"])
	if err != nil {
		return Fixture{}, fmt.Errorf("invalid fixture reads: %w", err)
	}
	var writes []string
	if err := json.Unmarshal(fields["writes"], &writes); err != nil || writes == nil {
		return Fixture{}, errors.New("fixture writes must be an array of function names")
	}
	for name := range reads {
		if runner.ValidateFunctionName(name) != nil {
			return Fixture{}, errors.New("fixture contains an invalid read function name")
		}
	}
	slices.Sort(writes)
	for i, name := range writes {
		if runner.ValidateFunctionName(name) != nil {
			return Fixture{}, errors.New("fixture contains an invalid write function name")
		}
		if _, ok := reads[name]; ok || (i > 0 && writes[i-1] == name) {
			return Fixture{}, errors.New("fixture function names must be unique across reads and writes")
		}
	}
	return Fixture{reads: reads, writes: writes}, nil
}

func (f Fixture) hasTool(name string) bool {
	_, read := f.reads[name]
	_, write := slices.BinarySearch(f.writes, name)
	return read || write
}

// decodeObject rejects duplicates rather than allowing later values to replace earlier ones.
func decodeObject(data []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, errors.New("invalid JSON object key")
		}
		name, ok := token.(string)
		if !ok || fields[name] != nil {
			return nil, errors.New("expected unique JSON object keys")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, errors.New("invalid JSON object value")
		}
		fields[name] = value
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("invalid JSON object ending")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON object")
	}
	return fields, nil
}
