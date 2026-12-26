package config

import "strings"

// References between the parts of a configuration that older versions accepted
// although they lead nowhere. They are warnings, and errors in strict mode.

// brokenReferences returns one line for each backend id that is used more than
// once, for each name of a group or route that does not exist, and for each
// auto_route that leads to another one, which the router does not follow.
func (c *Config) brokenReferences() []string {
	var out []string
	add := func(parts ...string) { out = append(out, strings.Join(parts, "")) }

	seen := make(map[string]int, len(c.Backends))
	for i := range c.Backends {
		b := &c.Backends[i]
		seen[b.ID]++
		if seen[b.ID] == 2 {
			add(`backend id "`, b.ID, `" is used more than once: routes and groups reach only the last one`)
		}
		if _, ok := c.Groups[b.Group]; b.Group != "" && !ok {
			add(`backend "`, b.ID, `": there is no group "`, b.Group, `"`)
		}
	}
	routes := make(map[string]*Route, len(c.Routes))
	for i := range c.Routes {
		r := &c.Routes[i]
		routes[r.VirtualModel] = r
		for _, alias := range r.Alias {
			routes[alias] = r
		}
	}
	for i := range c.Routes {
		r := &c.Routes[i]
		if _, ok := c.Groups[r.BackendGroup]; r.BackendGroup != "" && !ok {
			add(`route "`, r.VirtualModel, `": there is no group "`, r.BackendGroup, `": its requests fail`)
		}
		if r.AutoRoute == nil {
			continue
		}
		for _, target := range []struct{ key, name string }{{"text", r.AutoRoute.Text}, {"vision", r.AutoRoute.Vision}} {
			switch to := routes[target.name]; {
			case to == nil:
				add(`route "`, r.VirtualModel, `": auto_route.`, target.key, ` names no route: "`, target.name, `": its requests fail`)
			case to.AutoRoute != nil:
				add(`route "`, r.VirtualModel, `": auto_route.`, target.key, ` names a route with an auto_route of its own: "`, target.name, `": its requests fail`)
			}
		}
	}
	return out
}
