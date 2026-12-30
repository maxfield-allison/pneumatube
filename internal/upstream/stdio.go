package upstream

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const stdioWriteTimeout = 10 * time.Second

// stdioTransport owns one directly started operator-selected executable. Its
// connection closes the whole process group whenever the SDK ends the session.
type stdioTransport struct{ connection *stdioConnection }

func (t *stdioTransport) Connect(context.Context) (mcp.Connection, error) {
	return t.connection, nil
}

type stdioConnection struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	reader  *bufio.Reader
	limit   int

	writeMu  sync.Mutex
	close    sync.Once
	overflow atomic.Bool
}

func checkTransport(opts Options) error {
	if (opts.URL == "") == (len(opts.Command) == 0) {
		return errors.New("upstream: give exactly one URL or Command")
	}
	if len(opts.Command) == 0 {
		return nil
	}
	if !filepath.IsAbs(opts.Command[0]) {
		return errors.New("upstream: Command executable must be an absolute path")
	}
	if len(opts.Headers) != 0 {
		return errors.New("upstream: Headers cannot be combined with Command")
	}
	return nil
}

func startStdio(argv []string, limit int) (*stdioConnection, error) {
	// The session owns this process until Close. A successful connect context
	// ends after the handshake, so it cannot own the process's lifetime.
	command := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:gosec // executable and argv are the operator's explicit upstream configuration
	command.Env = []string{}                                                   // a subprocess receives no dispatcher credentials or ambient variables
	command.Stderr = io.Discard                                                // drain without retaining or logging upstream-controlled text
	command.WaitDelay = time.Second
	stdioOwnProcessGroup(command)
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, errors.New("could not open the upstream input pipe")
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, errors.New("could not open the upstream output pipe")
	}
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, errors.New("could not start the upstream executable")
	}
	return &stdioConnection{
		command: command, stdin: stdin, stdout: stdout,
		reader: bufio.NewReaderSize(stdout, 4096), limit: limit,
	}, nil
}

func (c *stdioConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	var line []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		chunk, err := c.reader.ReadSlice('\n')
		length := len(line) + len(chunk)
		if length > c.limit+1 {
			c.overflow.Store(true)
			return nil, errResponseTooLarge
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			line = line[:len(line)-1]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			if len(line) > c.limit {
				c.overflow.Store(true)
				return nil, errResponseTooLarge
			}
			message, decodeErr := jsonrpc.DecodeMessage(line)
			if decodeErr != nil {
				return nil, errors.New("invalid JSON-RPC from the stdio upstream")
			}
			return message, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case len(line) > 0 && errors.Is(err, io.EOF):
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

func (c *stdioConnection) Write(ctx context.Context, message jsonrpc.Message) error {
	data, err := jsonrpc.EncodeMessage(message)
	if err != nil {
		return errors.New("could not encode a request for the stdio upstream")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	// Once a frame starts, it must reach the child intact. A stopped pipe is a
	// transport failure, but cancellation of an individual call does not close it.
	timer := time.AfterFunc(stdioWriteTimeout, func() { _ = c.Close() })
	defer timer.Stop()
	_, err = c.stdin.Write(append(data, '\n'))
	return err
}

func (c *stdioConnection) Close() error {
	c.close.Do(func() {
		_ = c.stdin.Close()
		_ = c.stdout.Close()
		stdioKillProcessGroup(c.command)
		_ = c.command.Wait() // the owned upstream is deliberately stopped on every session close
	})
	return nil
}

func (c *stdioConnection) SessionID() string { return "" }

func (c *Client) dialStdio(ctx context.Context) (*mcp.ClientSession, error) {
	connection, err := startStdio(c.opts.Command, c.opts.MaxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("connecting to the upstream %q: %w", c.opts.Name, err)
	}
	var options *mcp.ClientOptions
	if c.opts.OnToolsChanged != nil {
		options = &mcp.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { c.opts.OnToolsChanged() },
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: clientImplementationName, Version: c.opts.ClientVersion}, options)
	connectCtx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	defer cancel()
	session, err := client.Connect(connectCtx, &stdioTransport{connection: connection}, nil)
	if err != nil {
		_ = connection.Close()
		return nil, fmt.Errorf("connecting to the upstream %q: stdio handshake failed", c.opts.Name)
	}
	c.stdio = connection
	return session, nil
}
