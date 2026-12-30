package upstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestACallToAToolTheUpstreamRemovedIsARejectionThatIsKnownAsAnUnknownTool(t *testing.T) {
	g := startGated(t, nil)
	g.fake.RemoveTool("echo")

	_, err := g.client.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"x"}`))

	if !errors.Is(err, upstream.ErrRejected) || !upstream.IsUnknownTool(err) {
		t.Fatalf("error = %v, want a rejection that is flagged as an unknown tool", err)
	}
}

func TestARejectionOfTheArgumentsOfAKnownToolIsNotAnUnknownTool(t *testing.T) {
	g := startGated(t, nil)

	_, err := g.client.CallTool(context.Background(), "echo", json.RawMessage(`{"text":5}`))

	if upstream.IsUnknownTool(err) {
		t.Fatalf("error = %v, want it not to be taken for an unknown tool", err)
	}
}
