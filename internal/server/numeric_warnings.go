package server

import (
	"bytes"
	"encoding/json"
	"math"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
)

const (
	maxSafeInteger       = 1<<53 - 1
	unsafeIntegerWarning = "the result contains a whole number outside the JavaScript safe integer range (−9007199254740991 to 9007199254740991). It may already be rounded. Keep large IDs as strings at their source."
)

// hasUnsafeInteger inspects the runner's serialized result for numbers JavaScript cannot
// safely distinguish from adjacent integers. The original number may already have rounded.
func hasUnsafeInteger(lang catalogue.Language, value json.RawMessage) bool {
	if lang != catalogue.TypeScript && lang != catalogue.JavaScript {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if err != nil {
			// EOF ends the scan. A malformed value is handled by the result protocol.
			return false
		}
		number, ok := token.(json.Number)
		if !ok {
			continue
		}
		n, err := number.Float64()
		if err == nil && math.Abs(n) > maxSafeInteger && math.Trunc(n) == n {
			return true
		}
	}
}
