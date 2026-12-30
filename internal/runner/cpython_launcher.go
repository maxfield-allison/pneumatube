package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
	"unicode/utf8"
)

const dockerCommandTimeout = 10 * time.Second
const dockerSocket = "unix:///var/run/docker.sock"

var imageIDPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type cpythonLauncher struct{ docker, config, image string }

func prepareCPython(image, dir string) (*launcher, error) {
	if !imageIDPattern.MatchString(image) {
		return nil, errors.New("CPython image must be a local sha256 image ID (64 lowercase hex digits)")
	}
	var docker string
	for _, path := range []string{"/usr/bin/docker", "/usr/local/bin/docker"} {
		if isExecutableFile(path) {
			docker = path
			break
		}
	}
	if docker == "" {
		return nil, errors.New("CPython requires a trusted Docker CLI at /usr/bin/docker or /usr/local/bin/docker")
	}
	// Fixed system paths are the administrator-controlled trust root. Never consult PATH,
	// DOCKER_HOST, a user context, or an environment-selected executable.
	resolved, err := filepath.EvalSymlinks(docker)
	if err != nil {
		return nil, fmt.Errorf("resolving Docker CLI: %w", err)
	}
	root, err := os.Stat("/")
	if err != nil {
		return nil, err
	}
	rootOwner, ok := root.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("cannot verify Docker system path ownership")
	}
	for path := resolved; ; path = filepath.Dir(path) {
		info, statErr := os.Stat(path)
		if statErr != nil {
			return nil, statErr
		}
		owner, owned := info.Sys().(*syscall.Stat_t)
		if !owned || owner.Uid != rootOwner.Uid || info.Mode().Perm()&0o022 != 0 {
			return nil, errors.New("docker CLI and its parent directories must have root ownership and no group/other write access")
		}
		if path == "/" {
			break
		}
	}
	return prepareCPythonDocker(image, resolved, dir)
}

// prepareCPythonDocker is split out for harmless fake-command integration tests. Production
// callers can only reach it through the fixed-path selection above.
func prepareCPythonDocker(image, docker, dir string) (*launcher, error) {
	config := filepath.Join(dir, "docker-empty")
	if err := os.Mkdir(config, 0o700); err != nil {
		return nil, fmt.Errorf("creating private Docker config: %w", err)
	}
	c := &cpythonLauncher{docker: docker, config: config, image: image}
	ctx, cancel := context.WithTimeout(context.Background(), dockerCommandTimeout)
	defer cancel()
	out, err := c.command(ctx, "info", "--format", "{{json .Runtimes}}")
	if err != nil {
		return nil, fmt.Errorf("checking Docker runsc runtime: %w", err)
	}
	var runtimes map[string]struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(out, &runtimes) != nil || filepath.Base(runtimes["runsc"].Path) != "runsc" {
		return nil, errors.New("docker must register the runsc runtime; no fallback is allowed")
	}
	out, err = c.command(ctx, "image", "inspect", "--format", "{{json .}}", image)
	var inspected struct {
		ID     string `json:"Id"`
		Config struct {
			Volumes map[string]json.RawMessage `json:"Volumes"`
		} `json:"Config"`
	}
	if err != nil || json.Unmarshal(out, &inspected) != nil || inspected.ID != image {
		return nil, errors.New("CPython image ID must already be present locally")
	}
	if len(inspected.Config.Volumes) > 0 {
		return nil, errors.New("CPython guest image must not declare volumes")
	}
	return &launcher{engine: EngineCPython, container: c}, nil
}

func (c *cpythonLauncher) cmd(ctx context.Context, args ...string) *exec.Cmd {
	args = append([]string{"--host", dockerSocket, "--config", c.config}, args...)
	cmd := exec.CommandContext(ctx, c.docker, args...) //nolint:gosec // fixed administrator-controlled Docker path; all CLI arguments are fixed or validated
	cmd.Env = []string{}
	cmd.Dir = c.config
	cmd.Stderr = io.Discard
	cmd.WaitDelay = readerDrainTimeout
	ownProcessGroup(cmd)
	cmd.Cancel = func() error { killProcessGroup(cmd); return nil }
	return cmd
}

type cappedDockerOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *cappedDockerOutput) Write(p []byte) (int, error) {
	n := len(p)
	room := (64 << 10) - b.Len()
	if len(p) > room {
		b.overflow = true
		p = p[:room]
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}

func (c *cpythonLauncher) command(ctx context.Context, args ...string) ([]byte, error) {
	cmd := c.cmd(ctx, args...)
	out := new(cappedDockerOutput)
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("docker command failed: %w", err)
	}
	if out.overflow {
		return nil, errors.New("docker command output exceeded 64 KiB")
	}
	return out.Bytes(), nil
}

func (e *execution) startCPython(ctx context.Context) (io.Reader, error) {
	if len(e.initMsg.Code) > 1<<20 || e.lim.MaxHeapMiB > 1024 || e.lim.MaxResultBytes > MaxOutputLimitBytes || e.lim.MaxLogBytes > MaxOutputLimitBytes || e.lim.MaxCalls > 1_000_000 || e.lim.WallTime > time.Hour {
		return nil, fmt.Errorf("%w: CPython limits exceed supported guest bounds", ErrInvalidRequest)
	}
	nameNonce, err := newNonce()
	if err != nil {
		return nil, err
	}
	e.workload = "pneumatube-cpython-" + nameNonce
	c := e.l.container
	createCtx, cancel := context.WithTimeout(ctx, min(dockerCommandTimeout, e.s.startupTimeout))
	defer cancel()
	memory := strconv.Itoa(e.lim.MaxHeapMiB+128) + "m"
	e.createUncertain = true
	_, err = c.command(createCtx, "create", "--name", e.workload, "--pull=never", "--runtime=runsc", "--network=none", "--read-only", "--security-opt=no-new-privileges:true", "--cap-drop=ALL", "--user=65532:65532", "--pids-limit=64", "--memory="+memory, "--memory-swap="+memory, "--cpus=2", "--ulimit=nofile=128:128", "--ulimit=core=0:0", "--ipc=none", "--workdir=/tmp", "--no-healthcheck", "--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=64m,mode=1777", "--log-driver=none", "--interactive", "--entrypoint=/usr/bin/python3", c.image, "-I", "-u", "/opt/pneumatube/guest.py")
	if err != nil {
		return nil, fmt.Errorf("creating isolated CPython workload: %w", err)
	}
	e.createUncertain = false
	e.cmd = c.cmd(e.handlerCtx, "start", "--attach", "--interactive", e.workload)
	e.cmd.Stderr = e.stderr
	stdin, err := e.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := e.cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	e.stdin = stdin
	if err = e.cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("attaching isolated CPython workload: %w", err)
	}
	return stdout, nil
}

func (e *execution) cleanupCPython() error {
	if e.workload == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerCommandTimeout)
	defer cancel()
	c := e.l.container
	_, removeErr := c.command(ctx, "container", "rm", "--force", "--volumes", e.workload)
	out, checkErr := c.command(ctx, "container", "ls", "--all", "--filter", "name=^/"+e.workload+"$", "--format", "{{.Names}}")
	if checkErr != nil || len(bytes.TrimSpace(out)) != 0 || e.createUncertain && removeErr != nil {
		return fmt.Errorf("CPython workload %s cleanup could not be verified: %w", e.workload, errors.Join(removeErr, checkErr, errors.New("workload may remain or create may still be pending")))
	}
	e.workload = ""
	return nil
}

// guestFrameState validates the unauthenticated workload stream before any frame enters the
// existing supervisor. An outer nonce is supplied here, never disclosed to the workload.
type guestFrameState struct {
	ready                    bool
	seen                     map[int]bool
	frames, maxFrames, total int
}

func (g *guestFrameState) decode(line []byte, nonce string) (frame, error) {
	g.frames++
	g.total += len(line)
	if g.frames > g.maxFrames || g.total > 64<<20 {
		return frame{}, errors.New("CPython guest output budget exceeded")
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(line) || json.Unmarshal(line, &fields) != nil || fields == nil {
		return frame{}, errors.New("invalid CPython guest object")
	}
	// Unmarshal alone accepts duplicate keys. Reject them before interpreting control data.
	decoder := json.NewDecoder(bytes.NewReader(line))
	if _, err := decoder.Token(); err != nil {
		return frame{}, err
	}
	keys := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return frame{}, err
		}
		key, ok := token.(string)
		if !ok || keys[key] {
			return frame{}, errors.New("duplicate CPython guest field")
		}
		keys[key] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return frame{}, err
		}
	}
	var f frame
	if json.Unmarshal(line, &f) != nil {
		return frame{}, errors.New("invalid CPython guest field types")
	}
	var required []string
	switch f.Type {
	case frameReady:
		required = []string{"t"}
		if g.ready {
			return frame{}, errors.New("duplicate guest ready")
		}
		g.ready = true
	case frameLog:
		required = []string{"t", "x"}
	case frameCall:
		required = []string{"t", "id", "name", "args", "big"}
		if f.ID != len(g.seen)+1 || g.seen[f.ID] || f.Big && f.Args != "" {
			return frame{}, errors.New("invalid or duplicate guest call ID")
		}
		if g.seen == nil {
			g.seen = map[int]bool{}
		}
		g.seen[f.ID] = true
	case frameDone:
		required = []string{"t", "result", "cut"}
	case frameError:
		required = []string{"t", "etype", "message", "line"}
		if len(f.Message) > 4096 || len(f.ErrType) > 128 || f.Line < 0 {
			return frame{}, errors.New("invalid guest error")
		}
	default:
		return frame{}, errors.New("unknown CPython guest frame")
	}
	if !g.ready && f.Type != frameError {
		return frame{}, errors.New("CPython guest frame before ready")
	}
	if len(fields) != len(required) {
		return frame{}, errors.New("unexpected CPython guest fields")
	}
	for _, key := range required {
		if raw, ok := fields[key]; !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return frame{}, errors.New("missing CPython guest field")
		}
	}
	f.Nonce = nonce
	return f, nil
}
