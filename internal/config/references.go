package config

import "strings"

// References between the parts of a configuration that older versions accepted
// although they lead nowhere. They are warnings, and errors in strict mode.

// brokenReferences returns one line for each backend id that is used more than
// once and for each name of a group or route that does not exist.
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
	names := make(map[string]bool, len(c.Routes))
	for _, name := range c.VirtualModels() {
		names[name] = true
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
			if !names[target.name] {
				add(`route "`, r.VirtualModel, `": auto_route.`, target.key, ` names no route: "`, target.name, `": its requests fail`)
			}
		}
	}
	return out
}
