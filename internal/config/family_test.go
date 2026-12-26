package config

import (
	"slices"
	"strings"
	"testing"
)

// An exact name wins over every family and a longer beginning over a shorter
// one, in whatever order the file has them.
func TestRoute_FamilyChoiceDoesNotDependOnTheOrder(t *testing.T) {
	routes := []string{
		`  - {virtual_model: "claude-*", backend: b}`,
		`  - {virtual_model: "claude-opus-*", backend: b}`,
		`  - {virtual_model: claude-opus-5, backend: b}`,
		`  - {virtual_model: other, alias: [claude-opus-alias], backend: b}`,
		`  - {virtual_model: "gpt*", backend: b}`,
	}
	want := map[string]string{
		"claude-haiku":      "claude-*",
		"claude-opus":       "claude-*",
		"claude-opus-":      "claude-*",
		"claude-opus-6":     "claude-opus-*",
		"claude-opus-5":     "claude-opus-5",
		"claude-opus-5-1":   "claude-opus-*",
		"claude-opus-alias": "other",
		"gpt5":              "gpt*",

		"":              "",
		"claude":        "",
		"claude-":       "", // nothing after the beginning
		"claude-*":      "", // the pattern is no model
		"claude-opus-*": "",
		"claude-a*b":    "",
		"Claude-opus-6": "",
		"xclaude-opus":  "",
		"claude-" + strings.Repeat("x", MaxFamilyModelBytes-7): "claude-*",
		"claude-" + strings.Repeat("x", MaxFamilyModelBytes-6): "",
	}
	for range 2 {
		cfg, err := Parse([]byte("backends: [{id: b, type: openai, base_url: \"https://h\"}]\nroutes:\n" + strings.Join(routes, "\n")))
		if err != nil {
			t.Fatal(err)
		}
		for model, route := range want {
			got := ""
			if r, ok := cfg.Route(model); ok {
				got = r.VirtualModel
			}
			if got != route {
				t.Errorf("%.40q goes to %q, want %q", model, got, route)
			}
		}
		slices.Reverse(routes)
	}
}

// auto_route may name a model of a family, but not the family.
func TestStrict_AutoRouteToAFamily(t *testing.T) {
	doc := func(vision string) []byte {
		return []byte(`
backends: [{id: b, type: openai, base_url: "https://h"}]
routes:
  - {virtual_model: "claude-*", backend: b}
  - {virtual_model: auto, auto_route: {text: claude-a, vision: "` + vision + `"}}`)
	}
	if _, err := Parse(doc("claude-b"), Strict()); err != nil {
		t.Errorf("a model of a family is refused: %v", err)
	}
	if _, err := Parse(doc("claude-*"), Strict()); err == nil {
		t.Error("a family's pattern is accepted as a model")
	}
}

// The start and reload logs name the model that the backend gets, also for a
// route without a real_model.
func TestRoute_RealModelText(t *testing.T) {
	for _, tc := range []struct {
		route Route
		want  string
	}{
		{Route{VirtualModel: "plain", Alias: []string{"nick"}}, "plain"},
		{Route{VirtualModel: "plain", RealModel: "real"}, "real"},
		{Route{VirtualModel: "claude-*"}, "the caller's model"},
	} {
		if got := tc.route.RealModelText(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.route.VirtualModel, got, tc.want)
		}
	}
}
