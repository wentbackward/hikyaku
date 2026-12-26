package config

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

var updateDocs = flag.Bool("update", false, "write docs/configuration-reference.md from the schema")

// The reference tables in the documentation are the schema's: `make docs`
// writes them.
func TestSchema_ReferenceDocIsCurrent(t *testing.T) {
	const file = "../../docs/configuration-reference.md"
	want := referenceDoc(schemaFor(false))
	if *updateDocs {
		if err := os.WriteFile(file, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Error("docs/configuration-reference.md is not what the schema says: run `make docs`")
	}
}

// referenceDoc renders the default build's schema, which names the hardened
// build's differences: one table per block.
func referenceDoc(schema Schema) string {
	var b strings.Builder
	b.WriteString(`# Configuration reference

<!-- Generated from internal/config by "make docs". Do not edit. -->

Every setting, generated from the code that loads it. How to use them is in
[Configuration](configuration.md).

- **Setting** paths join keys with dots. ` + "`[]` stands for the entries of a list, `*`" + ` for a name you choose.
- **Default** is the value when the setting is left out. *From* names the
  setting whose value then applies. An empty text is the same as leaving the
  setting out.
- **Allowed** values and limits marked *checked* are enforced: another value
  keeps the configuration from loading.
- **Reload** says whether a reload (` + "`SIGHUP`" + `) applies a change. A
  configuration that changes a *restart* setting is refused until the restart.

`)
	type table struct {
		title string
		rows  []*Setting
	}
	var tables []*table
	byBlock := map[string]*table{}
	blockOf := func(path string) string {
		if i := strings.LastIndex(path, "."); i >= 0 {
			return path[:i]
		}
		return ""
	}
	for i := range schema.Settings {
		s := &schema.Settings[i]
		block := blockOf(s.Path)
		if byBlock[block] == nil {
			byBlock[block] = &table{title: block}
			tables = append(tables, byBlock[block])
		}
		byBlock[block].rows = append(byBlock[block].rows, s)
	}
	slices.SortStableFunc(tables, func(x, y *table) int {
		first := func(tb *table) int {
			root, _, _ := strings.Cut(tb.title, ".")
			root = strings.TrimSuffix(root, "[]")
			return slices.IndexFunc(schema.Settings, func(s Setting) bool { return s.Path == root })
		}
		return first(x) - first(y)
	})
	for _, tb := range tables {
		if tb.title == "" {
			b.WriteString("## Top level\n\n")
		} else {
			fmt.Fprintf(&b, "## `%s`\n\n", tb.title)
		}
		b.WriteString("| Setting | Type | Default | Allowed | Reload | Meaning |\n|---|---|---|---|---|---|\n")
		for _, s := range tb.rows {
			reload := "yes"
			if !s.Reloadable {
				reload = "restart"
				if s.Type == TypeObject {
					reload = "see its settings"
				}
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s |\n",
				s.Path[strings.LastIndex(s.Path, ".")+1:], docType(s), docDefault(s), docAllowed(s), reload, docMeaning(s))
		}
		b.WriteString("\n")
	}
	b.WriteString("## Settings that need a restart\n\nThey are read once at startup.\n\n")
	for i := range schema.Settings {
		if s := &schema.Settings[i]; !s.Reloadable && s.Type != TypeObject {
			fmt.Fprintf(&b, "- `%s`\n", s.Path)
		}
	}
	b.WriteString("\n## Rules between settings\n\nThe proxy refuses a configuration that breaks one of these.\n\n")
	for _, r := range schema.Rules {
		if !r.StrictOnly {
			fmt.Fprintf(&b, "- %s\n", r.Text)
		}
	}
	b.WriteString("\nThe hardened build adds:\n\n")
	for _, r := range schemaFor(true).Rules {
		if !slices.ContainsFunc(schema.Rules, func(o Rule) bool { return o.Text == r.Text }) {
			fmt.Fprintf(&b, "- %s\n", r.Text)
		}
	}
	b.WriteString("\nIt warns when one of these is broken, and refuses the configuration in [strict mode](configuration.md#strict-mode):\n\n")
	for _, r := range schema.Rules {
		if r.StrictOnly {
			fmt.Fprintf(&b, "- %s\n", r.Text)
		}
	}
	return b.String()
}

func docType(s *Setting) string {
	out := string(s.Type)
	switch s.Type {
	case TypeList, TypeMap:
		out += " of " + strings.Replace(string(s.Items), "any", "any value", 1)
	case TypeObject:
		out = "block"
	}
	out = strings.Replace(out, "of object", "of blocks", 1)
	if s.AlsoAccepts != "" {
		out += ", or " + s.AlsoAccepts
	}
	return out
}

func docDefault(s *Setting) string {
	switch {
	case s.Required:
		return "*required*"
	case s.InheritsFrom != "" && s.Type != TypeObject:
		return "from `" + s.InheritsFrom + "`"
	case s.DefaultNote != "":
		return s.DefaultNote
	case s.Default != nil:
		return fmt.Sprintf("`%v`", s.Default)
	}
	return ""
}

func docAllowed(s *Setting) string {
	var out string
	bound := ""
	if s.Exclusive {
		bound = " (not themselves)"
	}
	switch {
	case s.Values != nil:
		out = "`" + strings.Join(s.Values, "`, `") + "`"
	case s.Min != nil && s.Max != nil:
		out = fmt.Sprintf("%v to %v%s", *s.Min, *s.Max, bound)
	case s.Min != nil:
		out = fmt.Sprintf("%v or more", *s.Min)
	case s.Ref != "":
		out = "a " + s.Ref
	}
	if s.ZeroIsUnset {
		out += "; 0 is unset"
	}
	if s.Enforced {
		out += "; *checked*"
	}
	return out
}

func docMeaning(s *Setting) string {
	out := s.Description
	if s.Secret {
		out += " **Secret.**"
	}
	if s.MayHoldLogin {
		out += " **May hold a login** (user:password@)."
	}
	if s.Hardened != "" {
		out += " *Hardened build:* " + s.Hardened
	}
	return strings.ReplaceAll(out, "|", "\\|")
}
