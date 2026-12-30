package catalogue_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/catalogue"
	"github.com/maxfield-allison/pneumatube/internal/upstream"
)

func TestSuggestNamesCloseFunctionsAndOnlyThoseInTheCatalogue(t *testing.T) {
	c := catalogue.Build("demo", []upstream.Tool{simpleTool("get_issue", "One issue."), simpleTool("list_issues", "Issues."), simpleTool("get_user", "A user.")})
	tests := []struct {
		name string
		ask  string
		want []string
	}{
		{"a typo", "get_isue", []string{"get_issue"}},
		{"a name that holds a function name", "list_issues_all", []string{"list_issues"}},
		{"a name close to nothing", "frobnicate_widget", nil},
		{"a name far too long to repeat, close to nothing", strings.Repeat("z", 500), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.Suggest(tt.ask); !slices.Equal(got, tt.want) {
				t.Errorf("Suggest(%.20q) = %v, want %v", tt.ask, got, tt.want)
			}
		})
	}
}
