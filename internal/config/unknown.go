package config

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ── Unknown settings ─────────────────────────────────────────────────────────
//
// The YAML decoder ignores a key that no field has, so a misspelled setting
// would silently do nothing. The loader therefore looks for such keys itself,
// in the document as written: it warns, or in strict mode refuses.

// ParseOption customizes Load, Parse and ParseWithLookup.
type ParseOption func(*parseOptions)

type parseOptions struct{ strict bool }

// Strict makes the loader refuse what it otherwise only warns about: unknown
// settings (UnknownSettingsError), a second YAML document
// (ErrMultipleDocuments), a backend id used twice, and the name of a group or
// route that does not exist.
func Strict() ParseOption {
	return func(o *parseOptions) { o.strict = true }
}

// UnknownSetting is a key of the document that is no setting.
type UnknownSetting struct {
	// Path is where it is: keys joined with dots, the entries of a list by
	// index and those of a map by name, as in "backends[0].real_modell" and
	// "groups.pool.stratgy". A name with other characters than letters,
	// digits, "_" and "-" is quoted.
	Path string `json:"path"`
	// Line is its line in the document, after ${NAME} expansion.
	Line int `json:"line"`
}

// UnknownSettingsError is strict mode's refusal of a document; Settings lists
// every unknown setting in it, in document order.
type UnknownSettingsError struct {
	Settings []UnknownSetting

	log string // the list for a log line
}

func (e *UnknownSettingsError) Error() string {
	list := make([]string, len(e.Settings))
	for i, s := range e.Settings {
		list[i] = atLine(s.Path, s.Line)
	}
	return "unknown settings: " + strings.Join(list, ", ")
}

// SafeError is Error with every name that is not close to a setting's shown as
// its length.
func (e *UnknownSettingsError) SafeError() string { return "unknown settings: " + e.log }

// UnknownSettings returns the unknown settings of the document, which have no
// effect. Warnings has one line about them.
func (c *Config) UnknownSettings() []UnknownSetting {
	return append([]UnknownSetting(nil), c.unknown...)
}

func atLine(path string, line int) string { return fmt.Sprintf("%s (line %d)", path, line) }

// findUnknownSettings returns the unknown settings of a document, nil when
// there are none. A document that is no valid YAML has none: the decoder
// reports what is wrong with it.
func findUnknownSettings(document string) *UnknownSettingsError {
	var doc yaml.Node
	_ = yaml.Unmarshal([]byte(document), &doc) // leaves doc empty when it fails
	if len(doc.Content) == 0 {
		return nil
	}
	w := unknownWalk{seen: map[visit]bool{}}
	w.value(doc.Content[0], reflect.TypeOf(Config{}), place{})
	if len(w.found) == 0 {
		return nil
	}
	return &UnknownSettingsError{Settings: w.found, log: strings.Join(w.log, ", ")}
}

// hasMoreDocuments reports whether the YAML text has anything but comments
// after its first document, readable or not.
func hasMoreDocuments(text string) bool {
	d := yaml.NewDecoder(strings.NewReader(text))
	var doc yaml.Node
	if d.Decode(&doc) != nil {
		return false // the loader reports what is wrong
	}
	for {
		var more yaml.Node
		err := d.Decode(&more)
		switch {
		case errors.Is(err, io.EOF):
			return false
		case err != nil || len(more.Content) > 0 && more.Content[0].ShortTag() != "!!null":
			return true
		}
	}
}

// place is a path in the document, in full and as a log line may show it.
type place struct{ path, log string }

var plainName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// settingNames are the names of all settings, whatever block they are in.
var settingNames = func() []string {
	var names []string
	for typ := range settingInfo {
		for _, f := range yamlFields(typ) {
			names = append(names, f.key)
		}
	}
	return names
}()

// likeSetting reports whether name is a setting's, or at most two typing
// errors away from one. Any other name may be a value in the wrong place, a
// password even, and is not logged.
func likeSetting(name string) bool {
	return slices.ContainsFunc(settingNames, func(s string) bool { return typos(name, s, 2) })
}

// typos reports whether a becomes b with at most n characters added, removed
// or replaced.
func typos(a, b string, n int) bool {
	for a != "" && b != "" && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	if a == "" || b == "" {
		return len(a)+len(b) <= n
	}
	return n > 0 && (typos(a[1:], b, n-1) || typos(a, b[1:], n-1) || typos(a[1:], b[1:], n-1))
}

// in returns the place of name in p. The names of backends, routes and groups
// are logged as they are, as everywhere.
func (p place) in(name string) place {
	if !plainName.MatchString(name) {
		name = strconv.Quote(name)
	}
	return place{joinPath(p.path, name), joinPath(p.log, name)}
}

// unknown returns the place of the unknown setting name in p.
func (p place) unknown(name string) place {
	out := p.in(name)
	if !likeSetting(name) {
		out.log = joinPath(p.log, fmt.Sprintf("<name len=%d>", len(name)))
	}
	return out
}

func (p place) at(index int) place {
	i := fmt.Sprintf("[%d]", index)
	return place{p.path + i, p.log + i}
}

// visit is one node read as one type. Aliases can lead to the same one again,
// even from inside itself.
type visit struct {
	node *yaml.Node
	typ  reflect.Type
}

type unknownWalk struct {
	seen  map[visit]bool
	found []UnknownSetting
	log   []string
}

// value checks a node that the decoder reads as typ. A node of another kind
// than typ needs is the decoder's to refuse.
func (w *unknownWalk) value(n *yaml.Node, typ reflect.Type, at place) {
	n = resolveAlias(n)
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if n == nil || typ == yamlNodeType || w.seen[visit{n, typ}] {
		return
	}
	w.seen[visit{n, typ}] = true
	switch typ.Kind() {
	case reflect.Struct:
		if n.Kind == yaml.MappingNode {
			w.block(n, typ, at)
		}
	case reflect.Slice, reflect.Map:
		switch n.Kind {
		case yaml.SequenceNode:
			for i, e := range n.Content {
				w.value(e, typ.Elem(), at.at(i))
			}
		case yaml.MappingNode: // a map, or the map form of backends and routes
			for i := 0; i+1 < len(n.Content); i += 2 {
				// The map form has no merge keys: the loader reads one as a name.
				if typ.Kind() == reflect.Map && isMergeKey(n.Content[i]) {
					w.merged(n.Content[i+1], typ, at)
					continue
				}
				w.value(n.Content[i+1], typ.Elem(), at.in(n.Content[i].Value))
			}
		}
	}
}

// merged checks the mapping, or the sequence of mappings, of a merge key in a
// mapping that the decoder reads as typ.
func (w *unknownWalk) merged(n *yaml.Node, typ reflect.Type, at place) {
	mappings := []*yaml.Node{n}
	if n = resolveAlias(n); n.Kind == yaml.SequenceNode {
		mappings = n.Content
	}
	for _, m := range mappings {
		w.value(m, typ, at)
	}
}

// block checks the keys of a mapping that the decoder reads as the struct typ,
// those that merge keys bring in included.
func (w *unknownWalk) block(n *yaml.Node, typ reflect.Type, at place) {
	fields := yamlFields(typ)
next:
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if isMergeKey(k) {
			w.merged(v, typ, at)
			continue
		}
		name := resolveAlias(k).Value
		for _, f := range fields {
			if f.key == name {
				w.value(v, f.typ, at.in(name))
				continue next
			}
		}
		p := at.unknown(name)
		w.found = append(w.found, UnknownSetting{Path: p.path, Line: k.Line})
		w.log = append(w.log, atLine(p.log, k.Line))
	}
}
