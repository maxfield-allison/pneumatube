package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/maxfield-allison/pneumatube/internal/health"
	"github.com/maxfield-allison/pneumatube/internal/observability"
)

// dashboard is the part of a Grafana dashboard the tests look at.
type dashboard struct {
	UID        string `json:"uid"`
	Title      string `json:"title"`
	Templating struct {
		List []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Query string `json:"query"`
		} `json:"list"`
	} `json:"templating"`
	Panels []dashboardPanel `json:"panels"`
}

type dashboardPanel struct {
	ID          int        `json:"id"`
	Type        string     `json:"type"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Datasource  datasource `json:"datasource"`
	GridPos     struct{ X, Y, W, H int }
	Targets     []struct {
		Datasource datasource `json:"datasource"`
		Expr       string     `json:"expr"`
	} `json:"targets"`
}

type datasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

func readDashboard(t *testing.T) dashboard {
	t.Helper()
	var d dashboard
	if err := json.Unmarshal([]byte(readFile(t, "../../deploy/grafana/pneumatube.json")), &d); err != nil {
		t.Fatalf("the dashboard is not valid JSON of the shape Grafana reads: %v", err)
	}
	return d
}

func TestDashboardTakesItsDataSourceFromATemplateVariable(t *testing.T) {
	d := readDashboard(t)

	if d.UID == "" || d.Title == "" {
		t.Errorf("uid = %q, title = %q, want both set so that an import is stable", d.UID, d.Title)
	}
	if len(d.Templating.List) != 1 || d.Templating.List[0].Name != "datasource" || d.Templating.List[0].Type != "datasource" || d.Templating.List[0].Query != "prometheus" {
		t.Errorf("templating = %+v, want one Prometheus data source variable named datasource", d.Templating.List)
	}
	for _, p := range d.Panels {
		if p.Type == "row" {
			continue // a row heading holds no query
		}
		if p.Datasource != (datasource{Type: "prometheus", UID: "${datasource}"}) {
			t.Errorf("panel %q reads data source %+v, want the variable", p.Title, p.Datasource)
		}
		for _, target := range p.Targets {
			if target.Datasource != p.Datasource {
				t.Errorf("a query of panel %q reads data source %+v, want the panel's", p.Title, target.Datasource)
			}
		}
	}
}

func TestDashboardIsSmallAndItsPanelsDoNotOverlap(t *testing.T) {
	d := readDashboard(t)
	var cells [100][24]int

	if len(d.Panels) < 4 || len(d.Panels) > 30 {
		t.Errorf("%d panels, want a small number that answers healthy, used and worth it", len(d.Panels))
	}
	ids := map[int]bool{}
	for _, p := range d.Panels {
		isRow := p.Type == "row"
		if p.Title == "" || (!isRow && len(p.Targets) == 0) || ids[p.ID] {
			t.Errorf("panel %+v needs a title, a query and an id of its own", p)
		}
		if !isRow && (p.Description == "" || strings.Count(p.Description, "\n") > 0) {
			t.Errorf("panel %q needs a description of what it measures and its limits, in one paragraph", p.Title)
		}
		ids[p.ID] = true
		g := p.GridPos
		if g.W <= 0 || g.H <= 0 || g.X < 0 || g.X+g.W > 24 || g.Y < 0 || g.Y+g.H > len(cells) {
			t.Fatalf("panel %q is placed outside the 24-column grid: %+v", p.Title, g)
		}
		for y := g.Y; y < g.Y+g.H; y++ {
			for x := g.X; x < g.X+g.W; x++ {
				if cells[y][x]++; cells[y][x] > 1 {
					t.Fatalf("panel %q overlaps another at column %d, row %d", p.Title, x, y)
				}
			}
		}
	}
}

// TestDashboardQueriesOnlyMetricsTheServerExposes finds every pneumatube_ name in the queries and
// checks that the metrics handler exposes a family of that name, so that a renamed metric fails here
// and not on somebody's graph.
func TestDashboardQueriesOnlyMetricsTheServerExposes(t *testing.T) {
	observer, err := observability.New(context.Background(), observability.Config{Profiles: []string{"default"}})
	if err != nil {
		t.Fatal(err)
	}
	observer.SetHealthSource(func() health.Snapshot { return health.Snapshot{} })
	recorder := httptest.NewRecorder()
	observer.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	exposed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^# TYPE (\S+) `).FindAllStringSubmatch(recorder.Body.String(), -1) {
		exposed[m[1]] = true
	}
	d := readDashboard(t)

	used := map[string]bool{}
	for _, p := range d.Panels {
		for _, target := range p.Targets {
			for _, name := range regexp.MustCompile(`pneumatube_[a-z_]+`).FindAllString(target.Expr, -1) {
				family := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, "_bucket"), "_sum"), "_count")
				used[family] = true
				if !exposed[family] {
					t.Errorf("panel %q queries %s, which the metrics handler does not expose", p.Title, name)
				}
			}
		}
	}
	for _, want := range []string{"pneumatube_upstream_state", "pneumatube_script_slots_in_use", "pneumatube_script_busy_total", "pneumatube_operations_total",
		"pneumatube_script_runs_total", "pneumatube_operation_duration_seconds",
		"pneumatube_script_errors_total", "pneumatube_warnings_total", "pneumatube_search_total", "pneumatube_describe_total", "pneumatube_calls_per_script",
		"pneumatube_function_calls_total", "pneumatube_withheld_bytes_total", "pneumatube_compounded_withheld_bytes_total", "pneumatube_model_turns_avoided_total",
		"pneumatube_script_code_bytes_total", "pneumatube_reply_bytes", "pneumatube_discovery_bytes_total", "pneumatube_tool_list_bytes", "pneumatube_value_bytes_per_token"} {
		if !used[want] {
			t.Errorf("no panel uses %s, which the dashboard exists to show", want)
		}
	}
}

// TestDashboardHasHealthUsageAndValueRows keeps the three questions the dashboard answers under
// their own headings, so that a reader finds the value figures without hunting for them.
func TestDashboardHasHealthUsageAndValueRows(t *testing.T) {
	d := readDashboard(t)

	var rows []string
	for _, p := range d.Panels {
		if p.Type == "row" {
			rows = append(rows, p.Title)
		}
	}

	if strings.Join(rows, ",") != "Health,Usage,Value" {
		t.Errorf("rows = %v, want Health, Usage and Value in that order", rows)
	}
}

// The state label differs across the three one-hot gauges. Without explicit vector
// matching Prometheus returns nothing, even when it has just scraped a healthy server.
func TestDashboardMatchesStateGaugesWithoutLosingUpstreamIdentity(t *testing.T) {
	for _, panel := range readDashboard(t).Panels {
		for _, target := range panel.Targets {
			if !strings.Contains(target.Expr, "pneumatube_upstream_state") {
				continue
			}
			if strings.Count(target.Expr, "+ ignoring(state)") != 2 ||
				!strings.Contains(target.Expr, "max by (upstream)") {
				t.Errorf("health expression must match each upstream across states: %s", target.Expr)
			}
			return
		}
	}
	t.Fatal("missing upstream health query")
}
