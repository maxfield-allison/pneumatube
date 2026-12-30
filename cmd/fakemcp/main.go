// Command fakemcp serves the bundled fake MCP server over streamable HTTP, for trying
// Pneumatube without a real upstream. It is a development aid, not part of the product.
//
//	go run ./cmd/fakemcp -addr 127.0.0.1:8099
//	# then set upstream.url to http://127.0.0.1:8099/mcp in a configuration file
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/fakemcp"
)

const (
	defaultAddr     = "127.0.0.1:8099"
	readHeaderLimit = 10 * time.Second
	shutdownGrace   = 3 * time.Second
)

func main() {
	if err := serve(); err != nil {
		fmt.Fprintf(os.Stderr, "fakemcp: %v\n", err)
		os.Exit(1)
	}
}

func serve() error {
	addr := flag.String("addr", defaultAddr, "address to listen on (loopback by default)")
	header := flag.String("require-header", "", "optional NAME=VALUE; requests without it get 401")
	inventory := flag.Bool("proxmox-inventory", false, "add synthetic Proxmox inventory tools")
	chain := flag.Bool("chain", false, "add the ten dependent lookups of the chain fixture (alert to on-call person)")
	chainPad := flag.Int("chain-pad", 0, "with -chain, give each record about this many bytes of recent events")
	extra := flag.Int("extra-tools", 0, "with -chain, add this many further tools")
	page := flag.Int("page-size", 0, "tools per page of the tool list")
	flag.Parse()

	if *extra < 0 || *extra > fakemcp.MaxExtraTools() || *page < 0 {
		return fmt.Errorf("-extra-tools must be in [0, %d] and -page-size must be non-negative", fakemcp.MaxExtraTools())
	}
	handler := fakemcp.Handler(fakemcp.Options{
		ProxmoxInventory: *inventory, Chain: *chain, ChainPad: *chainPad, ExtraTools: *extra, PageSize: *page,
	})
	if *header != "" {
		name, value, ok := strings.Cut(*header, "=")
		if !ok || name == "" {
			return errors.New("-require-header must look like NAME=VALUE")
		}
		handler = fakemcp.RequireHeader(name, value, handler)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", handler)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", *addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "fakemcp: serving http://%s/mcp\n", ln.Addr())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: readHeaderLimit}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx) // best effort on the way out
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
