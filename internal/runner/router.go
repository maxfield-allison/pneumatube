package runner

import (
	"context"
	"fmt"
	"strings"
)

// Router is an Executor that sends each script to the executor that runs its language, so that
// TypeScript and JavaScript can run in one place and Python in another. It does nothing else:
// every check and limit belongs to the executor it hands the script to.
type Router struct {
	routes map[Language]Executor
}

var _ Executor = (*Router)(nil)

// NewRouter returns a Router with one route per language. A language with no route is one the
// router does not run.
func NewRouter(routes map[Language]Executor) *Router {
	return &Router{routes: routes}
}

// Languages lists the languages the router runs, in the order the engines list them.
func (r *Router) Languages() []Language {
	var langs []Language
	for _, engine := range allEngines {
		for _, lang := range engine.Languages() {
			if _, ok := r.routes[lang]; ok {
				langs = append(langs, lang)
			}
		}
	}
	return langs
}

// Execute runs the script on the executor of its language. A language the router does not run is
// an invalid request that names the languages it does run.
func (r *Router) Execute(ctx context.Context, req Request) (Result, error) {
	exec, ok := r.routes[req.Language]
	if !ok {
		served := make([]string, 0, len(r.routes))
		for _, lang := range r.Languages() {
			served = append(served, string(lang))
		}
		if len(served) == 0 {
			served = append(served, "no language")
		}
		return Result{}, fmt.Errorf("%w: this runner does not serve %q; it serves %s", ErrInvalidRequest, req.Language, strings.Join(served, ", "))
	}
	return exec.Execute(ctx, req)
}
