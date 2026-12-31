package catalogue

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// claimByWalking is the plain form of the naming rule: try each suffix after the last one tried
// for this base. nameSet.claim skips work, and must still give out the same names.
func claimByWalking(taken map[string]int, base, sep string, maxLen int) string {
	last, used := taken[base]
	if !used {
		taken[base] = 1
		return base
	}
	candidate := base
	for used {
		last++
		suffix := fmt.Sprintf("%s%d", sep, last)
		candidate = truncateName(base, maxLen-len(suffix)) + suffix
		_, used = taken[candidate]
	}
	taken[base] = last
	taken[candidate] = 1
	return candidate
}

func TestClaimGivesTheSameNamesAsWalkingEverySuffix(t *testing.T) {
	// Short limits make bases share cut stems and let suffixes grow to three digits. The pieces
	// include underscores, which truncation trims, and digits, so a base can look like a
	// suffixed name.
	for _, test := range []struct {
		sep    string
		maxLen int
	}{{"_", 6}, {"_", 9}, {"", 1 << 30}} {
		for seed := range uint64(200) {
			random := rand.New(rand.NewPCG(seed, uint64(test.maxLen)))
			pieces := []string{"a", "a", "a", "b", "_", "_2", "1"}
			bases := make([]string, 1+random.IntN(12))
			for i := range bases {
				base := "aaa"
				for range random.IntN(8) {
					base += pieces[random.IntN(len(pieces))]
				}
				bases[i] = truncateName(base, test.maxLen)
			}
			set, plain := newNameSet(0), map[string]int{}

			for claim := range 300 {
				base := bases[random.IntN(len(bases))]
				got := set.claim(base, test.sep, test.maxLen)
				want := claimByWalking(plain, base, test.sep, test.maxLen)
				if got != want {
					t.Fatalf("separator %q, limit %d, seed %d, claim %d of %q = %q, want %q",
						test.sep, test.maxLen, seed, claim, base, got, want)
				}
			}
		}
	}
}

func TestClaimDoesNotWalkASharedStemAgainForEachLongBase(t *testing.T) {
	// The bases differ only in their last two bytes, which every suffix cuts off.
	var bases []string
	for first := 'a'; first <= 'z'; first++ {
		for second := 'a'; second <= 'z'; second++ {
			bases = append(bases, strings.Repeat("x", MaxFunctionNameLen-2)+string(first)+string(second))
		}
	}
	set := newNameSet(0)

	for _, base := range bases {
		set.claim(base, "_", MaxFunctionNameLen)
		set.claim(base, "_", MaxFunctionNameLen)
	}

	// Walking every taken suffix again for each base would take over 200,000 probes.
	if limit := 3 * len(bases); set.probes > limit {
		t.Errorf("%d collisions took %d probes, want at most %d", len(bases), set.probes, limit)
	}
}
