// Package upstream is Pneumatube's client for one MCP server over streamable HTTP.
//
// Everything the upstream sends is untrusted. The client bounds each HTTP response, the number
// of list pages and tools, and the size of each description and schema; it drops tools whose
// shape is unusable and reports why. Connection and transport errors redact configured header
// values. Tool results and upstream error messages can echo those values.
package upstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

// Bounds on what an upstream may send.
const (
	// MaxTools bounds the tools accepted from one upstream.
	MaxTools = 5000
	// MaxPages bounds the list pages followed.
	MaxPages = 100
	// MaxToolNameBytes bounds one tool name.
	MaxToolNameBytes = 256
	// MaxDescriptionBytes bounds one tool description; more is cut.
	MaxDescriptionBytes = 16 << 10
	// MaxSchemaBytes bounds one serialized schema; a larger one is dropped and the tool keeps
	// a generic object schema.
	MaxSchemaBytes = 256 << 10
	// MaxErrorMessageBytes bounds the upstream's error text passed on to a script.
	MaxErrorMessageBytes = 2000
	// DefaultMaxResponseBytes applies when Options.MaxResponseBytes is zero.
	DefaultMaxResponseBytes = 4 << 20
	// DefaultRetryBackoff applies when Options.RetryBackoff is zero.
	DefaultRetryBackoff = 200 * time.Millisecond
	// MaxRetryBackoff caps the pause before a retry, however many times it has doubled.
	MaxRetryBackoff = 30 * time.Second
)

// repeatableKey marks a context whose upstream call is safe to send again.
type repeatableKey struct{}

// WithRepeatable returns a context that tells CallTool the call may be sent again when its
// connection fails. Mark only a call that changes nothing: a connection that failed may have
// carried the request to the upstream, which then ran it. An unmarked call gets no retry after
// a connection failure.
func WithRepeatable(ctx context.Context) context.Context {
	return context.WithValue(ctx, repeatableKey{}, true)
}

func repeatable(ctx context.Context) bool {
	marked, _ := ctx.Value(repeatableKey{}).(bool)
	return marked
}

// Header is one request header sent to the upstream with every request.
type Header struct {
	Name  string
	Value secret.Value
}

// Annotations are the hints a tool declares about itself. The upstream is not trusted to be
// honest about them; they classify a tool and do not authorize anything.
type Annotations struct {
	Title string
	// ReadOnly is true when the tool declares that it does not modify its environment.
	ReadOnly bool
	// Destructive and OpenWorld are nil when the tool did not declare them.
	Destructive *bool
	Idempotent  bool
	OpenWorld   *bool
}

// Tool is one tool as the upstream described it, after validation.
type Tool struct {
	Name string
	// Source is present on a namespaced tool. Name then also holds its qualified routing key.
	Source      string
	Title       string
	Description string
	// InputSchema and OutputSchema are decoded JSON (maps, slices and scalars), or nil when the
	// upstream sent none or sent one that was too large or not an object.
	InputSchema  any
	OutputSchema any
	Annotations  Annotations
	// HasAnnotations is false when the upstream declared no annotations at all.
	HasAnnotations bool
}

// Skip records a tool that was dropped from the list and why.
type Skip struct {
	// Tool is the name the upstream sent, which may be unusable; print it with %q.
	Tool   string
	Reason string
}

// Sentinel errors for the ways a call fails other than the tool reporting an error.
var (
	// ErrTimeout: the call did not finish within its deadline.
	ErrTimeout = errors.New("the upstream call timed out")
	// ErrUnavailable: the upstream could not be reached or the connection broke.
	ErrUnavailable = errors.New("the upstream is unavailable")
	// ErrRejected: the upstream refused the request at the protocol level.
	ErrRejected = errors.New("the upstream rejected the request")
	// ErrTooLarge: the response was larger than the configured limit.
	ErrTooLarge = errors.New("the upstream response is larger than the limit")
	// ErrUnauthorized: the upstream answered HTTP 401, so it refused the credential, which may
	// have expired or been revoked.
	ErrUnauthorized = errors.New("the upstream refused the credential")
)

// CallError is a failed call that was not a tool-reported error. Its Error text goes to the
// script and can include a rejection from the upstream. Cause is for the operator's log.
type CallError struct {
	Tool string
	Kind error
	// Detail is upstream-supplied text worth showing the script (an RPC error message), bounded.
	Detail string
	Cause  error
	// UnknownTool is true when the upstream answered that it has no tool of this name. The call
	// is a rejection (Kind is ErrRejected); the flag says the catalogue the call came from is out
	// of date.
	UnknownTool bool
}

// Error returns text written for the script.
func (e *CallError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s: %v: %s", e.Tool, e.Kind, e.Detail)
	}
	return fmt.Sprintf("%s: %v", e.Tool, e.Kind)
}

// Unwrap lets errors.Is match the Kind.
func (e *CallError) Unwrap() error { return e.Kind }

// IsUnknownTool reports whether err is a call the upstream answered by saying it has no such tool.
func IsUnknownTool(err error) bool {
	var callErr *CallError
	return errors.As(err, &callErr) && callErr.UnknownTool
}

// ToolError is an error the upstream tool reported about its own run (an isError result). The
// script can catch it; Message is the upstream's text.
type ToolError struct {
	Tool    string
	Message string
}

// Error returns the upstream's message.
func (e *ToolError) Error() string { return e.Message }
