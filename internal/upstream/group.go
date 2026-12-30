package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// NamespaceSeparator separates the configured upstream name from its tool name.
const NamespaceSeparator = "__"

// Group routes a catalogue across one or more MCP sessions. A single `upstream` keeps its tool
// names unqualified.
type Group struct {
	namespaced bool
	names      []string
	clients    map[string]*Client
}

// ConnectGroup opens the selected sessions, closing any earlier ones if an open fails.
func ConnectGroup(ctx context.Context, opts []Options, namespaced bool) (*Group, error) {
	if len(opts) == 0 || (!namespaced && len(opts) != 1) {
		return nil, errors.New("invalid number of upstreams")
	}
	g := &Group{namespaced: namespaced, clients: make(map[string]*Client, len(opts))}
	for _, option := range opts {
		if _, exists := g.clients[option.Name]; exists || (namespaced && (option.Name == "" || strings.Contains(option.Name, NamespaceSeparator))) {
			return nil, errors.Join(errors.New("invalid upstream namespace"), g.Close())
		}
		c, err := Connect(ctx, option)
		if err != nil {
			return nil, errors.Join(err, g.Close())
		}
		g.clients[option.Name] = c
		g.names = append(g.names, option.Name)
	}
	sort.Strings(g.names)
	return g, nil
}

// Names returns the open source names in stable order.
func (g *Group) Names() []string { return append([]string(nil), g.names...) }

// ServerInfo returns the initialization information for an open source.
func (g *Group) ServerInfo(source string) (string, string) { return g.clients[source].ServerInfo() }

// ListTools reads a complete catalogue. Callers can keep their prior catalogue on error.
func (g *Group) ListTools(ctx context.Context) ([]Tool, []Skip, error) {
	if !g.namespaced {
		return g.clients[g.names[0]].ListTools(ctx)
	}
	var tools []Tool
	var skips []Skip
	for _, name := range g.names {
		list, dropped, err := g.clients[name].ListTools(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("upstream %q: %w", name, err)
		}
		if len(tools)+len(list) > MaxTools {
			return nil, nil, fmt.Errorf("upstream group exceeds %d tools", MaxTools)
		}
		for _, t := range list {
			t.Source = name
			t.Name = name + NamespaceSeparator + t.Name
			tools = append(tools, t)
		}
		for _, skip := range dropped {
			skip.Tool = name + NamespaceSeparator + skip.Tool
			skips = append(skips, skip)
		}
	}
	return tools, skips, nil
}

// CallTool routes a known tool to its source with the original tool name.
func (g *Group) CallTool(ctx context.Context, tool string, args json.RawMessage) (Result, error) {
	if !g.namespaced {
		return g.clients[g.names[0]].CallTool(ctx, tool, args)
	}
	source, raw, found := strings.Cut(tool, NamespaceSeparator)
	if c := g.clients[source]; found && c != nil && raw != "" {
		return c.CallTool(ctx, raw, args)
	}
	return Result{}, ErrRejected
}

// Close ends all owned sessions.
func (g *Group) Close() error {
	var errs []error
	for _, name := range g.names {
		errs = append(errs, g.clients[name].Close())
	}
	return errors.Join(errs...)
}
