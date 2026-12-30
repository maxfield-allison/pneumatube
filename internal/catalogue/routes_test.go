package catalogue_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestSearchRoutePrefersShortestThenExactThenFunctionName(t *testing.T) {
	id := map[string]any{"type": "string"}
	tool := func(name, arg, result string) upstream.Tool {
		return readTool(name, "", obj(map[string]any{arg: id}, arg), obj(map[string]any{result: id}))
	}
	tools := []upstream.Tool{
		tool("first", "first_id", "key_id"),
		tool("last", "last_id", "end_id"),
		tool("a_suffix", "key_id", "previous_last_id"),
		tool("b_exact", "key_id", "last_id"),
		tool("c_exact", "key_id", "last_id"),
		tool("d_detour", "key_id", "detour_id"),
		tool("e_detour", "detour_id", "last_id"),
	}
	c := catalogue.Build("demo", tools).WithSearchRoutes()

	got := c.Search("first last", 2, catalogue.Python)

	if want := []string{"first", "b_exact", "last"}; !slices.Equal(got.Order, want) {
		t.Fatalf("order = %v, want %v", got.Order, want)
	}
}

func TestSearchRouteFitsTheSignatureAndTransitionBudgets(t *testing.T) {
	id := map[string]any{"type": "string"}
	for _, steps := range []int{1, 2, 5, 6} {
		t.Run(fmt.Sprint(steps), func(t *testing.T) {
			var tools []upstream.Tool
			for i := 0; i <= steps; i++ {
				name := fmt.Sprintf("lookup_%d", i)
				arg, result := fmt.Sprintf("link_%d_id", i), fmt.Sprintf("link_%d_id", i+1)
				tools = append(tools, readTool(name, "", obj(map[string]any{arg: id}, arg), obj(map[string]any{result: id})))
			}
			c := catalogue.Build("demo", tools).WithSearchRoutes()

			got := c.Search(fmt.Sprintf("lookup_0 lookup_%d", steps), 2, catalogue.TypeScript)

			want := 0
			if steps > 1 && steps <= 5 {
				want = steps - 1
			}
			if len(got.Connecting) != want {
				t.Fatalf("connecting = %v, want %d calls", got.Connecting, want)
			}
			if len(got.Connecting) > 4 || len(got.Order) > 6 || len(got.Hits)+len(got.Connecting) > catalogue.MaxSearchLimit {
				t.Fatalf("search exceeded a reply budget: %+v", got)
			}
		})
	}
}

func TestSearchKeepsConnectingSignaturesWithinTheOverallLimit(t *testing.T) {
	id := map[string]any{"type": "string"}
	tools := []upstream.Tool{
		readTool("first", "", obj(nil), obj(map[string]any{"shared_id": id})),
		readTool("last", "", obj(map[string]any{"last_id": id}, "last_id"), nil),
		readTool("zz_bridge", "", obj(map[string]any{"shared_id": id}, "shared_id"), obj(map[string]any{"last_id": id})),
	}
	for i := 0; i < 23; i++ {
		tools = append(tools, readTool(fmt.Sprintf("pad_%02d", i), "", obj(nil), nil))
	}
	c := catalogue.Build("demo", tools).WithSearchRoutes()
	for _, tt := range []struct{ limit, added int }{{24, 1}, {25, 0}} {
		got := c.Search("", tt.limit, catalogue.TypeScript)
		if len(got.Hits) != tt.limit || len(got.Connecting) != tt.added || len(got.Hits)+len(got.Connecting) > catalogue.MaxSearchLimit {
			t.Errorf("limit %d gave %d hits and %d connectors, want %d and %d",
				tt.limit, len(got.Hits), len(got.Connecting), tt.limit, tt.added)
		}
	}
}

func TestSearchRoutesShareProducerLists(t *testing.T) {
	id := map[string]any{"type": "string"}
	fields := map[string]any{"item_id": id, "owner_id": id}
	var tools []upstream.Tool
	for i := range 256 {
		tools = append(tools, readTool(fmt.Sprintf("get_%03d", i), "",
			obj(fields, "item_id", "owner_id"), obj(fields)))
	}
	c := catalogue.Build("demo", tools)
	lookupAllocs := testing.AllocsPerRun(3, func() { _ = c.WithLookupHints() })
	routeAllocs := testing.AllocsPerRun(3, func() { _ = c.WithSearchRoutes() })
	// Allow per-tool argument scanning and incoming lists, but no producer list per argument.
	if extra := routeAllocs - lookupAllocs; extra > 2048 {
		t.Fatalf("routes added %.0f allocations, want at most 2048", extra)
	}
}
