package catalogue

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Limits on what search and describe return, so that no call can hand a model the whole catalogue.
const (
	// DefaultSearchLimit is how many signatures search returns when the caller names no limit.
	DefaultSearchLimit = 10
	// MaxSearchLimit is the most signatures search returns, whatever limit is asked for.
	MaxSearchLimit = 25
	// MaxDescribeNames is the most functions one describe call expands; later names are ignored.
	MaxDescribeNames = 10
	// MaxSearchTerms is the most distinct words of a query that are used.
	MaxSearchTerms = 10
	// maxSuggestions is how many close names an unknown name gets.
	maxSuggestions = 3
	// maxRequestedNameRunes bounds a requested name echoed back or compared.
	maxRequestedNameRunes = 80
)

// SearchHit is one function found by Search.
type SearchHit struct {
	Function  string
	Signature string
	// Score is the match strength in hundredths of a point; see rank.go for how it is made. A
	// browse (empty query) gives every function the same score.
	Score int
}

// SearchResult is the answer to one search, in the order a model sees it.
type SearchResult struct {
	Query    string
	Language Language
	Hits     []SearchHit
	// Total is how many functions matched strongly enough to be listed, before the limit applied.
	Total int
	// Weak is how many more matched but scored under a fraction of the best hit (see
	// WeakTailFraction) and were left out.
	Weak int
	// Limit is the limit actually used; LimitCapped is true when the caller asked for more than
	// MaxSearchLimit.
	Limit       int
	LimitCapped bool
	// Size is the number of functions in the catalogue.
	Size int
	// Lookups are lines naming functions that turn an id in a hit's result into details; see
	// lookup.go.
	Lookups []string
	// Connecting holds additional compact signatures in route order.
	Connecting []SearchHit
	// Order lists the calls in the route, including any search hits it uses.
	Order []string
}

// Search ranks functions by keyword match (see rank.go) and returns at most limit signatures. A
// limit of zero or less means DefaultSearchLimit; a limit above MaxSearchLimit is lowered to it.
// Matches that score under WeakTailFraction of the best hit are left out and counted in Weak. An
// empty query lists the first functions alphabetically.
func (c *Catalogue) Search(query string, limit int, lang Language) SearchResult {
	res := SearchResult{Query: query, Language: lang, Size: len(c.functions)}
	res.Limit, res.LimitCapped = effectiveLimit(limit)

	ranked, weak := c.rank(query)
	res.Total, res.Weak = len(ranked), len(weak)
	if len(ranked) > res.Limit {
		ranked = ranked[:res.Limit]
	}
	for _, hit := range ranked {
		f, _ := c.Lookup(hit.Function)
		hit.Signature = f.Signature(lang)
		res.Hits = append(res.Hits, hit)
	}
	c.addSearchRoutes(&res)
	shown := res.Hits
	if len(res.Connecting) > 0 {
		shown = append(slices.Clone(res.Hits), res.Connecting...)
		for _, connector := range res.Connecting {
			if slices.Contains(weak, connector.Function) {
				res.Weak--
			}
		}
	}
	res.Lookups = c.lookupHints(shown, lang)
	return res
}

func effectiveLimit(limit int) (n int, capped bool) {
	switch {
	case limit <= 0:
		return DefaultSearchLimit, false
	case limit > MaxSearchLimit:
		return MaxSearchLimit, true
	}
	return limit, false
}

// Text writes the result the way a model reads it: one signature per line, then a line that says
// whether anything was left out or nothing matched.
func (r SearchResult) Text() string {
	var b strings.Builder
	for _, hit := range r.Hits {
		b.WriteString(hit.Signature + "\n")
	}
	if len(r.Connecting) > 0 {
		b.WriteString("Connecting functions:\n")
		for _, hit := range r.Connecting {
			b.WriteString(hit.Signature + "\n")
		}
		b.WriteString("Order: " + strings.Join(r.Order, " > ") + "\n")
	}
	for _, line := range r.Lookups {
		b.WriteString(line + "\n")
	}
	switch {
	case r.Total == 0 && r.Weak == 0 && strings.TrimSpace(r.Query) == "":
		b.WriteString("The catalogue has no functions.\n")
	case r.Total == 0 && r.Weak == 0:
		fmt.Fprintf(&b, "No function matches %s. The catalogue has %d functions; try other words from the name or purpose of the tool.\n",
			jsonString(truncateRunes(flatten(r.Query, maxRequestedNameRunes), maxRequestedNameRunes)), r.Size)
	case r.Total > len(r.Hits) && strings.TrimSpace(r.Query) == "":
		fmt.Fprintf(&b, "Showing %d of %d functions in name order. Search with keywords to narrow them.\n", len(r.Hits), r.Total)
	case r.Total > len(r.Hits):
		fmt.Fprintf(&b, "Showing %d of %d matches. Narrow the query%s.%s\n", len(r.Hits), r.Total, r.limitAdvice(), r.weakNote())
	case r.Weak > 0:
		b.WriteString(strings.TrimPrefix(r.weakNote(), " ") + "\n")
	}
	if r.LimitCapped {
		fmt.Fprintf(&b, "The limit was lowered to the maximum of %d.\n", MaxSearchLimit)
	}
	return b.String()
}

// weakNote says that weaker matches were left out, with a leading space, or is empty.
func (r SearchResult) weakNote() string {
	switch r.Weak {
	case 0:
		return ""
	case 1:
		return " 1 weaker match was left out; search with other words if none of these fit."
	}
	return fmt.Sprintf(" %d weaker matches were left out; search with other words if none of these fit.", r.Weak)
}

func (r SearchResult) limitAdvice() string {
	if r.Limit < MaxSearchLimit {
		return fmt.Sprintf(", or raise limit (at most %d)", MaxSearchLimit)
	}
	return ""
}

// DescribeEntry is the answer for one requested name.
type DescribeEntry struct {
	// Requested is the name as asked, cut to a printable length.
	Requested string
	// Function is nil when the name is unknown.
	Function *Function
	// Suggestions lists close names for an unknown one.
	Suggestions []string
}

// DescribeResult is the answer to one describe call.
type DescribeResult struct {
	Language Language
	// Format is how much of each function Text writes; the zero value means FormatFull.
	Format  StubFormat
	Entries []DescribeEntry
	// Ignored is the number of requested names past MaxDescribeNames.
	Ignored int
}

// Describe returns the full stub for each named function, in the order asked, with repeated names
// removed. A name that is not a function name is also tried as an upstream tool name. An unknown
// name gets close suggestions.
func (c *Catalogue) Describe(names []string, lang Language) DescribeResult {
	return c.DescribeIn(names, lang, FormatFull)
}

// DescribeIn is Describe with a choice of how much of each function Text writes.
func (c *Catalogue) DescribeIn(names []string, lang Language, format StubFormat) DescribeResult {
	res := DescribeResult{Language: lang, Format: format}
	seen := map[string]bool{}
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if len(res.Entries) >= MaxDescribeNames {
			res.Ignored++
			continue
		}
		entry := DescribeEntry{Requested: truncateRunes(flatten(cleanText(name), maxRequestedNameRunes), maxRequestedNameRunes)}
		if f, ok := c.resolve(name); ok {
			entry.Function = &f
		} else {
			entry.Suggestions = c.suggest(entry.Requested)
		}
		res.Entries = append(res.Entries, entry)
	}
	return res
}

// resolve finds a function by script name, then by original tool name, then by the name the
// tool name would be given.
func (c *Catalogue) resolve(name string) (Function, bool) {
	if f, ok := c.Lookup(name); ok {
		return f, true
	}
	for _, f := range c.functions {
		if f.Tool == name {
			return f, true
		}
	}
	return c.Lookup(sanitizeName(name))
}

// suggest returns up to maxSuggestions function names close to name: a small edit distance, or
// one name containing the other.
func (c *Catalogue) suggest(name string) []string {
	want := strings.ToLower(name)
	threshold := len([]rune(want)) / 3
	if threshold < 2 {
		threshold = 2
	}
	type candidate struct {
		name string
		dist int
	}
	var found []candidate
	for _, f := range c.functions {
		switch {
		case absInt(len(f.Name)-len(want)) <= threshold && editDistance(want, f.Name) <= threshold:
			found = append(found, candidate{f.Name, editDistance(want, f.Name)})
		case len(want) >= 3 && (strings.Contains(f.Name, want) || (len(f.Name) >= 3 && strings.Contains(want, f.Name))):
			found = append(found, candidate{f.Name, threshold + 1})
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].dist != found[j].dist {
			return found[i].dist < found[j].dist
		}
		return found[i].name < found[j].name
	})
	if len(found) > maxSuggestions {
		found = found[:maxSuggestions]
	}
	out := make([]string, len(found))
	for i, f := range found {
		out[i] = f.name
	}
	return out
}

// Text writes the stubs, then one comment line for each unknown name. The full format separates
// entries with a blank line; the compact format writes one line each and ends with a line that
// says how to get the full stubs.
func (r DescribeResult) Text() string {
	compact := r.Format == FormatCompact
	var parts []string
	if header := callHint(r.Language); len(r.Entries) > 0 {
		parts = append(parts, header)
	}
	comment := r.Language.commentPrefix()
	described := 0
	for _, e := range r.Entries {
		if e.Function != nil {
			described++
			parts = append(parts, strings.TrimRight(e.Function.StubIn(r.Language, r.Format), "\n"))
			continue
		}
		line := fmt.Sprintf("%s unknown function %s", comment, jsonString(e.Requested))
		if len(e.Suggestions) > 0 {
			line += "; did you mean " + strings.Join(e.Suggestions, ", ") + "?"
		} else {
			line += "; use search to find the right name"
		}
		parts = append(parts, line)
	}
	if r.Ignored > 0 {
		parts = append(parts, fmt.Sprintf("%s only the first %d names were described; ask for the rest in another call", comment, MaxDescribeNames))
	}
	if len(parts) == 0 {
		return comment + " no names were given; pass the function names from search\n"
	}
	if compact {
		if described > 0 {
			parts = append(parts, compactFooter(r.Language))
		}
		return strings.Join(parts, "\n") + "\n"
	}
	return strings.Join(parts, "\n\n") + "\n"
}

// callHint is the one-line reminder of the call convention that opens a describe reply.
func callHint(lang Language) string {
	if lang == Python {
		return "# Call these with keyword arguments, for example: await name(key=value)."
	}
	return "// Call these with await and one object argument, for example: await name({ key: value })."
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// editDistance is the Levenshtein distance between two strings, by bytes.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
