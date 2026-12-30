package server

import (
	"fmt"
	"strings"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
)

const (
	maxNextSteps   = 2
	maxIDHintBytes = 240
)

func nextStepHints(reply ExecuteReply, rows []callRow, visible *catalogue.Catalogue, lang catalogue.Language) string {
	if !reply.OK || reply.ResultTruncated || reply.CallsOmitted > 0 || len(rows) == 0 {
		return ""
	}
	called := make(map[string]bool, len(rows))
	var observed []catalogue.IDValue
	for _, row := range rows {
		called[row.summary.Name] = true
		if row.entry != nil {
			observed = append(observed, row.entry.resultIDs...)
		}
	}
	var hints []string
	size := 0
	for _, id := range catalogue.IDsInResult(reply.Result, observed) {
		call, fn := visible.FindIDLookup(id, lang, called)
		if call == "" {
			continue
		}
		note := fmt.Sprintf("%s %s can be looked up with %s", id.Field, id.Literal, call)
		if fields := fn.LookupResultFields(); len(fields) > 0 {
			withFields := note + ", which returns " + strings.Join(fields, ", ")
			if size+len(withFields)+1 <= maxIDHintBytes {
				note = withFields
			}
		}
		if size+len(note)+1 > maxIDHintBytes {
			continue
		}
		hints = append(hints, note+".")
		size += len(note) + 2 // Sentence terminator and separator.
		if len(hints) == maxNextSteps {
			break
		}
	}
	return strings.Join(hints, " ")
}
