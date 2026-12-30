package remote_test

import (
	"fmt"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/remote"
)

func TestProbeReportsTheLanguagesTheServiceRuns(t *testing.T) {
	client := newClient(t, startService(t, newSupervisor(t), remote.ServiceConfig{}))

	languages, err := client.Probe(t.Context())

	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if got := fmt.Sprint(languages); got != "[typescript javascript]" {
		t.Fatalf("languages = %s, want [typescript javascript]", got)
	}
}

func TestProbeOfAServiceThatDoesNotSayWhatItRunsReportsNoLanguages(t *testing.T) {
	client := newClient(t, startService(t, newBlockingExecutor(), remote.ServiceConfig{}))

	languages, err := client.Probe(t.Context())

	if err != nil || len(languages) != 0 {
		t.Fatalf("languages = %v, err = %v, want none and no error", languages, err)
	}
}
