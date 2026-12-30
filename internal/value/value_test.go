package value_test

import (
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/value"
)

// chain makes calls that each start after the one before ended: one round each.
func chain(sizes ...int) []value.Call {
	calls := make([]value.Call, len(sizes))
	for i, b := range sizes {
		calls[i] = value.Call{Bytes: b, Round: i + 1}
	}
	return calls
}

// fan makes calls that all overlapped: they share one round.
func fan(round int, sizes ...int) []value.Call {
	calls := make([]value.Call, len(sizes))
	for i, b := range sizes {
		calls[i] = value.Call{Bytes: b, Round: round}
	}
	return calls
}

func TestAccountComputesDirectAndCompoundedSavings(t *testing.T) {
	tests := []struct {
		name     string
		calls    []value.Call
		omitted  int
		rounds   int
		returned int
		want     value.Script
	}{
		{
			name:  "three chained calls are each read again by the rounds after them",
			calls: chain(100, 200, 300), rounds: 3, returned: 50,
			// 100*3 + 200*2 + 300*1 = 1000, minus 50 returned.
			want: value.Script{Calls: 3, Rounds: 3, UpstreamBytes: 600, ReturnedBytes: 50, WithheldBytes: 550, CompoundedBytes: 950},
		},
		{
			name:  "a single call is read once, in the round that answers",
			calls: chain(1000), rounds: 1, returned: 100,
			want: value.Script{Calls: 1, Rounds: 1, UpstreamBytes: 1000, ReturnedBytes: 100, WithheldBytes: 900, CompoundedBytes: 900},
		},
		{
			name:  "an eight-way fan-out is one round and each result is read once",
			calls: fan(1, 100, 100, 100, 100, 100, 100, 100, 100), rounds: 1, returned: 50,
			// 8 * 100 * 1 = 800, minus 50 returned.
			want: value.Script{Calls: 8, Rounds: 1, UpstreamBytes: 800, ReturnedBytes: 50, WithheldBytes: 750, CompoundedBytes: 750},
		},
		{
			name:  "a fan-out followed by a call that needs its results is two rounds",
			calls: append(fan(1, 100, 200, 300), value.Call{Bytes: 400, Round: 2}), rounds: 2, returned: 10,
			// round 1 is read in 2 later turns: (100+200+300)*2 = 1200; round 2 in 1: 400; minus 10.
			want: value.Script{Calls: 4, Rounds: 2, UpstreamBytes: 1000, ReturnedBytes: 10, WithheldBytes: 990, CompoundedBytes: 1590},
		},
		{
			name:  "a failed call holds its place in the chain with no bytes",
			calls: chain(400, 0, 600), rounds: 3,
			// 400*3 + 0*2 + 600*1 = 1800.
			want: value.Script{Calls: 3, Rounds: 3, UpstreamBytes: 1000, WithheldBytes: 1000, CompoundedBytes: 1800},
		},
		{
			name:  "omitted calls add rounds the script made and no bytes",
			calls: chain(100, 100), omitted: 2, rounds: 4,
			// R = 4: 100*4 + 100*3 = 700.
			want: value.Script{Calls: 4, Rounds: 4, UpstreamBytes: 200, WithheldBytes: 200, CompoundedBytes: 700},
		},
		{
			name:  "rounds that are not known make every call its own round",
			calls: []value.Call{{Bytes: 100}, {Bytes: 200}, {Bytes: 300}}, returned: 50,
			want: value.Script{Calls: 3, Rounds: 3, SerialFallback: true, UpstreamBytes: 600, ReturnedBytes: 50, WithheldBytes: 550, CompoundedBytes: 950},
		},
		{
			name:  "a call without a round makes the whole script serial",
			calls: []value.Call{{Bytes: 100, Round: 1}, {Bytes: 100}}, rounds: 1,
			want: value.Script{Calls: 2, Rounds: 2, SerialFallback: true, UpstreamBytes: 200, WithheldBytes: 200, CompoundedBytes: 300},
		},
		{
			name:  "withheld stops at zero when the script returns more than it read",
			calls: chain(10), rounds: 1, returned: 500,
			want: value.Script{Calls: 1, Rounds: 1, UpstreamBytes: 10, ReturnedBytes: 500},
		},
		{
			name:     "a script with no calls saves nothing",
			returned: 20,
			want:     value.Script{ReturnedBytes: 20},
		},
		{
			name:  "negative sizes count as zero",
			calls: chain(-5, 40), rounds: 2, returned: -3,
			// R = 2: 0*2 + 40*1 = 40.
			want: value.Script{Calls: 2, Rounds: 2, UpstreamBytes: 40, WithheldBytes: 40, CompoundedBytes: 40},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := value.Account(tt.calls, tt.omitted, tt.rounds, tt.returned)

			if got != tt.want {
				t.Errorf("Account(%v, %d, %d, %d) = %+v, want %+v", tt.calls, tt.omitted, tt.rounds, tt.returned, got, tt.want)
			}
		})
	}
}

func TestTurnsAvoidedIsRoundsMinusOneForASuccessfulScript(t *testing.T) {
	tests := []struct {
		name   string
		rounds int
		ok     bool
		want   int
	}{
		{"five rounds avoid four turns", 5, true, 4},
		{"one round, however many calls it held, avoids none", 1, true, 0},
		{"no calls avoid none", 0, true, 0},
		{"a failed script avoids none", 5, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := value.Script{Rounds: tt.rounds}.TurnsAvoided(tt.ok)

			if got != tt.want {
				t.Errorf("TurnsAvoided = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestTokensDividesByTheRatioAndFallsBackToTheDefault(t *testing.T) {
	tests := []struct {
		name  string
		bytes int64
		ratio float64
		want  float64
	}{
		{"the ratio divides the bytes", 1000, 2, 500},
		{"zero uses the default of four", 1000, 0, 250},
		{"negative uses the default of four", 1000, -1, 250},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := value.Tokens(tt.bytes, tt.ratio)

			if got != tt.want {
				t.Errorf("Tokens(%d, %g) = %g, want %g", tt.bytes, tt.ratio, got, tt.want)
			}
		})
	}
}
