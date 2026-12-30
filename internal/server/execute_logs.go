package server

import (
	"bytes"
	"encoding/json"
)

// dropLoggedResult removes copies of the result's JSON and of the unquoted text printed for a
// string. Compact only whitespace so differences in the logged JSON stay visible.
func dropLoggedResult(logs []string, result json.RawMessage) []string {
	if len(logs) == 0 {
		return logs
	}
	var compacted bytes.Buffer
	if json.Compact(&compacted, result) != nil || compacted.String() == "null" {
		return logs
	}
	encoded := compacted.String()
	var plain string
	// Require a round trip before comparing plain text: decoding can replace malformed Unicode.
	matchPlain := encoded[0] == '"' && json.Unmarshal(result, &plain) == nil && compactJSON(plain) == encoded
	kept := make([]string, 0, len(logs))
	for _, line := range logs {
		if line == encoded || (matchPlain && line == plain) {
			continue
		}
		compacted.Reset()
		if json.Compact(&compacted, []byte(line)) == nil && compacted.String() == encoded {
			continue
		}
		kept = append(kept, line)
	}
	return kept
}
