// Package value turns what one script did into the byte figures behind Pneumatube's value
// accounting: how much upstream data stayed in the sandbox, how much the model received, and what
// plain tool calling might have cost for the same calls. The server records the figures as
// metrics and in its log, and the offline savings report recomputes them from the log, so the
// formulas live here once.
//
// Every figure is a byte count taken from sizes the server already measures. None reads a result,
// an argument or a line of script text.
package value

import "math"

// Call is one function call of a script, as the accounting needs it.
type Call struct {
	// Bytes is the size of the result the call handed back; a call that failed or was interrupted
	// holds 0.
	Bytes int
	// Round is the round the call belongs to, from 1. Calls that overlapped in time share a round:
	// a model using plain tool calling would have issued them together. 0 means the round is not
	// known.
	Round int
}

// Script is the accounting of one script that ran.
type Script struct {
	// Calls is the number of function calls the script made that a model using plain tool calling
	// would also have had to make: calls the sandbox refused are left out, and calls the reply's
	// call list was too short to name are counted.
	Calls int
	// Rounds is how many rounds of calls plain tool calling would have needed: the groups of calls
	// that did not overlap. A chain of n dependent calls has n rounds and a fan-out of n calls has
	// one.
	Rounds int
	// SerialFallback is set when the rounds were not known and every call was taken as its own
	// round, which is the most a chain can cost and so favors the saving.
	SerialFallback bool
	// UpstreamBytes is the size of every upstream result the script received. Those results stayed
	// in the sandbox.
	UpstreamBytes int64
	// ReturnedBytes is the size of the value the script returned to the model.
	ReturnedBytes int64
	// WithheldBytes estimates bytes saved for the same calls: UpstreamBytes minus ReturnedBytes,
	// floored at zero.
	WithheldBytes int64
	// CompoundedBytes estimates bytes saved when each intermediate result is read again in every
	// later round of direct tool calling. See Account.
	CompoundedBytes int64
}

// Account computes the figures of one script.
//
// calls holds the script's calls in the order they started. omitted counts calls the call list
// left out, which come after the listed ones, have unknown size and round, and count as calls of 0
// bytes. rounds is the number of rounds the whole script made, omitted calls included; 0 says it is
// not known. returned is the size of the value the script returned.
//
// With R rounds, plain tool calling reads a result of round r again in each of the rounds after it
// and in the round that writes the final answer, which is R-r+1 reads, so
//
//	compounded = sum over calls of bytes * (R - round + 1), minus returned, and not below zero.
//
// The final subtraction is the one read of the returned value that code mode also pays for. When
// the rounds are not known, or a listed call has none, every call is its own round, in the order it
// started: R = the number of calls.
//
// The compounded figure counts the model's reads of results only. Nothing the script's code, a
// failed run or the reply wrapper cost is taken off it, so compare it with the overheads of the
// same period and not on its own.
func Account(calls []Call, omitted int, rounds int, returned int) Script {
	n := len(calls) + max(omitted, 0)
	s := Script{Calls: n, ReturnedBytes: int64(max(returned, 0))}
	serial := rounds < 1
	deepest := 0
	for _, c := range calls {
		if c.Round < 1 {
			serial = true
		}
		deepest = max(deepest, c.Round)
	}
	if serial {
		s.Rounds, s.SerialFallback = n, n > 0
	} else {
		s.Rounds = max(rounds, deepest)
	}
	var compounded int64
	for i, c := range calls {
		b := max(c.Bytes, 0)
		round := c.Round
		if serial {
			round = i + 1
		}
		s.UpstreamBytes += int64(b)
		compounded += int64(b) * int64(s.Rounds-round+1)
	}
	s.WithheldBytes = max(s.UpstreamBytes-s.ReturnedBytes, 0)
	s.CompoundedBytes = max(compounded-s.ReturnedBytes, 0)
	return s
}

// TurnsAvoided is how many model turns a successful script saved: plain tool calling spends one
// turn on each round of calls where the script spends one in all, so a script of R rounds avoids
// R-1. A script with no calls, or one that failed, avoids none. This is a gross figure: the turns a
// failed script and a discovery call cost are counted separately.
func (s Script) TurnsAvoided(ok bool) int {
	if !ok || s.Rounds < 1 {
		return 0
	}
	return s.Rounds - 1
}

// DefaultBytesPerToken is the ratio from bytes to tokens when none is configured. Four bytes per
// token suits English prose; dense JSON takes more tokens, so the estimate is on the generous
// side for it.
const DefaultBytesPerToken = 4

// Tokens estimates how many tokens bytes occupy. A ratio that is not finite and positive uses
// DefaultBytesPerToken.
func Tokens(bytes int64, bytesPerToken float64) float64 {
	if bytesPerToken <= 0 || math.IsNaN(bytesPerToken) || math.IsInf(bytesPerToken, 0) {
		bytesPerToken = DefaultBytesPerToken
	}
	return float64(bytes) / bytesPerToken
}
