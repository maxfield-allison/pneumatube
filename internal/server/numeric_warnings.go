package server

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
)

const (
	maxSafeInteger = 1<<53 - 1
	unsafeRange    = "the result contains a whole number outside the JavaScript safe integer range (−9007199254740991 to 9007199254740991). "
	// A JavaScript script's number may have lost digits before it was returned.
	javaScriptIntegerWarning = unsafeRange + "It may already be rounded. Keep large IDs as strings at their source."
	// A Python result is exact, and only the reader of the reply can lose digits.
	pythonIntegerWarning = unsafeRange + "This reply holds the exact number, but a client written in JavaScript may round it when it reads the reply; return it as a string to keep it."
)

// unsafeIntegerWarning inspects the runner's serialized result for numbers JavaScript cannot
// safely distinguish from adjacent integers, and returns the warning for the script's language,
// or "" when there is none.
func unsafeIntegerWarning(lang catalogue.Language, value json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err != nil {
			// EOF ends the scan. A malformed value is handled by the result protocol.
			return ""
		}
		number, ok := token.(json.Number)
		if !ok {
			continue
		}
		// A number too large for a float64 reads as an infinity, with an error.
		n, err := number.Float64()
		switch {
		case math.Abs(n) <= maxSafeInteger:
		case lang == catalogue.Python:
			// A Python float is already the value a reader gets. Only an integer can change.
			if !strings.ContainsAny(number.String(), ".eE") {
				return pythonIntegerWarning
			}
		case err == nil && math.Trunc(n) == n:
			return javaScriptIntegerWarning
		}
	}
}
