package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
)

// startObservability builds the observer when metrics or traces are configured, and returns the
// function that flushes its traces. The metrics listener is started separately, by serveMetrics,
// once the server whose status it reports exists.
func startObservability(ctx context.Context, setup serveSetup, logger *slog.Logger) (*observability.Observer, func(), error) {
	settings := setup.cfg.Observability
	if settings.MetricsListen == "" && settings.TraceEndpoint == "" {
		return nil, func() {}, nil
	}
	profiles := make([]string, 0, len(setup.profiles))
	for _, p := range setup.profiles {
		profiles = append(profiles, p.Name)
	}
	observer, err := observability.New(ctx, observability.Config{Profiles: profiles, TraceEndpoint: settings.TraceEndpoint, Usage: settings.Usage()})
	if err != nil {
		return nil, nil, err
	}
	if endpoint, parseErr := url.Parse(settings.TraceEndpoint); parseErr == nil && endpoint.Scheme == "http" &&
		!config.IsLoopbackListen(net.JoinHostPort(endpoint.Hostname(), endpoint.Port())) {
		logger.Warn("trace export uses plain HTTP beyond loopback; a network listener could read profile names, script languages, operations, outcomes, trace and span IDs, and timing")
	}
	return observer, func() {
		if shutdownErr := observer.Shutdown(context.Background()); shutdownErr != nil {
			logger.Warn("trace exporter shutdown failed")
		}
	}, nil
}

// serveMetrics serves the metrics listener when observability.metrics_listen is set: the metrics
// of the observer, and the health endpoints, which read the status from source. The listener is on
// loopback unless observability.metrics_allow_remote lets the operator put it elsewhere; it needs
// no credential either way, and a remote one is logged as such. It returns the function that stops
// the listener, which is a no-op when none is configured.
func serveMetrics(ctx context.Context, setup serveSetup, observer *observability.Observer, source func() health.Snapshot, logger *slog.Logger) (func(), error) {
	address := setup.cfg.Observability.MetricsListen
	if address == "" {
		return func() {}, nil
	}
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for metrics: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", observer.Handler())
	health.Register(mux, source)
	loopback := isLoopbackAddr(listener.Addr())
	metrics := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
		WriteTimeout:      3 * time.Second,
		IdleTimeout:       5 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	logger.Info("serving metrics", "listen", listener.Addr().String())
	if loopback {
		metrics.Handler = requireLoopbackHost(mux)
	} else {
		logger.Warn("the metrics listener is not on loopback and its endpoints need no credential: limit who can reach it with network policy",
			"listen", listener.Addr().String())
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := metrics.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("metrics listener stopped", "error", err)
		}
	}()
	return func() {
		_ = metrics.Close()
		<-done
	}, nil
}

// isLoopbackAddr reports whether addr is reachable from this host only. It reads the address the
// listener bound, so a wildcard such as 0.0.0.0 or [::] is not loopback.
func isLoopbackAddr(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}

// requireLoopbackHost matches the MCP SDK's loopback Host check for the metrics listener.
func requireLoopbackHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = strings.Trim(r.Host, "[]")
		}
		ip, _ := netip.ParseAddr(host)
		if host != "localhost" && !ip.IsLoopback() {
			http.Error(w, fmt.Sprintf("Forbidden: invalid Host header %q", r.Host), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
