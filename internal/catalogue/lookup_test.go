package catalogue_test

import (
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func readTool(name, desc string, in, out map[string]any) upstream.Tool {
	return upstream.Tool{
		Name: name, Description: desc, InputSchema: in, OutputSchema: out,
		HasAnnotations: true, Annotations: upstream.Annotations{ReadOnly: true},
	}
}

func lookupCatalogue(extra ...upstream.Tool) *catalogue.Catalogue {
	id := map[string]any{"type": "integer"}
	tools := append([]upstream.Tool{
		readTool("list_items", "List items.", obj(map[string]any{}), obj(map[string]any{
			"items": map[string]any{"type": "array", "items": obj(map[string]any{"id": id, "user_id": id, "title": str("")})},
		})),
		readTool("get_user", "Look up one user.", obj(map[string]any{"id": id}, "id"), nil),
		readTool("echo", "Echo text.", obj(map[string]any{"text": str("")}, "text"), nil),
	}, extra...)
	return catalogue.Build("demo", tools)
}

func TestSearchNamesTheLookupForAnIDFieldInAHitsResult(t *testing.T) {
	c := lookupCatalogue()

	got := c.Search("list items", 1, catalogue.TypeScript).Text()

	if want := "To turn user_id into a name or details, call get_user({ id })."; !strings.Contains(got, want) {
		t.Errorf("search text = %q, want it to contain %q", got, want)
	}
}

func TestSearchWritesTheLookupInPythonCallForm(t *testing.T) {
	c := lookupCatalogue()

	got := c.Search("list items", 1, catalogue.Python).Text()

	if want := "call get_user(id=...)."; !strings.Contains(got, want) {
		t.Errorf("search text = %q, want it to contain %q", got, want)
	}
}

func TestSearchPrefersALookupWhoseArgumentHasTheFieldsName(t *testing.T) {
	id := map[string]any{"type": "integer"}
	c := lookupCatalogue(readTool("fetch_user", "Look up a user.", obj(map[string]any{"user_id": id}, "user_id"), nil))

	got := c.Search("list items", 1, catalogue.TypeScript).Text()

	if want := "call fetch_user({ user_id })."; !strings.Contains(got, want) || strings.Contains(got, "get_user") {
		t.Errorf("search text = %q, want only %q", got, want)
	}
}

func TestSearchAddsNoLookupWhenItWouldNotNarrowTheChoice(t *testing.T) {
	id := map[string]any{"type": "integer"}
	var many []upstream.Tool
	for _, n := range []string{"fetch_user", "lookup_users", "read_user"} {
		many = append(many, readTool(n, "Look up one.", obj(map[string]any{"id": id}, "id"), nil))
	}
	c := lookupCatalogue(many...)

	got := c.Search("list items", 1, catalogue.TypeScript).Text()

	if strings.Contains(got, "To turn") {
		t.Errorf("search text = %q, want no lookup line with four candidates", got)
	}
}

func TestSearchAddsNoLookupWhenNoHitHasAnIDField(t *testing.T) {
	c := lookupCatalogue()

	got := c.Search("echo", 1, catalogue.TypeScript).Text()

	if strings.Contains(got, "To turn") {
		t.Errorf("search text = %q, want no lookup line", got)
	}
}

func TestSearchNeverOffersAWriteAsALookup(t *testing.T) {
	id := map[string]any{"type": "integer"}
	write := upstream.Tool{Name: "delete_user", Description: "Delete a user.", InputSchema: obj(map[string]any{"id": id}, "id")}
	c := catalogue.Build("demo", []upstream.Tool{
		readTool("list_items", "List items.", obj(map[string]any{}), obj(map[string]any{"user_id": id})),
		write,
	})

	got := c.Search("list items", 1, catalogue.TypeScript).Text()

	if strings.Contains(got, "delete_user") {
		t.Errorf("search text = %q, want no write offered", got)
	}
}

func TestSearchRejectsUnrelatedGenericLookups(t *testing.T) {
	id := map[string]any{"type": "integer"}
	producer := readTool("list_incidents", "", obj(nil), obj(map[string]any{"service_id": id}))
	unrelated := readTool("get_user", "", obj(map[string]any{"id": id}, "id"), nil)
	service := readTool("get_service", "Incident service.", obj(map[string]any{"service_id": id}, "service_id"), nil)
	group := readTool("get_group", "", obj(map[string]any{"id": id}, "id"), obj(map[string]any{"group_id": id, "service_id": id}))
	for _, tools := range [][]upstream.Tool{{producer, unrelated}, {producer, unrelated, service}, {producer, group}} {
		got := catalogue.Build("demo", tools).Search("incidents service", 2, catalogue.TypeScript)
		if len(got.Lookups) != 0 {
			t.Errorf("lookups = %v, want none", got.Lookups)
		}
	}
}

func TestSearchAcceptsGenericIDOnlyWithEvidenceOfItsType(t *testing.T) {
	id := map[string]any{"type": "integer"}
	producer := readTool("list_incidents", "", obj(nil), obj(map[string]any{"service_id": id}))
	for _, lookup := range []upstream.Tool{
		readTool("get_services", "", obj(map[string]any{"id": id}, "id"), nil),
		readTool("fetch_record", "", obj(map[string]any{"id": id}, "id"), obj(map[string]any{"service_id": id})),
	} {
		t.Run(lookup.Name, func(t *testing.T) {
			got := catalogue.Build("demo", []upstream.Tool{producer, lookup}).Search("incidents", 1, catalogue.TypeScript).Text()
			if want := "call " + lookup.Name + "({ id })."; !strings.Contains(got, want) {
				t.Errorf("search text = %q, want %q", got, want)
			}
		})
	}
}
