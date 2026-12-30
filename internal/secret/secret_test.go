package secret_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

func TestValueNeverPrintsItsTextThroughAnyFormattingPath(t *testing.T) {
	v := secret.New("hunter2-value")
	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("header", "value", v)
	asJSON, err := json.Marshal(map[string]secret.Value{"k": v})
	if err != nil {
		t.Fatal(err)
	}
	outputs := []string{
		fmt.Sprint(v), fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v),
		logs.String(), string(asJSON),
	}

	for _, out := range outputs {
		if strings.Contains(out, "hunter2") || !strings.Contains(out, "[redacted]") {
			t.Errorf("output %q leaks the value or omits the marker", out)
		}
	}
}

func TestValueRevealReturnsTheText(t *testing.T) {
	if got := secret.New("abc").Reveal(); got != "abc" {
		t.Fatalf("Reveal() = %q, want abc", got)
	}
}
