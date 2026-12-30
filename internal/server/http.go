package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

const (
	// EndpointPath is where the MCP endpoint is served.
	EndpointPath = "/mcp"

	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	// replyFlushTimeout is how long, after the last script has been killed, handlers get to write
	// their replies before the connections are closed.
	replyFlushTimeout = 5 * time.Second
	// requestSlackBytes is added to the room a script of maximum size needs in a request body:
	// the JSON envelope and the other arguments.
	requestSlackBytes = 16 << 10
	// jsonEscapeFactor is the most a byte can grow when written inside a JSON string (\u00XX).
	jsonEscapeFactor = 6
)

// CheckListen refuses to serve HTTP on an address other than loopback without a token. The
// message says how to fix it. It is CheckEndpoints for a server whose one endpoint has a token or
// has not.
func CheckListen(addr string, hasToken bool) error {
	var unprotected []string
	if !hasToken {
		unprotected = []string{EndpointPath}
	}
	return CheckEndpoints(addr, unprotected)
}

// CheckEndpoints refuses to serve HTTP on an address other than loopback while any endpoint in
// unprotected, which lists the paths that have no token, would answer without one.
func CheckEndpoints(addr string, unprotected []string) error {
	if err := config.ValidateListen(addr); err != nil {
		return err
	}
	if len(unprotected) == 0 || config.IsLoopbackListen(addr) {
		return nil
	}
	return fmt.Errorf("refusing to listen on %s without an inbound token: %s would answer a request with no token; "+
		"set server.token (every profile without a token of its own then uses it) or give each of them a token, "+
		"or listen on a loopback address such as 127.0.0.1:8787", addr, strings.Join(unprotected, " and "))
}

// Unprotected lists the paths of the endpoints that need no token: the profiles with none of
// their own and none to inherit.
func (s *Server) Unprotected() []string {
	var paths []string
	for _, p := range s.profiles {
		if p.cfg.Token.IsEmpty() {
			paths = append(paths, p.path())
		}
	}
	return paths
}

// Handler returns the HTTP handler. Each endpoint checks its effective token, and endpoints with
// the same token accept the same credential. A path that is no profile's gets the default
// profile's token check before the 404.
// An unknown name under /profiles/ is answered like a
// wrong token whenever any profile has a token, so that the 404 does not tell which names exist.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, p := range s.profiles {
		handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return p.mcp }, &mcp.StreamableHTTPOptions{
			// Pneumatube sends nothing to a client unprompted, so it keeps no session between requests.
			Stateless:           true,
			MaxRequestBodyBytes: p.requestBodyLimit(),
		})
		if p.cfg.ResultHandles && p.cfg.Token.IsEmpty() {
			// Also fail closed for callers that mount Handler directly.
			mux.HandleFunc(p.path(), func(w http.ResponseWriter, r *http.Request) { refuseRequest(w, r, p.logger) })
			continue
		}
		mux.Handle(p.path(), requireBearer(p.cfg.Token, p.logger, withRequestContext(handler)))
		if p.cfg.ResultHandles && s.peers != nil {
			mux.Handle("GET "+p.path()+peerHandlePath+"{id}", requireBearer(p.cfg.Token, p.logger, p.peerHandleHandler()))
		}
	}
	notFound := http.NotFoundHandler()
	mux.Handle("/", requireBearer(s.profiles[0].cfg.Token, s.logger, notFound))
	if s.anyToken() {
		mux.Handle(profilesPrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { refuseRequest(w, r, s.logger) }))
	}
	return mux
}

func (s *Server) anyToken() bool {
	for _, p := range s.profiles {
		if !p.cfg.Token.IsEmpty() {
			return true
		}
	}
	return false
}

// requestBodyLimit leaves room for the largest script the limits allow, escaped.
func (p *profile) requestBodyLimit() int64 {
	code := p.cfg.Limits.MaxCodeBytes
	if code <= 0 {
		code = runner.DefaultMaxCodeBytes
	}
	return int64(code)*jsonEscapeFactor + requestSlackBytes
}

// requestContextKey carries an HTTP request's own context down to the tool handler it causes.
type requestContextKey struct{}

// withRequestContext lets a tool handler learn that the client behind its HTTP request has gone.
// The MCP SDK hands a handler the request's values but not its cancellation, and in stateless mode
// the client's cancel notification reaches a fresh session that has no such request, so without
// this a script keeps running, and holds its slot and its upstream calls, until its wall time.
// net/http cancels the request's context when the client's connection closes.
func withRequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestContextKey{}, r.Context())))
	})
}

// requestContext returns the context of the HTTP request that caused ctx, or nil when ctx does
// not come from one, as over stdio.
func requestContext(ctx context.Context) context.Context {
	request, _ := ctx.Value(requestContextKey{}).(context.Context)
	return request
}

// requireBearer answers 401, with nothing in the body, to a request that lacks the token. The
// two tokens are compared as SHA-256 digests in constant time, so neither the content nor the
// length of the real token leaks through timing. An empty token means no check.
func requireBearer(token secret.Value, logger *slog.Logger, next http.Handler) http.Handler {
	if token.IsEmpty() {
		return next
	}
	want := sha256.Sum256([]byte(token.Reveal()))
	principal := "http:" + hex.EncodeToString(want[:])
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := sha256.Sum256([]byte(bearerToken(r)))
		if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			refuseRequest(w, r, logger)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), handlePrincipalKey{}, principal)))
	})
}

// refuseRequest answers 401 with an empty body and logs the refusal and the remote host.
func refuseRequest(w http.ResponseWriter, r *http.Request, logger *slog.Logger) {
	logger.Warn("request refused: missing or wrong bearer token", "remote", remoteHost(r))
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.WriteHeader(http.StatusUnauthorized)
}

// bearerToken returns the token in the Authorization header, or "" when there is none.
func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	return host
}

// ServeHTTP serves the MCP endpoint on ln until ctx ends. It then stops accepting, lets running
// scripts finish for up to grace, kills any still running and returns.
func (s *Server) ServeHTTP(ctx context.Context, ln net.Listener, grace time.Duration) error {
	for _, p := range s.profiles {
		if p.cfg.ResultHandles && p.cfg.Token.IsEmpty() {
			return fmt.Errorf("profile %q: result handles over HTTP require a bearer token", p.cfg.Name)
		}
	}
	if err := CheckEndpoints(ln.Addr().String(), s.Unprotected()); err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()

	select {
	case err := <-failed:
		return fmt.Errorf("serving HTTP: %w", err)
	case <-ctx.Done():
	}
	// A fresh context: ctx has ended, and the grace period is measured from now.
	graceCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	s.stopStartingScripts()
	if err := srv.Shutdown(graceCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		s.logger.Warn("shutting down the HTTP server", "error", err)
	}
	s.Drain(graceCtx)
	// Drain returns once every script has ended, which is before its handler has written the reply.
	// Closing now would cut a killed script's client off with a broken connection, so wait for the
	// handlers to finish writing, within a short bound.
	flushCtx, stopFlush := context.WithTimeout(context.Background(), replyFlushTimeout)
	defer stopFlush()
	if err := srv.Shutdown(flushCtx); err != nil {
		s.logger.Warn("replies to killed scripts were not all delivered", "error", err)
	}
	// Best effort: anything still connected has had its grace and its flush.
	_ = srv.Close()
	return nil
}

// ServeStdio serves one client over in and out until the client closes the stream or ctx ends.
// When ctx ends, running scripts get grace to finish before they are killed, and the reply of
// every call the client made, a killed script's included, is written before the stream closes.
func (s *Server) ServeStdio(ctx context.Context, in io.ReadCloser, out io.WriteCloser, grace time.Duration) error {
	pending := newPendingReplies()
	transport := trackedTransport{inner: &mcp.IOTransport{Reader: in, Writer: out}, pending: pending}
	sessionCtx := context.Background()
	if s.profiles[0].cfg.ResultHandles {
		sessionCtx = context.WithValue(sessionCtx, handlePrincipalKey{}, "stdio:"+rand.Text())
	}
	session, err := s.profiles[0].mcp.Connect(sessionCtx, transport, nil)
	if err != nil {
		return stdioError(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- session.Wait() }()

	select {
	case err := <-ended:
		s.Kill()
		return stdioError(err)
	case <-ctx.Done():
	}
	// A fresh context: ctx has ended, and the grace period is measured from now.
	graceCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	s.Drain(graceCtx)
	// Drain returns once every script has ended, which is before its handler has written the reply,
	// and closing a session refuses replies still to be written. Wait for the replies first, within
	// a short bound, so that a stuck write cannot hold the exit.
	flushCtx, stopFlush := context.WithTimeout(context.Background(), replyFlushTimeout)
	defer stopFlush()
	pending.waitEmpty(flushCtx)
	if flushCtx.Err() != nil {
		s.logger.Warn("replies to killed scripts were not all delivered")
	}
	return stdioError(session.Close())
}

// stdioError hides the errors that only mean the client went away.
func stdioError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) {
		return nil
	}
	return fmt.Errorf("serving stdio: %w", err)
}
