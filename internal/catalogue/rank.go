package catalogue

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// How search ranks. Each query word is matched against each function, and the strength of the
// match depends on where it is found (a tier). A word that few functions match is worth more than
// one that many match, so a tier is multiplied by that word's rarity in the catalogue being
// searched. A function's score is the sum over the query's words. Words are compared by stem, so
// "machines" finds "machine".
const (
	tierNameWord = 10 // the word is one of the underscore-separated words of the function name
	tierNameSub  = 6  // the word is part of the function name
	tierToolSub  = 5  // the word is part of the original tool name
	tierDescWord = 2  // the word is a whole word of the description
	tierDescSub  = 1  // the word is part of the description

	// minSubstringRunes is the shortest word that may match inside a longer word; shorter words
	// match whole words only, so that "a" or "id" do not match everything.
	minSubstringRunes = 3

	// allWordsBoost multiplies the score of a function that matched every word of a query of two
	// or more words.
	allWordsBoost = 1.5

	// WeakTailFraction is the share of the best score below which a match is left out of search
	// results. At 0.4 a match that is only a description word still shows when the best hit is a
	// description match too, but not when the best hit has the word in its name; and of several
	// words, a function that matches one weak word drops out when others match every word.
	WeakTailFraction = 0.4

	// scoreScale turns the floating-point score into the integer SearchHit.Score.
	scoreScale = 1000
)

// queryTerm is one word of a query.
type queryTerm struct {
	raw  string
	stem string
}

// functionIndex is what ranking needs to know about one function, built for the discovery view or on demand.
type functionIndex struct {
	name      string
	tool      string
	desc      string
	nameStems map[string]bool
	toolStems map[string]bool
	descStems map[string]bool
}

// rankedHit is a function with its score, before it is turned into a SearchHit.
type rankedHit struct {
	function string
	score    float64
	// exact is true when the query names the function: the same words as its name or tool name,
	// in any order and in singular or plural.
	exact bool
}

// rank returns the functions that match query, best first, and the names of weaker matches it left
// out. With no words in the query it returns every function in name order.
func (c *Catalogue) rank(query string) (hits []SearchHit, weak []string) {
	terms := queryTerms(query)
	if len(terms) == 0 {
		for _, f := range c.functions {
			hits = append(hits, SearchHit{Function: f.Name, Score: scoreScale})
		}
		return hits, nil
	}
	ranked := c.scoreAll(terms)
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		switch {
		case a.exact != b.exact:
			return a.exact
		case a.score != b.score:
			return a.score > b.score
		}
		return a.function < b.function
	})
	if len(ranked) == 0 {
		return nil, nil
	}
	best := ranked[0].score
	for _, r := range ranked {
		best = math.Max(best, r.score)
	}
	for _, r := range ranked {
		if !r.exact && r.score < best*WeakTailFraction {
			weak = append(weak, r.function)
			continue
		}
		hits = append(hits, SearchHit{Function: r.function, Score: int(math.Round(r.score * scoreScale))})
	}
	return hits, weak
}

// scoreAll scores every function that matches at least one word.
func (c *Catalogue) scoreAll(terms []queryTerm) []rankedHit {
	// A tier fits in a byte. Keep the matrix in one allocation.
	tiers := make([]uint8, len(c.functions)*len(terms))
	exact := make([]bool, len(c.functions))
	df := make([]int, len(terms))
	queryStems := stemSet(terms)
	for i := range c.functions {
		var indexed functionIndex
		if c.ranking != nil {
			indexed = c.ranking[i]
		} else {
			indexed = indexFunction(&c.functions[i])
		}
		exact[i] = sameSet(queryStems, indexed.nameStems) || sameSet(queryStems, indexed.toolStems)
		for j, t := range terms {
			if tier := indexed.tier(t); tier > 0 {
				tiers[i*len(terms)+j] = uint8(tier)
				df[j]++
			}
		}
	}
	weights := make([]float64, len(terms))
	for j, count := range df {
		weights[j] = rarity(len(c.functions), count)
	}

	var out []rankedHit
	for i := range c.functions {
		score, matched := 0.0, 0
		for j, tier := range tiers[i*len(terms) : (i+1)*len(terms)] {
			if tier > 0 {
				matched++
				score += float64(tier) * weights[j]
			}
		}
		if matched == 0 {
			continue
		}
		if len(terms) > 1 && matched == len(terms) {
			score *= allWordsBoost
		}
		out = append(out, rankedHit{function: c.functions[i].Name, score: score, exact: exact[i]})
	}
	return out
}

// rarity is the weight of a word that matches df of size functions: the inverse document
// frequency used by Lucene and BM25. It is about 2.4 for a word that one function in sixteen has,
// 0.5 for one that most have, and stays above zero for a word every function has.
func rarity(size, df int) float64 {
	return math.Log(1 + (float64(size)-float64(df)+0.5)/(float64(df)+0.5))
}

func indexFunction(f *Function) functionIndex {
	ix := functionIndex{
		name:      f.Name,
		tool:      strings.ToLower(f.Tool),
		desc:      strings.ToLower(f.Description),
		nameStems: map[string]bool{},
		toolStems: map[string]bool{},
		descStems: map[string]bool{},
	}
	for _, w := range strings.Split(f.Name, "_") {
		if w != "" {
			ix.nameStems[stem(w)] = true
		}
	}
	for _, w := range words(ix.tool) {
		ix.toolStems[stem(w)] = true
	}
	for _, w := range words(ix.desc) {
		ix.descStems[stem(w)] = true
	}
	return ix
}

// tier returns the strongest way t matches the function, or zero.
func (ix functionIndex) tier(t queryTerm) int {
	long := len([]rune(t.raw)) >= minSubstringRunes
	switch {
	case ix.nameStems[t.stem]:
		return tierNameWord
	case long && (strings.Contains(ix.name, t.raw) || strings.Contains(ix.name, t.stem)):
		return tierNameSub
	case long && strings.Contains(ix.tool, t.raw):
		return tierToolSub
	case ix.descStems[t.stem]:
		return tierDescWord
	case long && strings.Contains(ix.desc, t.raw):
		return tierDescSub
	}
	return 0
}

// words splits lower-case text into words of letters and digits.
func words(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// queryTerms lower-cases the query and splits it into distinct words of letters and digits.
func queryTerms(query string) []queryTerm {
	seen := map[string]bool{}
	var terms []queryTerm
	for _, w := range words(strings.ToLower(query)) {
		if !seen[w] && len(terms) < MaxSearchTerms {
			seen[w] = true
			terms = append(terms, queryTerm{raw: w, stem: stem(w)})
		}
	}
	return terms
}

func stemSet(terms []queryTerm) map[string]bool {
	set := make(map[string]bool, len(terms))
	for _, t := range terms {
		set[t.stem] = true
	}
	return set
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// stem folds a plural into its singular, which is all the matching needs: "machines" and
// "machine" are one word, as are "queries" and "query" and "classes" and "class". It leaves
// words that end in "ss", "us" or "is" alone ("status", "analysis"). It is a rule of a few lines,
// not a language model: "statuses" does not become "status", and the substring tiers catch
// such leftovers.
func stem(w string) string {
	n := len(w)
	switch {
	case n > 4 && strings.HasSuffix(w, "ies"):
		return w[:n-3] + "y"
	case n > 4 && hasSibilantPlural(w):
		return w[:n-2]
	case n >= 3 && w[n-1] == 's' && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		return w[:n-1]
	}
	return w
}

// hasSibilantPlural reports whether w ends in sses, shes, ches, xes or zes.
func hasSibilantPlural(w string) bool {
	for _, suffix := range []string{"sses", "shes", "ches", "xes", "zes"} {
		if strings.HasSuffix(w, suffix) {
			return true
		}
	}
	return false
}
