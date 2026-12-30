package catalogue_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

// virtualCatalogue is a small infrastructure catalogue where several functions mention virtual
// machines and many more share the word "list".
func virtualCatalogue() *catalogue.Catalogue {
	return catalogue.Build("demo", []upstream.Tool{
		simpleTool("list_vms", "List virtual machines on a node."),
		simpleTool("get_vm", "Get one virtual machine by id."),
		simpleTool("start_vm", "Start a virtual machine."),
		simpleTool("stop_vm", "Stop a virtual machine."),
		simpleTool("list_vm_snapshots", "List the snapshots of a virtual machine."),
		simpleTool("list_containers", "List containers on a node."),
		simpleTool("list_nodes", "List the nodes of the cluster."),
		simpleTool("list_storage", "List storage volumes on a node."),
		simpleTool("list_users", "List the users."),
		simpleTool("list_tasks", "List recent tasks, such as a machine start or stop."),
		simpleTool("get_node_status", "Get the CPU and memory use of a node."),
		simpleTool("create_backup", "Back up a virtual machine or container to storage."),
		simpleTool("get_cluster_log", "Read the cluster log."),
		simpleTool("list_networks", "List the networks of a node."),
		simpleTool("list_pools", "List resource pools."),
		simpleTool("list_groups", "List user groups."),
	})
}

func hitNames(res catalogue.SearchResult) []string {
	var names []string
	for _, h := range res.Hits {
		names = append(names, h.Function)
	}
	return names
}

func TestSearchRanksByRareWordsAndDropsTheWeakTail(t *testing.T) {
	tests := []struct {
		query    string
		want     []string
		wantWeak int
	}{
		// "list" is in ten names, so the two words about virtual machines decide. Eleven others,
		// among them every function that only says "list", fall below the cut.
		{"virtual machines list", []string{"list_vm_snapshots", "list_vms", "list_tasks"}, 11},
		{"list virtual machine", []string{"list_vm_snapshots", "list_vms", "list_tasks"}, 11},
		// A single word that names one function and describes a few more.
		{"snapshot", []string{"list_vm_snapshots"}, 0},
		{"start machine", []string{"start_vm"}, 6},
		// Every name match is equal, so nothing is cut and ties go by name.
		{"vm", []string{"get_vm", "list_vm_snapshots", "list_vms", "start_vm", "stop_vm"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			res := virtualCatalogue().Search(tt.query, 25, catalogue.TypeScript)

			if got := hitNames(res); !slices.Equal(got, tt.want) {
				t.Errorf("hits = %v, want %v", got, tt.want)
			}
			if res.Weak != tt.wantWeak || res.Total != len(tt.want) {
				t.Errorf("total = %d, weak = %d; want %d and %d", res.Total, res.Weak, len(tt.want), tt.wantWeak)
			}
		})
	}
}

func TestSearchTreatsSimplePluralsAsTheSameWord(t *testing.T) {
	c := virtualCatalogue()

	for _, query := range []string{"machine", "machines", "Machines"} {
		got := hitNames(c.Search(query, 25, catalogue.TypeScript))
		want := []string{"create_backup", "get_vm", "list_tasks", "list_vm_snapshots", "list_vms", "start_vm", "stop_vm"}
		if !slices.Equal(got, want) {
			t.Errorf("%q hits = %v, want %v", query, got, want)
		}
	}
	if got := hitNames(c.Search("vms", 25, catalogue.TypeScript)); !slices.Equal(got, hitNames(c.Search("vm", 25, catalogue.TypeScript))) {
		t.Errorf(`"vms" and "vm" found different functions: %v`, got)
	}
}

func TestSearchPutsAFunctionNamedByTheQueryFirstEvenWhenAnotherScoresTheSame(t *testing.T) {
	c := virtualCatalogue()

	for _, query := range []string{"list_vms", "list vms", "vms list", "LIST_VMS"} {
		got := hitNames(c.Search(query, 25, catalogue.TypeScript))

		if len(got) == 0 || got[0] != "list_vms" {
			t.Errorf("%q hits = %v, want list_vms first", query, got)
		}
	}
}

func TestSearchFindsAToolByItsOriginalNameFirst(t *testing.T) {
	c := catalogue.Build("demo", []upstream.Tool{
		simpleTool("legacy-Search.Docs", "Search the documentation."),
		simpleTool("search_docs_index", "Rebuild the index that legacy search docs use."),
	})

	got := hitNames(c.Search("legacy-Search.Docs", 5, catalogue.TypeScript))

	if len(got) == 0 || got[0] != "legacy_search_docs" {
		t.Fatalf("hits = %v, want legacy_search_docs first", got)
	}
}

func TestSearchKeepsANameSubstringMatchButCutsADescriptionOnlyMatch(t *testing.T) {
	// "pipe" is a word of no name, part of one name, and a whole word in one description. A word
	// in the name outranks a word in the description by five to one; the cut sits between.
	c := catalogue.Build("demo", []upstream.Tool{
		simpleTool("pipe_status", "Show status."),
		simpleTool("run_pipeline", "Run it."),
		simpleTool("get_logs", "Read logs from a pipe."),
	})

	res := c.Search("pipe", 25, catalogue.TypeScript)

	if got, want := hitNames(res), []string{"pipe_status", "run_pipeline"}; !slices.Equal(got, want) || res.Weak != 1 {
		t.Fatalf("hits = %v, weak = %d; want %v and 1", got, res.Weak, want)
	}
}

func TestSearchOrdersEqualScoresByName(t *testing.T) {
	c := catalogue.Build("demo", []upstream.Tool{simpleTool("zeta_tool", "Does a thing."), simpleTool("alpha_tool", "Does a thing."), simpleTool("mid_tool", "Does a thing.")})

	got := hitNames(c.Search("tool", 25, catalogue.TypeScript))

	if want := []string{"alpha_tool", "mid_tool", "zeta_tool"}; !slices.Equal(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
}

func TestSearchTextSaysHowManyWeakerMatchesWereLeftOut(t *testing.T) {
	c := virtualCatalogue()

	cut := c.Search("virtual machines list", 25, catalogue.TypeScript).Text()
	limited := c.Search("vm", 2, catalogue.TypeScript).Text()
	cutAndLimited := c.Search("virtual machines list", 2, catalogue.TypeScript).Text()
	oneWeak := c.Search("storage", 25, catalogue.TypeScript).Text()

	if want := "\n11 weaker matches were left out; search with other words if none of these fit.\n"; !strings.HasSuffix(cut, want) {
		t.Errorf("cut text = %q, want it to end with %q", cut, want)
	}
	if want := "Showing 2 of 5 matches. Narrow the query, or raise limit (at most 25).\n"; !strings.HasSuffix(limited, want) {
		t.Errorf("limited text = %q, want it to end with %q", limited, want)
	}
	if want := "Showing 2 of 3 matches. Narrow the query, or raise limit (at most 25). 11 weaker matches were left out; search with other words if none of these fit.\n"; !strings.HasSuffix(cutAndLimited, want) {
		t.Errorf("cut and limited text = %q, want it to end with %q", cutAndLimited, want)
	}
	if want := "1 weaker match was left out; search with other words if none of these fit.\n"; !strings.HasSuffix(oneWeak, want) {
		t.Errorf("one weak text = %q, want it to end with %q", oneWeak, want)
	}
}

func TestSearchWithoutWordsStillListsEveryFunctionInNameOrder(t *testing.T) {
	var tools []upstream.Tool
	for i := 9; i >= 0; i-- {
		tools = append(tools, simpleTool(fmt.Sprintf("tool_%02d", i), "A tool."))
	}

	res := catalogue.Build("demo", tools).Search("  ", 25, catalogue.TypeScript)

	if got := hitNames(res); got[0] != "tool_00" || got[9] != "tool_09" || res.Weak != 0 || res.Total != 10 {
		t.Fatalf("browse = %v, weak %d, total %d", got, res.Weak, res.Total)
	}
}
