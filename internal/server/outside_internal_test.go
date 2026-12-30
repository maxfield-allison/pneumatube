package server

import (
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/guidance"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestOutsideScriptNamesTheFailuresNoOtherScriptWouldAvoid(t *testing.T) {
	tests := []struct {
		errType string
		kind    guidance.Kind
		want    bool
	}{
		{ErrTypeBusy, "", true},
		{ErrTypeShuttingDown, "", true},
		{ErrTypeUnavailable, "", true},
		{runner.ErrTypeRunnerDied, "", true},
		{"Error", guidance.KindUnavailable, true},
		{"Error", guidance.KindTimeout, true},
		{"Error", guidance.KindUnauthorized, true},
		{"Error", guidance.KindToolError, false},
		{"Error", guidance.KindRejected, false},
		{"Error", guidance.KindTooLarge, false},
		{"Error", "", false},
		{"TypeError", "", false},
		{runner.ErrTypeTimeout, "", false}, // the script's own wall time, which a leaner script can meet
		{runner.ErrTypeCodeTooLarge, "", false},
		{ErrTypeUnsupportedLanguage, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.errType+"/"+string(tt.kind), func(t *testing.T) {
			if got := outsideScript(tt.errType, tt.kind); got != tt.want {
				t.Errorf("outsideScript(%q, %q) = %v, want %v", tt.errType, tt.kind, got, tt.want)
			}
		})
	}
}

func TestAFailureHasAStatusBlockExactlyWhenItIsOutsideTheScript(t *testing.T) {
	h := newStatusServer(t, fixedExecutor{}, nil)
	p := h.srv.profiles[0]
	types := []string{ErrTypeBusy, ErrTypeShuttingDown, ErrTypeUnavailable, runner.ErrTypeRunnerDied, runner.ErrTypeTimeout, "Error", "TypeError"}
	kinds := []guidance.Kind{"", guidance.KindUnavailable, guidance.KindTimeout, guidance.KindUnauthorized, guidance.KindToolError, guidance.KindRejected, guidance.KindTooLarge}

	for _, errType := range types {
		for _, kind := range kinds {
			if got, want := p.statusFor(errType, kind, "fake") != nil, outsideScript(errType, kind); got != want {
				t.Errorf("(%q, %q): has a status block = %v, outsideScript = %v; the two lists of failures have come apart", errType, kind, got, want)
			}
		}
	}
}

func TestExplainErrorKeepsTheStubAndSourceOfAFailureTheScriptCanMend(t *testing.T) {
	visible := catalogue.Build("fake", []upstream.Tool{{Name: "get_user", Description: "Gets a user."}})
	code := "const a = 1;\nawait get_user(1);"
	res := &runner.ErrorInfo{Type: "TypeError", Message: "get_user takes one object argument", Line: 2}

	got := explainError(res, repairRun{language: catalogue.TypeScript, code: code, visible: visible, limits: testLimits})

	if got.Stub == "" || got.Source != "await get_user(1);" || got.Function != "get_user" {
		t.Errorf("error = %+v, want the function, its stub and the failing line", got)
	}
}
