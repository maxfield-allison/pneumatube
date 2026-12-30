package runner

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fakeCPythonImage = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// This fixture emulates only the Docker CLI protocol. It never contacts Docker, starts a
// container, or executes script source. All messages and outcomes are handwritten here.
const fakeDockerPython = `#!/usr/bin/python3
import json,os,sys,time
from pathlib import Path
args=sys.argv[1:]
assert args[:2]==['--host','unix:///var/run/docker.sock']
assert args[2]=='--config'
config=Path(args[3]);args=args[4:]
assert 'DOCKER_HOST' not in os.environ and 'DOCKER_CONTEXT' not in os.environ
with (config/'commands').open('a') as log:log.write(json.dumps(args)+'\n')
mode=(config.parent/'mode').read_text()
if args[0]=='info':
 print(json.dumps({'runsc':{'path':'runsc'}} if mode!='no-runtime' else {'runc':{'path':'runc'}}))
elif args[:2]==['image','inspect']:print(json.dumps({'Id':args[-1],'Config':{'Volumes':{}}}))
elif args[0]=='create':
 (config/'workload').write_text(args[args.index('--name')+1]);print('fixture-container-id')
elif args[0]=='start':
 init=json.loads(sys.stdin.readline());assert 'nonce' not in init and set(init)=={'language','code','functions','limits'}
 def send(x): print(json.dumps(x),flush=True)
 if mode=='pre-ready':send({'t':'call','id':1,'name':'lookup','args':'{}','big':False})
 elif mode=='bad-json': print('not json',flush=True)
 elif mode=='hang':time.sleep(30)
 else:
  send({'t':'ready'})
  if mode=='cancel':
   send({'t':'call','id':1,'name':'lookup','args':'{}','big':False})
   time.sleep(30)
  elif mode=='large-args':
   send({'t':'call','id':1,'name':'lookup','args':json.dumps({'value':'x'*(1<<20)}),'big':False})
   reply=json.loads(sys.stdin.readline());assert reply['ok']==False
   send({'t':'done','result':'42','cut':False})
  elif mode=='call':
   send({'t':'call','id':1,'name':'lookup','args':'{"value":21}','big':False})
   reply=json.loads(sys.stdin.readline());assert reply=={'t':'ret','id':1,'ok':True,'value':42}
   send({'t':'done','result':'42','cut':False})
  else:send({'t':'done','result':'42','cut':False})
elif args[:2]==['container','rm']:
 if mode=='cleanup-fails':sys.exit(1)
 (config/'workload').unlink(missing_ok=True)
elif args[:2]==['container','ls']:
 if (config/'workload').exists():print((config/'workload').read_text())
else:sys.exit(2)
`

func fakeCPython(t *testing.T, mode string) *Supervisor {
	t.Helper()
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("trusted fixture requires system python3")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	docker := filepath.Join(dir, "fake-docker")
	if err := os.WriteFile(docker, []byte(fakeDockerPython), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := prepareCPythonDocker(fakeCPythonImage, docker, dir)
	if err != nil {
		t.Fatal(err)
	}
	// Startup includes spawning the fake CLI for both create and start.
	return &Supervisor{dir: dir, launchers: map[Engine]*launcher{EnginePython: l}, startupTimeout: 5 * time.Second, log: slog.New(slog.DiscardHandler)}
}

func TestCPythonAdapterIsolationAndReply(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://untrusted.invalid:2375")
	t.Setenv("DOCKER_CONTEXT", "foreign")
	s := fakeCPython(t, "call")
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "preserved")
	var calls atomic.Int64
	result, err := s.Execute(ctx, Request{Language: Python, Code: "trusted fixture only", Functions: []string{"lookup"}, Handler: func(ctx context.Context, seq int, name string, args json.RawMessage) (json.RawMessage, error) {
		if ctx.Value(contextKey{}) != "preserved" || seq != 1 || name != "lookup" || string(args) != `{"value":21}` {
			t.Error("handler lost validated call/context")
		}
		calls.Add(1)
		return json.RawMessage(`42`), nil
	}})
	if err != nil || !result.OK || string(result.Value) != "42" || calls.Load() != 1 {
		t.Fatalf("result=%+v err=%v calls=%d", result, err, calls.Load())
	}
	if got := s.Languages(); len(got) != 1 || got[0] != Python {
		t.Fatalf("languages: %v", got)
	}
	commands, err := os.ReadFile(filepath.Join(s.dir, "docker-empty", "commands"))
	if err != nil {
		t.Fatal(err)
	}
	var create []string
	for _, line := range strings.Split(strings.TrimSpace(string(commands)), "\n") {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		if args[0] == "create" {
			create = args
		}
	}
	joined := strings.Join(create, " ")
	for _, required := range []string{"--runtime=runsc", "--network=none", "--read-only", "--security-opt=no-new-privileges:true", "--cap-drop=ALL", "--user=65532:65532", "--pids-limit=64", "--memory=384m", "--memory-swap=384m", "--cpus=2", "--pull=never", fakeCPythonImage} {
		if !strings.Contains(joined, required) {
			t.Errorf("missing %s in %s", required, joined)
		}
	}
	if strings.Contains(joined, "--volume") || strings.Contains(joined, "--mount") || strings.Contains(joined, "--env") {
		t.Fatalf("unexpected host capability: %s", joined)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "docker-empty", "workload")); !os.IsNotExist(err) {
		t.Fatalf("workload not removed: %v", err)
	}
}

func TestCPythonRefusesOversizedArguments(t *testing.T) {
	s := fakeCPython(t, "large-args")
	var calls atomic.Int64
	result, err := s.Execute(context.Background(), Request{Language: Python, Code: "trusted fixture only", Functions: []string{"lookup"}, Handler: func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
		calls.Add(1)
		return json.RawMessage(`42`), nil
	}})
	if err != nil || !result.OK || calls.Load() != 0 || len(result.Calls) != 1 || result.Calls[0].Outcome != OutcomeRefused {
		t.Fatalf("oversized arguments reached handler: result=%+v err=%v calls=%d", result, err, calls.Load())
	}
}

func TestCPythonSelectionRejectsAmbiguity(t *testing.T) {
	for _, cfg := range []Config{{CPythonImage: "guest:latest"}, {CPythonImage: fakeCPythonImage, Engines: []Engine{EngineDeno}}, {CPythonImage: fakeCPythonImage, PythonPath: "/not/used"}} {
		if s, err := New(cfg); err == nil {
			_ = s.Close()
			t.Fatal("invalid/ambiguous CPython selection accepted")
		}
	}
}

func TestCPythonAdapterFailureCleanup(t *testing.T) {
	for _, mode := range []string{"pre-ready", "bad-json", "hang", "cancel", "cleanup-fails"} {
		t.Run(mode, func(t *testing.T) {
			s := fakeCPython(t, mode)
			ctx := context.Background()
			req := Request{Language: Python, Code: "trusted fixture only"}
			if mode == "cancel" {
				// Cancel after the guest is ready, never while create is still running.
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				req.Functions = []string{"lookup"}
				req.Handler = func(context.Context, int, string, json.RawMessage) (json.RawMessage, error) {
					cancel()
					return json.RawMessage(`null`), nil
				}
			}
			result, err := s.Execute(ctx, req)
			if err != nil || result.OK || result.Error == nil {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if mode == "cancel" && result.Error.Type != ErrTypeCanceled {
				t.Fatalf("expected cancellation after startup, got %+v", result.Error)
			}
			if (mode == "pre-ready" || mode == "bad-json") && !strings.Contains(result.Error.Message, "invalid CPython guest protocol") {
				t.Fatalf("expected a rejected guest frame, got %+v", result.Error)
			}
			if mode == "hang" && !strings.Contains(result.Error.Message, "did not start") {
				t.Fatalf("expected startup timeout, got %+v", result.Error)
			}
			if mode != "cleanup-fails" {
				if _, err := os.Stat(filepath.Join(s.dir, "docker-empty", "workload")); !os.IsNotExist(err) {
					t.Fatalf("workload remains: %v", err)
				}
			}
			if mode == "cleanup-fails" && !strings.Contains(result.Error.Message, "cleanup") {
				t.Fatalf("cleanup failure hidden: %+v", result)
			}
		})
	}
}

func TestCPythonFailsClosedWithoutRunsc(t *testing.T) {
	dir := t.TempDir()
	docker := filepath.Join(dir, "fake-docker")
	if err := os.WriteFile(docker, []byte(fakeDockerPython), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("no-runtime"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareCPythonDocker(fakeCPythonImage, docker, dir); err == nil || !strings.Contains(err.Error(), "no fallback") {
		t.Fatalf("missing runsc accepted: %v", err)
	}
}

func TestStrictGuestFrames(t *testing.T) {
	for _, line := range []string{`null`, `[]`, `not json`, `{"t":"ready","t":"ready"}`, `{"t":"ready","n":"forged"}`, `{"t":"call","id":1,"name":"lookup","args":"{}","big":false}`, `{"t":"ready","x":null}`, `{"t":"unknown"}`} {
		state := &guestFrameState{maxFrames: 10}
		if _, err := state.decode([]byte(line), "outer nonce"); err == nil {
			t.Errorf("accepted %s", line)
		}
	}
	var ignored atomic.Int64
	for _, line := range []string{strings.Repeat("x", 100) + "\n", `{"t":"ready"}`} {
		reader := newFrameReader(strings.NewReader(line), "outer nonce", 32, &ignored)
		reader.guest = &guestFrameState{maxFrames: 10}
		if _, err := reader.next(); err == nil {
			t.Errorf("accepted oversized/partial line %q", line)
		}
	}
}
