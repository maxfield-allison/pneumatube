package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
	"github.com/maxfield-allison/pneumatube/internal/runner"
)

const (
	readHeaderLimit = 10 * time.Second
	startLimit      = 30 * time.Second
	stopGrace       = 20 * time.Second
	startPoll       = 100 * time.Millisecond
	loopback        = "127.0.0.1:0"
	// toolPageSize lists even the largest catalogue in one page.
	toolPageSize = 1000
)

// upstreamSize is what varies between the fake upstreams of one measurement.
type upstreamSize struct{ chainPad, extraTools int }

// String names files; with no added tools it is the record size alone.
func (s upstreamSize) String() string {
	if s.extraTools == 0 {
		return strconv.Itoa(s.chainPad)
	}
	return fmt.Sprintf("%d-%d", s.chainPad, s.extraTools)
}

// servers are the two ways to one upstream of one size.
type servers struct {
	direct, pneumatube string // MCP URLs
	config             string // the configuration that names the upstream
	stop               func()
}

// startServers serves the fake upstream with its chain fixture in this process and, when
// binary is not empty, starts `pneumatube serve` in front of it. Both listen on loopback.
func startServers(ctx context.Context, binary, dir string, size upstreamSize, chatCatalogue bool) (*servers, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", loopback)
	if err != nil {
		return nil, fmt.Errorf("listening for the fake upstream: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", fakemcp.Handler(fakemcp.Options{Chain: true, ChainPad: size.chainPad, ExtraTools: size.extraTools, PageSize: toolPageSize, ChatCatalogue: chatCatalogue}))
	fake := &http.Server{Handler: mux, ReadHeaderTimeout: readHeaderLimit}
	// Serve returns when Close is called; a failure to accept shows as every run failing.
	go func() { _ = fake.Serve(ln) }()
	s := &servers{direct: "http://" + ln.Addr().String() + "/mcp", stop: func() { _ = fake.Close() }}

	s.config = filepath.Join(dir, "upstream-"+size.String()+".yaml")
	config := fmt.Sprintf("upstream:\n  name: demo\n  url: %s\n", s.direct)
	if err := os.WriteFile(s.config, []byte(config), 0o600); err != nil {
		s.stop()
		return nil, fmt.Errorf("writing the configuration: %w", err)
	}
	if binary == "" {
		return s, nil
	}
	if err := s.startPneumatube(ctx, binary, filepath.Join(dir, "serve-"+size.String()+".log")); err != nil {
		s.stop()
		return nil, err
	}
	return s, nil
}

func (s *servers) startPneumatube(ctx context.Context, binary, logPath string) error {
	address, err := freeAddress(ctx)
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("opening the server log: %w", err)
	}
	serveCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(serveCtx, binary, "serve", "--config", s.config, "--listen", address) //nolint:gosec // the operator names the binary; no shell
	cmd.Env = benchmarkServerEnv()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	if err := cmd.Start(); err != nil {
		cancel()
		return errors.Join(fmt.Errorf("starting pneumatube serve: %w", err), logFile.Close())
	}
	stopFake := s.stop
	s.stop = func() {
		cancel()
		// The server was told to stop, so how it exits says nothing about the measurements.
		_ = cmd.Wait()
		_ = logFile.Close()
		stopFake()
	}
	s.pneumatube = "http://" + address + "/mcp"
	return waitForListener(ctx, address)
}

// Keep the engine paths but let the generated file control the server configuration.
func benchmarkServerEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(name, config.EnvPrefix) && name != runner.DenoEnvVar && name != runner.PythonEnvVar
	})
}

// freeAddress asks the kernel for a loopback port that is free now.
func freeAddress(ctx context.Context) (string, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", loopback)
	if err != nil {
		return "", fmt.Errorf("finding a free port: %w", err)
	}
	address := ln.Addr().String()
	if err := ln.Close(); err != nil {
		return "", fmt.Errorf("releasing the port: %w", err)
	}
	return address, nil
}

func waitForListener(ctx context.Context, address string) error {
	ctx, cancel := context.WithTimeout(ctx, startLimit)
	defer cancel()
	var dialer net.Dialer
	for {
		conn, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("pneumatube serve did not listen on %s: %w", address, errors.Join(ctx.Err(), err))
		case <-time.After(startPoll):
		}
	}
}

// capture runs cmd with its standard output in a file and returns when it ends. cmd must have
// been made with ctx.
func capture(ctx context.Context, cmd *exec.Cmd, stdoutPath string, stderr io.Writer) (err error) {
	out, err := os.OpenFile(stdoutPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("opening the raw output: %w", err)
	}
	defer func() {
		if cerr := out.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("closing the raw output: %w", cerr)
		}
	}()
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	if err := cmd.Run(); err != nil {
		return errors.Join(fmt.Errorf("running %s: %w", filepath.Base(cmd.Path), err), ctx.Err())
	}
	return nil
}
