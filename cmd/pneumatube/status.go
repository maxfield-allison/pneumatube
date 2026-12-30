package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/config"
	"github.com/maxfield-allison/pneumatube/internal/health"
)

const statusUsage = `Usage: pneumatube status (--config <file> | --address <host:port>) [--json] [--timeout <duration>]

Asks a running server how it is doing and prints the answer: whether it is ready, the state of each
upstream, and the script slots in use and waiting. It reads GET /status from the server's metrics
listener, which --config finds in observability.metrics_listen; --address names the listener
directly and needs no configuration, which helps where the secrets the configuration reads are
not at hand. An address given with --address must be a numeric loopback address. A configuration
that sets observability.metrics_allow_remote may name any address; when it is a wildcard such as
0.0.0.0:9464 or [::]:9464 the command asks 127.0.0.1 on that port, which a command run on the
server's own host or in its container reaches. No credential is sent and none is printed.
Exit status: 0 when the server is ready, 1 when it is not ready or does not answer, 2 when the
command line or the configuration is wrong, which includes a configuration with no metrics listener.

`

// statusDefaultTimeout bounds the whole request of the status command.
const statusDefaultTimeout = 5 * time.Second

// statusMaxBytes bounds the answer the command will read.
const statusMaxBytes = 1 << 20

// statusCommand implements `pneumatube status`.
func statusCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, statusUsage); fs.PrintDefaults() }
	configPath := fs.String("config", "", "path of the YAML configuration file; its observability.metrics_listen is asked")
	address := fs.String("address", "", "the host:port of the metrics listener, instead of --config")
	asJSON := fs.Bool("json", false, "print the status as JSON instead of a table")
	timeout := fs.Duration("timeout", statusDefaultTimeout, "how long to wait for the server's answer")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if (*configPath == "") == (*address == "") || fs.NArg() != 0 || *timeout <= 0 {
		fmt.Fprintf(stderr, "pneumatube: status needs exactly one of --config <file> and --address <host:port>, a positive --timeout and no other arguments\n\n%s", statusUsage)
		return exitUsage
	}
	target, allowRemote := *address, false
	if *configPath != "" {
		cfg, err := config.Load(*configPath, nil)
		if err != nil {
			fmt.Fprintf(stderr, "pneumatube: status failed: %v\n", err)
			return exitUsage
		}
		if target = cfg.Observability.MetricsListen; target == "" {
			fmt.Fprintf(stderr, "pneumatube: status: %s sets no observability.metrics_listen, so a running server has no status endpoint to ask; "+
				"set it to a loopback address such as 127.0.0.1:9090 and restart the server\n", *configPath)
			return exitUsage
		}
		allowRemote = cfg.Observability.MetricsAllowRemote
		target = dialableListenAddress(target)
	}
	if err := checkStatusAddress(target, allowRemote); err != nil {
		fmt.Fprintf(stderr, "pneumatube: status: %v\n", err)
		return exitUsage
	}
	snapshot, err := fetchStatus(ctx, target, *timeout)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: status: %v\n", err)
		return exitCheckFailed
	}
	if *asJSON {
		printStatusJSON(stdout, snapshot)
	} else {
		printStatusTable(stdout, snapshot, time.Now())
	}
	if !snapshot.Ready {
		return exitCheckFailed
	}
	return exitOK
}

// dialableListenAddress turns the address a listener binds into one the command can dial from the
// same host: a wildcard (no host, 0.0.0.0 or [::]) becomes loopback on the same port, because the
// listener accepts connections there too. Any other address is returned as it is.
func dialableListenAddress(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return listen
}

// checkStatusAddress accepts a host:port with a port that can be dialed. The host must be numeric
// loopback unless allowRemote says the configuration put the listener elsewhere on purpose.
func checkStatusAddress(address string, allowRemote bool) error {
	if err := config.ValidateListen(address); err != nil {
		return err
	}
	host, port, _ := net.SplitHostPort(address)
	if n, _ := strconv.Atoi(port); n == 0 {
		return fmt.Errorf("%q names port 0, which no listener can be reached on; use the port the server reported at start", address)
	}
	if ip := net.ParseIP(host); !allowRemote && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("%q is not a numeric loopback address, which is where the metrics listener serves", address)
	}
	return nil
}

// fetchStatus reads /status from the listener and decodes it. A server that is not there, answers
// something else or sends too much is an error.
func fetchStatus(ctx context.Context, address string, timeout time.Duration) (health.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+health.PathStatus, nil)
	if err != nil {
		return health.Snapshot{}, fmt.Errorf("building the request: %w", err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return health.Snapshot{}, fmt.Errorf("no server answered at %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }() // a read-only body: nothing to flush
	if resp.StatusCode != http.StatusOK {
		return health.Snapshot{}, fmt.Errorf("%s answered HTTP %d for %s; is it the metrics listener of a pneumatube server?", address, resp.StatusCode, health.PathStatus)
	}
	var snapshot health.Snapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, statusMaxBytes)).Decode(&snapshot); err != nil {
		return health.Snapshot{}, fmt.Errorf("%s did not send a status that could be read: %w", address, err)
	}
	return snapshot, nil
}

func printStatusJSON(w io.Writer, snapshot health.Snapshot) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(snapshot) // a failed write to the terminal has no recovery
}

// printStatusTable writes the status for a person: the verdict, the upstreams, then the slots.
func printStatusTable(w io.Writer, s health.Snapshot, now time.Time) {
	if s.Ready {
		fmt.Fprintln(w, "ready")
	} else {
		fmt.Fprintf(w, "NOT READY: %s\n", s.Reason)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\nUPSTREAM\tSTATE\tFOR\tLAST OK\tCATALOGUE")
	for _, u := range s.Upstreams {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", u.Name, u.State, wholeDuration(u.ForSeconds), lastOK(u, now), catalogueText(u))
	}
	fmt.Fprintln(tw, "\nSLOTS\tIN USE\tLIMIT\tWAITING\tQUEUE LIMIT")
	fmt.Fprintf(tw, "all\t%d\t%d\t%d\t\n", s.Server.Slots.InUse, s.Server.Slots.Limit, s.Server.Slots.Waiting)
	for _, p := range s.Server.Profiles {
		fmt.Fprintf(tw, "profile %s\t%d\t%d\t%d\t%d\n", p.Name, p.InUse, p.Limit, p.Waiting, p.QueueLimit)
	}
	_ = tw.Flush() // writes to the terminal
	if s.Server.Draining {
		fmt.Fprintln(w, "\nthe server is shutting down and starts no new scripts")
	}
}

// wholeDuration writes a count of seconds as a duration, such as 2m5s.
func wholeDuration(seconds int64) string { return (time.Duration(seconds) * time.Second).String() }

// lastOK says how long ago a call last returned a result, or that none has.
func lastOK(u health.Upstream, now time.Time) string {
	if u.LastSuccess == nil {
		return "never"
	}
	return wholeDuration(max(int64(now.Sub(*u.LastSuccess)/time.Second), 0)) + " ago"
}

// catalogueText summarizes the tool list: how many tools, how old, and whether the last refresh failed.
func catalogueText(u health.Upstream) string {
	c := u.Catalogue
	var parts []string
	parts = append(parts, fmt.Sprintf("%d tools", c.Tools))
	if c.AgeSeconds != nil {
		parts = append(parts, "refreshed "+wholeDuration(*c.AgeSeconds)+" ago")
	}
	if c.Stale && c.LastRefresh != nil {
		parts = append(parts, "last refresh failed ("+c.LastRefresh.Failure+")")
	}
	return strings.Join(parts, ", ")
}
