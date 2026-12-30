package catalogue

import (
	"maps"
	"slices"
	"strings"
)

const (
	maxRouteAdditions = 4
	maxRouteSteps     = 5 // Transitions between calls.
	// Budget the index entries and type checks used to build routes, and the
	// producer visits made by one search.
	maxRouteBuildWork = 32_768
	maxRouteWalkWork  = 24_576
	// Bound suffix matching even if a schema uses a very long property name.
	maxRouteNameBytes = 128
)

type routeProducer struct {
	from  int
	exact bool
}

type routeGraph struct {
	// Arguments with the same name and accepted types share a producer list.
	incoming [][][]routeProducer
	// Functions with only one required argument can serve as intermediate lookups.
	bridge []bool
}

type routeGroup struct {
	inputs, fields          int
	producers, lastProducer int
	byType                  map[jsonTypes][]routeProducer
}

func (g *routeGroup) work() int { return g.inputs + g.fields*len(g.byType) }

// WithSearchRoutes prepares routes for a finished discovery catalogue after policy filtering.
func (c *Catalogue) WithSearchRoutes() *Catalogue {
	groups := c.routeGroups()
	c.visitRouteFields(groups, func(group *routeGroup, _ jsonTypes, producer routeProducer) {
		group.fields++
		if marker := producer.from + 1; group.lastProducer != marker {
			group.producers++
			group.lastProducer = marker
		}
	})
	limitRouteGroups(groups)
	c.visitRouteFields(groups, addRouteProducer)

	graph := &routeGraph{
		incoming: make([][][]routeProducer, len(c.functions)),
		bridge:   make([]bool, len(c.functions)),
	}
	for i, f := range c.functions {
		if f.Class != ClassRead {
			continue
		}
		props, _ := propsOf(f.input)
		required := 0
		for _, p := range props {
			if !p.required {
				continue
			}
			required++
			if group := groups[p.rawName]; group != nil {
				producers := group.byType[declaredTypes(p.node)&^jsonNull]
				if len(producers) > 0 {
					graph.incoming[i] = append(graph.incoming[i], producers)
				}
			}
		}
		graph.bridge[i] = required == 1 && len(graph.incoming[i]) == 1
	}
	out := c.WithLookupHints()
	out.routes = graph
	return out
}

func (c *Catalogue) routeGroups() map[string]*routeGroup {
	groups := make(map[string]*routeGroup)
	for _, f := range c.functions {
		if f.Class != ClassRead {
			continue
		}
		props, _ := propsOf(f.input)
		for _, p := range props {
			if !p.required || len(p.rawName) > maxRouteNameBytes || !strings.HasSuffix(p.rawName, idSuffix) {
				continue
			}
			types := declaredTypes(p.node) &^ jsonNull
			if types == 0 {
				continue
			}
			group := groups[p.rawName]
			if group == nil {
				group = &routeGroup{byType: make(map[jsonTypes][]routeProducer)}
				groups[p.rawName] = group
			}
			group.inputs++
			group.byType[types] = nil
		}
	}
	return groups
}

// limitRouteGroups drops the most widely shared names first. A frequent field gives less
// evidence of which call should come next. Names break ties so the same routes are kept.
func limitRouteGroups(groups map[string]*routeGroup) {
	total := 0
	for name, group := range groups {
		if group.fields == 0 {
			delete(groups, name)
			continue
		}
		total += group.work()
	}
	if total <= maxRouteBuildWork {
		return
	}
	names := slices.SortedFunc(maps.Keys(groups), func(a, b string) int {
		first, second := groups[a], groups[b]
		if difference := second.inputs + second.producers - first.inputs - first.producers; difference != 0 {
			return difference
		}
		return strings.Compare(a, b)
	})
	for _, name := range names {
		if total <= maxRouteBuildWork {
			break
		}
		total -= groups[name].work()
		delete(groups, name)
	}
}

// visitRouteFields looks up only suffixes that a required argument can use. Long names
// can still match a short suffix, starting just after a delimiter.
func (c *Catalogue) visitRouteFields(groups map[string]*routeGroup, visit func(*routeGroup, jsonTypes, routeProducer)) {
	if len(groups) == 0 {
		return
	}
	for i, f := range c.functions {
		if f.Class != ClassRead {
			continue
		}
		visitReturnedFields(f.sourceOutput(), 0, func(p *property) {
			if !strings.HasSuffix(p.rawName, idSuffix) {
				return
			}
			provided := declaredTypes(p.node) &^ jsonNull
			if provided == 0 {
				return
			}
			name := p.rawName
			if len(name) > maxRouteNameBytes {
				_, name, _ = strings.Cut(name[len(name)-maxRouteNameBytes-1:], "_")
			}
			for strings.HasSuffix(name, idSuffix) {
				if group := groups[name]; group != nil {
					visit(group, provided, routeProducer{from: i, exact: name == p.rawName})
				}
				_, name, _ = strings.Cut(name, "_")
			}
		})
	}
}

func addRouteProducer(group *routeGroup, provided jsonTypes, producer routeProducer) {
	for allowed, list := range group.byType {
		if provided&^allowed != 0 {
			continue
		}
		// The catalogue is in function-name order, and multiple fields from the same
		// producer collapse to one entry, with an exact match preferred.
		if last := len(list) - 1; last >= 0 && list[last].from == producer.from {
			list[last].exact = list[last].exact || producer.exact
		} else {
			group.byType[allowed] = append(list, producer)
		}
	}
}

type routePath struct {
	nodes []int // In call order.
	exact int
}

func (p routePath) betterThan(other routePath) bool {
	if p.exact != other.exact {
		return p.exact > other.exact
	}
	return slices.Compare(p.nodes, other.nodes) < 0
}

func (p routePath) prepend(edge routeProducer) routePath {
	next := routePath{nodes: append([]int{edge.from}, p.nodes...), exact: p.exact}
	if edge.exact {
		next.exact++
	}
	return next
}

// shortestRoute walks backward from one missing argument. Each breadth-first layer keeps the
// best path per producer, preferring more exact field names and then function names.
func (g *routeGraph) shortestRoute(to int, edges []routeProducer, shown map[int]bool, budget *int) routePath {
	frontier := map[int]routePath{}
	for _, edge := range edges {
		if !visitRouteProducer(budget) {
			return routePath{}
		}
		if edge.from == to {
			continue
		}
		if shown[edge.from] {
			return routePath{} // A hit already supplies this argument.
		}
		if g.bridge[edge.from] {
			frontier[edge.from] = (routePath{nodes: []int{to}}).prepend(edge)
		}
	}
	visited := map[int]bool{to: true}
	for steps := 1; steps < maxRouteSteps && len(frontier) > 0; steps++ {
		for from := range frontier {
			visited[from] = true
		}
		next := make(map[int]routePath)
		var best routePath
		for _, from := range slices.Sorted(maps.Keys(frontier)) {
			path := frontier[from]
			for _, edge := range g.incoming[from][0] {
				if !visitRouteProducer(budget) {
					return routePath{}
				}
				if visited[edge.from] || (!shown[edge.from] && !g.bridge[edge.from]) {
					continue
				}
				candidate := path.prepend(edge)
				if shown[edge.from] {
					if len(best.nodes) == 0 || candidate.betterThan(best) {
						best = candidate
					}
				} else {
					current, found := next[edge.from]
					if !found || candidate.betterThan(current) {
						next[edge.from] = candidate
					}
				}
			}
		}
		if len(best.nodes) != 0 {
			return best
		}
		frontier = next
	}
	return routePath{}
}

func visitRouteProducer(budget *int) bool {
	if *budget == 0 {
		return false
	}
	*budget--
	return true
}

func (c *Catalogue) addSearchRoutes(res *SearchResult) {
	room := min(maxRouteAdditions, MaxSearchLimit-len(res.Hits))
	if c.routes == nil || len(res.Hits) < 2 || room == 0 {
		return
	}
	hits := make([]int, len(res.Hits))
	shown := make(map[int]bool, len(hits))
	for i, hit := range res.Hits {
		hits[i] = c.byName[hit.Function]
		shown[hits[i]] = true
	}
	for _, call := range c.routes.order(hits, room) {
		f := &c.functions[call]
		res.Order = append(res.Order, f.Name)
		if !shown[call] {
			res.Connecting = append(res.Connecting, SearchHit{Function: f.Name, Signature: f.Signature(res.Language)})
		}
	}
}

func (g *routeGraph) order(hits []int, room int) []int {
	shown := make(map[int]bool, len(hits))
	for _, hit := range hits {
		shown[hit] = true
	}
	plan := make(map[int][]int)
	budget := maxRouteWalkWork
	for _, hit := range hits {
		for _, edges := range g.incoming[hit] {
			if budget == 0 {
				return orderedCalls(plan, hits)
			}
			path := g.shortestRoute(hit, edges, shown, &budget)
			plan = addRoute(plan, path.nodes, shown, room)
		}
	}
	if len(plan) == 0 {
		return nil
	}
	// Include listed calls adjacent to the bridge when the order still fits. Exact field
	// matches take precedence if more than one adjoining call can be shown.
	for _, exact := range []bool{true, false} {
		for range maxRouteSteps {
			for _, hit := range hits {
				if !g.bridge[hit] {
					continue
				}
				for _, edge := range g.incoming[hit][0] {
					if !visitRouteProducer(&budget) {
						return orderedCalls(plan, hits)
					}
					_, from := plan[edge.from]
					_, to := plan[hit]
					if shown[edge.from] && from != to && exact == edge.exact {
						plan = addRoute(plan, []int{edge.from, hit}, shown, room)
					}
				}
			}
		}
	}
	return orderedCalls(plan, hits)
}

func addRoute(plan map[int][]int, path []int, shown map[int]bool, room int) map[int][]int {
	if len(path) == 0 {
		return plan
	}
	next := make(map[int][]int, len(plan))
	for node, deps := range plan {
		next[node] = deps
	}
	var prev int
	for i, call := range path {
		deps, exists := next[call]
		switch {
		case i > 0 && !slices.Contains(deps, prev):
			next[call] = append(slices.Clone(deps), prev)
		case !exists:
			next[call] = nil
		}
		prev = call
	}
	added := 0
	for call := range next {
		if !shown[call] {
			added++
		}
	}
	if added > room || len(next) > maxRouteSteps+1 || orderedCalls(next, nil) == nil {
		return plan
	}
	return next
}

// orderedCalls returns a stable prerequisite-first order, or nil for a cycle.
func orderedCalls(plan map[int][]int, hits []int) []int {
	names := make([]int, 0, len(plan))
	for name := range plan {
		names = append(names, name)
	}
	slices.Sort(names)
	order := make([]int, 0, len(plan))
	for len(order) < len(plan) {
		before := len(order)
		for _, call := range hits {
			if deps, ok := plan[call]; ok && readyCall(call, deps, order) {
				order = append(order, call)
			}
		}
		for _, call := range names {
			if readyCall(call, plan[call], order) {
				order = append(order, call)
			}
		}
		if len(order) == before {
			return nil
		}
	}
	return order
}

func readyCall(call int, deps, order []int) bool {
	if slices.Contains(order, call) {
		return false
	}
	for _, dep := range deps {
		if !slices.Contains(order, dep) {
			return false
		}
	}
	return true
}

// maxReturnedFieldDepth bounds the schema walk for routes and observed IDs.
const maxReturnedFieldDepth = 4

func visitReturnedFields(n *node, depth int, visit func(*property)) {
	if n == nil || n.any || depth >= maxReturnedFieldDepth {
		return
	}
	if len(n.types) == 0 || slices.Contains(n.types, typeObject) {
		for _, p := range n.props {
			visit(p)
			visitReturnedFields(p.node, depth+1, visit)
		}
	}
	if slices.Contains(n.types, typeArray) {
		visitReturnedFields(n.items, depth+1, visit)
	}
	for _, branch := range n.union {
		visitReturnedFields(branch, depth, visit)
	}
}
