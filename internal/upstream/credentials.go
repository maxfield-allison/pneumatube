package upstream

import (
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/maxfield-allison/pneumatube/internal/secret"
)

// maxRememberedNeedles bounds how many header values the redactor remembers, so a credential that
// rotates every few minutes for months cannot grow it without end. The newest are kept.
const maxRememberedNeedles = 32

// credentials holds the headers sent with every request. When the upstream refuses them, it asks
// the reload function for fresh values, so a token that expires and is rewritten in its file
// needs no restart. Safe for concurrent use.
type credentials struct {
	logger *slog.Logger
	redact *redactor
	// reload reads the header values again; nil means they cannot change while the client runs.
	reload func() ([]Header, error)

	mu      sync.Mutex // guards headers, and is held while reload reads its files
	headers []Header
}

func newCredentials(headers []Header, reload func() ([]Header, error), redact *redactor, logger *slog.Logger) *credentials {
	return &credentials{headers: headers, reload: reload, redact: redact, logger: logger}
}

// current returns the headers to send now. The caller must not change the slice.
func (c *credentials) current() []Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.headers
}

// refreshed is called after the upstream refused a request that carried sent. It returns the
// headers to try once more, and false when there is nothing new to try: no reload function, a
// reload that failed, or values that did not change. Repeating a refused request with the same
// credential cannot succeed.
func (c *credentials) refreshed(sent []Header) ([]Header, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !sameHeaders(c.headers, sent) {
		// Another request already replaced the credential this one used.
		return c.headers, true
	}
	if c.reload == nil {
		return nil, false
	}
	fresh, err := c.reload()
	if err != nil {
		c.logger.Warn("the upstream refused the credential and it could not be read again",
			"error", c.redact.text(err.Error()))
		return nil, false
	}
	if sameHeaders(fresh, c.headers) {
		return nil, false
	}
	c.redact.add(fresh)
	c.headers = fresh
	c.logger.Info("the upstream refused the credential; using the value read again from its source",
		"headers", headerNames(fresh))
	return fresh, true
}

// sameHeaders reports whether a and b carry the same names and values in the same order.
func sameHeaders(a, b []Header) bool {
	return slices.EqualFunc(a, b, func(x, y Header) bool {
		return x.Name == y.Name && x.Value.Reveal() == y.Value.Reveal()
	})
}

// headerNames lists the names, never the values, of headers for a log line.
func headerNames(headers []Header) []string {
	names := make([]string, len(headers))
	for i, h := range headers {
		names[i] = h.Name
	}
	return names
}

// redactor removes configured header values from text before it is logged or shown. It keeps the
// values a reload replaced, because an error from a request sent just before the change can
// still carry the old one.
type redactor struct {
	mu      sync.Mutex
	needles []string
}

func newRedactor(headers []Header) *redactor {
	r := &redactor{}
	r.add(headers)
	return r
}

// add remembers the values of headers.
func (r *redactor) add(headers []Header) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range headers {
		full := h.Value.Reveal()
		if full == "" {
			continue
		}
		r.remember(full)
		// A value such as "Bearer abc" is often echoed without its scheme word.
		if _, token, ok := strings.Cut(full, " "); ok && token != "" {
			r.remember(token)
		}
	}
	if extra := len(r.needles) - maxRememberedNeedles; extra > 0 {
		r.needles = r.needles[extra:]
	}
}

// remember adds one needle unless it is already known. The caller holds r.mu.
func (r *redactor) remember(needle string) {
	if !slices.Contains(r.needles, needle) {
		r.needles = append(r.needles, needle)
	}
}

func (r *redactor) text(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range r.needles {
		s = strings.ReplaceAll(s, n, secret.New("").String())
	}
	return s
}
