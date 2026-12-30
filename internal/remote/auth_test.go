package remote

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/runner"
	"github.com/maxfield-allison/pneumatube/internal/secret"
)

func TestRunnerProofExpiresWithItsConnection(t *testing.T) {
	key := secret.New("fixture-runner-key")
	service := &Service{secret: key, maxFrame: DefaultMaxFrameBytes, log: slog.New(slog.DiscardHandler)}
	dispatcherNonce := make([]byte, sha256.Size)

	// Complete a handshake, retaining the proof generated for the first service challenge.
	first, readFirst := handshakeAttempt(t, service, dispatcherNonce)
	valid := authFrame{Type: frameAuthProof, Proof: proof(key, "dispatcher", dispatcherNonce, first.Challenge)}
	if answer := readFirst(valid); answer.Type != frameAuthVerified {
		t.Fatalf("first handshake type = %q, want auth_verified", answer.Type)
	}

	_, readSecond := handshakeAttempt(t, service, dispatcherNonce)
	if answer := readSecond(valid); answer.Type != frameFailed || answer.Code != codeAuthMismatch {
		t.Fatalf("old proof returned type %q and code %q, want failed/auth_mismatch", answer.Type, answer.Code)
	}
}

func handshakeAttempt(t *testing.T, service *Service, nonce []byte) (authFrame, func(authFrame) authFrame) {
	t.Helper()
	dispatcher, peer := net.Pipe()
	t.Cleanup(func() { closeQuietly(dispatcher) })
	go func() {
		defer closeQuietly(peer)
		service.handle(t.Context(), peer)
	}()
	w := &frameWriter{conn: dispatcher}
	r := newLineReader(dispatcher, DefaultMaxFrameBytes)
	if err := dispatcher.SetReadDeadline(time.Now().Add(authTimeout)); err != nil {
		t.Fatal(err)
	}
	exchange := func(frame authFrame) authFrame {
		t.Helper()
		if err := w.write(frame); err != nil {
			t.Fatal(err)
		}
		answer, err := readAuth(r)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	first := exchange(authFrame{Type: frameAuthHello, Challenge: nonce})
	if first.Type != frameAuthChallenge || len(first.Challenge) != sha256.Size {
		t.Fatalf("challenge type = %q, bytes = %d", first.Type, len(first.Challenge))
	}
	return first, exchange
}

type fixedExecutor struct{}

func (fixedExecutor) Execute(_ context.Context, _ runner.Request) (runner.Result, error) {
	return runner.Result{OK: true, Value: json.RawMessage("42")}, nil
}

func TestLegacyDispatcherExecutesWithoutAuthFrames(t *testing.T) {
	dispatcher, peer := net.Pipe()
	defer closeQuietly(dispatcher)
	s, err := NewService(fixedExecutor{}, ServiceConfig{})
	if err != nil {
		t.Fatal(err)
	}
	go s.handle(t.Context(), peer)
	if err := dispatcher.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(dispatcher, `{"t":"execute","v":1,"language":"typescript","code":"return 42;"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(dispatcher).ReadBytes('\n')
	var reply serviceFrame
	if err != nil || json.Unmarshal(line, &reply) != nil || reply.Type != "done" ||
		reply.Result == nil || !reply.Result.OK || string(reply.Result.Value) != "42" {
		t.Fatalf("legacy reply = %q, err %v", line, err)
	}
}

func TestDispatcherStartsUnauthenticatedExecutionWithLegacyFrame(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(ln)
	client, err := NewClient(ClientConfig{Addr: ln.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	type legacyResult struct {
		request string
		err     error
	}
	request := make(chan legacyResult, 1)
	go func() {
		peer, acceptErr := ln.Accept()
		if acceptErr != nil {
			request <- legacyResult{err: acceptErr}
			return
		}
		defer closeQuietly(peer)
		line, readErr := bufio.NewReader(peer).ReadString('\n')
		request <- legacyResult{line, readErr}
		if readErr == nil {
			_, _ = io.WriteString(peer, "{\"t\":\"done\",\"result\":{\"ok\":true,\"result\":42}}\n")
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	result, err := client.Execute(ctx, runner.Request{Language: runner.TypeScript, Code: "return 42;"})

	if err != nil || !result.OK || string(result.Value) != "42" {
		t.Fatalf("execution = %+v, %v", result, err)
	}
	first := <-request
	var frame struct {
		Type    string `json:"t"`
		Version int    `json:"v"`
		Code    string `json:"code"`
	}
	if first.err != nil || json.Unmarshal([]byte(first.request), &frame) != nil ||
		frame.Type != "execute" || frame.Version != 1 || frame.Code != "return 42;" {
		t.Fatalf("legacy request = %q, err %v", first.request, first.err)
	}
}

func TestDispatcherQueuesCallsUntilCanceledHandlerReturns(t *testing.T) {
	dispatcher, peer := net.Pipe()
	defer closeQuietly(dispatcher)
	defer closeQuietly(peer)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := peer.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	started := make(chan int, 4)
	firstCanceled := make(chan struct{})
	releaseFirst := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseFirst) })
	req := runner.Request{
		Functions: []string{"work"},
		Limits:    runner.Limits{MaxParallelCalls: 1, MaxCalls: 4},
		Handler: func(ctx context.Context, seq int, _ string, _ json.RawMessage) (json.RawMessage, error) {
			started <- seq
			if seq == 1 {
				<-ctx.Done()
				close(firstCanceled)
				<-releaseFirst
			}
			return json.RawMessage("1"), nil
		},
	}
	s := newClientSession(ctx, &frameWriter{conn: dispatcher}, req, req.Limits.WithDefaults())
	defer func() {
		release()
		closeQuietly(peer)
		s.cancelAll()
		s.calls.Wait()
	}()
	answers := make(chan clientFrame, 4)
	go func() {
		defer close(answers)
		decoder := json.NewDecoder(peer)
		for {
			var answer clientFrame
			if err := decoder.Decode(&answer); err != nil {
				return
			}
			answers <- answer
		}
	}()
	wantStart := func(want int) {
		t.Helper()
		select {
		case seq := <-started:
			if seq != want {
				t.Fatalf("started %d, want %d", seq, want)
			}
		case <-ctx.Done():
			t.Fatalf("call %d never started", want)
		}
	}

	s.startCall(serviceFrame{ID: 1, Seq: 1, Name: "work"})
	wantStart(1)
	for seq := 2; seq <= 4; seq++ {
		s.startCall(serviceFrame{ID: seq, Seq: seq, Name: "work"})
	}
	s.cancelCall(2, "")
	s.cancelCall(1, reasonCallDeadline)
	select {
	case <-firstCanceled:
	case <-ctx.Done():
		t.Fatal("running call never received its cancellation")
	}
	select {
	case seq := <-started:
		t.Fatalf("call %d started while call 1 still held the slot", seq)
	case answer := <-answers:
		t.Fatalf("unexpected response while all calls are queued or canceled: %+v", answer)
	case <-time.After(100 * time.Millisecond): // long enough for a call that did not wait to start
	}
	release()
	wantStart(3)
	wantStart(4)
	for range 2 {
		if answer := <-answers; !answer.OK || (answer.ID != 3 && answer.ID != 4) {
			t.Fatalf("queued call answer = %+v, want success for call 3 or 4", answer)
		}
	}
}

func TestAuthenticatedDispatcherRefusesAServiceWithoutASecret(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(ln)
	s, err := NewService(fixedExecutor{}, ServiceConfig{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		peer, acceptErr := ln.Accept()
		if acceptErr == nil {
			s.handle(ctx, peer)
		}
	}()
	client, err := NewClient(ClientConfig{Addr: ln.Addr().String(), Secret: secret.New("fixture-runner-key")})
	if err != nil {
		t.Fatal(err)
	}

	_, err = client.Execute(ctx, runner.Request{Language: runner.TypeScript, Code: "return 42;"})

	const want = "runner service unavailable: runner authentication required: the runner service has no shared secret or does not support authentication"
	if err == nil || err.Error() != want {
		t.Fatalf("execution error = %v, want %q", err, want)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("service did not close refused connection")
	}
}

func TestAFailedWriteClosesTheConnection(t *testing.T) {
	near, far := net.Pipe()
	defer closeQuietly(near)
	defer closeQuietly(far)
	if err := far.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	w := &frameWriter{conn: near, deadline: time.Now().Add(20 * time.Millisecond)}

	err := w.write(clientFrame{Type: framePing}) // nobody reads it
	if err == nil {
		t.Fatal("a write that nobody reads succeeded")
	}
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("reading the other end after the failed write = %v, want EOF", err)
	}
}
