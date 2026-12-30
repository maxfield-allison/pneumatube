package runner

import (
	"errors"
	"testing"
)

func TestPrecheckRefusesResultAndLogLimitsAboveTheCeiling(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		limits  Limits
		invalid bool
	}{
		{"result limit at the ceiling", Limits{MaxResultBytes: MaxOutputLimitBytes}, false},
		{"log limit at the ceiling", Limits{MaxLogBytes: MaxOutputLimitBytes}, false},
		{"result limit one byte over", Limits{MaxResultBytes: MaxOutputLimitBytes + 1}, true},
		{"log limit one byte over", Limits{MaxLogBytes: MaxOutputLimitBytes + 1}, true},
		{"result limit that would wrap the line bound", Limits{MaxResultBytes: 1 << 62}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := Precheck(Request{Language: TypeScript, Limits: tt.limits})

			if got := errors.Is(err, ErrInvalidRequest); got != tt.invalid {
				t.Fatalf("Precheck error = %v, want invalid request: %v", err, tt.invalid)
			}
		})
	}
}
