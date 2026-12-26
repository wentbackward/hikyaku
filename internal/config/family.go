package config

import (
	"cmp"
	"slices"
	"strings"
)

// MaxFamilyModelBytes is the longest model name that belongs to a family.
const MaxFamilyModelBytes = 256

// Family reports whether the route stands for a family of models: its
// virtual_model is a beginning followed by "*", and the model name the caller
// sends goes to the backend as it is.
func (r *Route) Family() bool { return strings.HasSuffix(r.VirtualModel, "*") }

// RealModelText says in a log which model name the route sends to its backend,
// unless its inject sets another.
func (r *Route) RealModelText() string {
	if r.Family() {
		return "the caller's model"
	}
	return cmp.Or(r.RealModel, r.VirtualModel)
}

// covers reports whether model belongs to the family r. A name with a "*"
// never does, so the pattern itself is no model.
func (r *Route) covers(model string) bool {
	prefix := strings.TrimSuffix(r.VirtualModel, "*")
	return len(model) > len(prefix) && len(model) <= MaxFamilyModelBytes &&
		strings.HasPrefix(model, prefix) && !strings.Contains(model, "*")
}

// routeIndex finds the route for a model name.
type routeIndex struct {
	names    map[string]*Route // by virtual_model (a family's pattern too) and alias
	families []*Route          // longest beginning first
}

func indexRoutes(routes []Route) routeIndex {
	ix := routeIndex{names: make(map[string]*Route, len(routes))}
	for i := range routes {
		r := &routes[i]
		ix.names[r.VirtualModel] = r
		for _, a := range r.Alias {
			ix.names[a] = r
		}
		if r.Family() {
			ix.families = append(ix.families, r)
		}
	}
	// Two families of the same length that cover one name are the same family,
	// so the order in the file decides nothing.
	slices.SortStableFunc(ix.families, func(a, b *Route) int {
		return cmp.Compare(len(b.VirtualModel), len(a.VirtualModel))
	})
	return ix
}

// find returns the route that serves model: the one with that name or alias,
// else the family with the longest beginning. nil when there is none.
func (ix routeIndex) find(model string) *Route {
	if r := ix.names[model]; r != nil && !r.Family() {
		return r
	}
	for _, r := range ix.families {
		if r.covers(model) {
			return r
		}
	}
	return nil
}

// FamilyRefusing returns the family whose beginning model has although it does
// not belong to it: it is too long, has a "*", or is the beginning alone. nil
// when there is none, or when a route serves model.
func (c *Config) FamilyRefusing(model string) *Route {
	if c.routes.find(model) != nil {
		return nil
	}
	for _, r := range c.routes.families {
		if strings.HasPrefix(model, strings.TrimSuffix(r.VirtualModel, "*")) {
			return r
		}
	}
	return nil
}

// validateFamily checks the use of "*" in a route's names, and what goes with
// a family.
func validateFamily(r *Route) error {
	name := logSafe(r.VirtualModel)
	for _, a := range r.Alias {
		if strings.Contains(a, "*") {
			return errorf("route %q: alias %q: only a virtual_model can name a family with *", name, logSafe(a))
		}
	}
	if !strings.Contains(r.VirtualModel, "*") {
		if len(r.Examples) > 0 {
			return errorf("route %q: examples are for a family of models, whose virtual_model ends in *", name)
		}
		return nil
	}
	switch {
	case strings.Index(r.VirtualModel, "*") != len(r.VirtualModel)-1:
		return errorf("route %q: a virtual_model can have one *, at its end", name)
	case r.VirtualModel == "*":
		return errorf("route %q: a family of models needs a beginning before the *", name)
	case r.RealModel != "":
		return errorf("route %q: a family of models cannot have a real_model: the caller's model name is sent", name)
	case len(r.Alias) > 0:
		return errorf("route %q: a family of models cannot have an alias", name)
	case r.AutoRoute != nil:
		return errorf("route %q: a family of models cannot have an auto_route", name)
	}
	for _, e := range r.Examples {
		if !r.covers(e) {
			return errorf("route %q: example %q does not belong to the family", name, logSafe(e))
		}
	}
	return nil
}
