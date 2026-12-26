package config

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/wentbackward/hikyaku/internal/capture"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// ── Published schema ─────────────────────────────────────────────────────────
//
// CurrentSchema describes every setting of the configuration for programs that
// build forms, checks or documentation from it. It has no list of its own:
//
//   - the settings and their types come from the config structs;
//   - the defaults come from applyDefaults and the getters (defaultSettings);
//   - reloadable comes from nonReloadable (reload.go);
//   - the rest (meaning, limits, allowed values, references) is in
//     settingInfo (schema_settings.go), once per field.

// SettingType is the YAML type of a setting's value.
type SettingType string

// Setting types.
const (
	TypeObject  SettingType = "object" // a block with settings of its own
	TypeList    SettingType = "list"
	TypeMap     SettingType = "map" // names chosen by the operator
	TypeString  SettingType = "string"
	TypeInteger SettingType = "integer"
	TypeNumber  SettingType = "number"
	TypeBoolean SettingType = "boolean"
	TypeAny     SettingType = "any" // any YAML value
)

// What a setting's value refers to (Setting.Ref).
const (
	RefBackend = "backend" // the id of an entry of backends
	RefGroup   = "group"   // a name in groups
	RefRoute   = "route"   // a virtual_model or alias of an entry of routes
	RefFile    = "file"    // a file on the proxy's machine
	RefFolder  = "folder"  // a folder on the proxy's machine
)

// Schema describes the configuration that one build of the proxy accepts.
type Schema struct {
	// Version identifies the content: two schemas with the same version are
	// the same. It says nothing about which one is newer.
	Version string `json:"version"`
	// Hardened reports which build the schema is of.
	Hardened bool `json:"hardened"`
	// Settings lists every setting, a block before the settings in it, in
	// the order of the documentation.
	Settings []Setting `json:"settings"`
	// Rules lists the conditions between settings that the proxy enforces
	// and that the limits of one setting cannot express.
	Rules []Rule `json:"rules"`
}

// Setting describes one setting. Every string value may contain ${NAME}
// references, and an empty string is the same as leaving the setting out.
type Setting struct {
	// Path is the setting's place in the document: keys joined with dots,
	// "[]" for the entries of a list and "*" for the names in a map, as in
	// "backends[].headers.add" and "groups.*.strategy". Without either it is
	// the path NonReloadableFields uses.
	Path string `json:"path"`
	// Type is the type of the value; Items that of each entry of a list or a
	// map, whose Values, Min, Max and Ref are then about the entries.
	Type  SettingType `json:"type"`
	Items SettingType `json:"items,omitempty"`
	// AlsoAccepts describes a second form in which the value may be written.
	AlsoAccepts string `json:"also_accepts,omitempty"`
	Description string `json:"description"`
	// Required: the block the setting is in does not load without it.
	Required bool `json:"required,omitempty"`
	// Default is the value in effect when the setting is left out; absent
	// when there is none. DefaultNote describes a default that depends on
	// other settings.
	Default     any    `json:"default,omitempty"`
	DefaultNote string `json:"default_note,omitempty"`
	// InheritsFrom is the path of the setting whose value applies when this
	// one is left out.
	InheritsFrom string `json:"inherits_from,omitempty"`
	// ZeroIsUnset: an explicit 0 is the same as leaving the setting out.
	ZeroIsUnset bool `json:"zero_is_unset,omitempty"`
	// Values are the allowed values. In "header:<NAME>" the part in angle
	// brackets stands for a text the operator chooses.
	Values []string `json:"values,omitempty"`
	// Min and Max are the limits, themselves allowed unless Exclusive.
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Exclusive bool     `json:"exclusive,omitempty"`
	// Enforced: a document with a value outside Values, Min and Max, or with
	// a Ref to something that does not exist, does not load. Otherwise it
	// loads, and does not do what the operator meant. A Ref that only strict
	// mode refuses is not Enforced; a Rule with StrictOnly covers it.
	Enforced bool `json:"enforced,omitempty"`
	// Ref is what the value refers to: one of the Ref constants, or "".
	Ref string `json:"ref,omitempty"`
	// Reloadable: a reload applies a change. A document that changes a
	// setting without it is refused until the process restarts. A block is
	// reloadable when everything in it is.
	Reloadable bool `json:"reloadable"`
	// Secret: the value is or may hold a credential. It must not be shown.
	Secret bool `json:"secret,omitempty"`
	// MayHoldLogin: the value is a URL that may contain user:password@. Show
	// it without that part, as SafeURL does.
	MayHoldLogin bool `json:"may_hold_login,omitempty"`
	// NoEffect: this build accepts the setting and ignores it.
	NoEffect bool `json:"no_effect,omitempty"`
	// Hardened says how the hardened build differs for this setting. It is
	// the same text in the schema of both builds.
	Hardened string `json:"hardened,omitempty"`
}

// Rule is one condition between settings that the proxy enforces, at load or
// when a configuration is put into service (ValidateListenPolicy).
type Rule struct {
	ID       string   `json:"id"`
	Settings []string `json:"settings"` // the paths it is about
	Text     string   `json:"text"`
	// StrictOnly: only strict mode refuses a document that breaks the rule.
	// Otherwise it loads with a warning.
	StrictOnly bool `json:"strict_only,omitempty"`
}

// CurrentSchema returns the schema of the running build, a fresh copy.
func CurrentSchema() Schema { return schemaFor(hardenedBuild) }

// schemaFor builds the schema of the inspect or the hardened build.
func schemaFor(hardened bool) Schema {
	w := schemaWalk{hardened: hardened, explicitZero: map[string]bool{}}
	leafPaths("", reflect.TypeOf(explicitPorts{}), func(p string) { w.explicitZero[p] = true })
	w.object("", reflect.TypeOf(Config{}), reflect.ValueOf(*defaultSettings()), blockInfo{})
	s := Schema{Hardened: hardened, Settings: w.settings, Rules: schemaRules(hardened)}
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err) // plain data: cannot fail
	}
	sum := sha256.Sum256(raw)
	s.Version = hex.EncodeToString(sum[:])
	return s
}

type schemaWalk struct {
	hardened     bool
	explicitZero map[string]bool // integers whose explicit 0 differs from unset
	settings     []Setting
}

// blockInfo is what the settings in a block take over from it.
type blockInfo struct {
	noEffect bool
	hardened string
}

// object adds the settings of a struct type at path; defaults is a value of
// that type holding them, or the zero Value where there are none.
func (w *schemaWalk) object(path string, typ reflect.Type, defaults reflect.Value, in blockInfo) {
	for _, f := range yamlFields(typ) {
		p := joinPath(path, f.key)
		if slices.Contains(refusedSettings, p) {
			continue
		}
		var def reflect.Value
		if defaults.IsValid() {
			def = defaults.Field(f.index)
		}
		w.setting(p, f.typ, def, settingInfo[typ][f.key], in)
	}
}

func (w *schemaWalk) setting(path string, typ reflect.Type, def reflect.Value, i info, in blockInfo) {
	pointer := typ.Kind() == reflect.Pointer && typ != yamlNodePtr
	if pointer {
		typ = typ.Elem()
		if def.IsValid() {
			def = def.Elem() // the zero Value for nil
		}
	}
	s := Setting{
		Path: path, Description: i.text, AlsoAccepts: i.alsoAccepts, Required: i.required, DefaultNote: i.defaultNote,
		Values: slices.Clone(i.values), Min: cloneLimit(i.min), Max: cloneLimit(i.max), Exclusive: i.exclusive, Enforced: i.enforced,
		Ref: i.ref, Secret: i.secret, MayHoldLogin: i.mayHoldLogin, InheritsFrom: inheritedFrom(path),
		NoEffect: in.noEffect || i.noEffect || slices.Contains(ignoredSettings, path),
		Hardened: i.hardened,
	}
	if s.Hardened == "" {
		s.Hardened = in.hardened
	}
	if w.hardened {
		s.NoEffect = s.NoEffect || i.hardenedIgnores
		if i.hardenedMax != nil {
			s.Max = cloneLimit(i.hardenedMax)
		}
	}
	s.Reloadable = !slices.ContainsFunc(nonReloadable, func(f startupOnly) bool {
		return f.path == path || strings.HasPrefix(f.path, path+".")
	})

	entry, entryDef := typ, reflect.Value{}
	at := len(w.settings)
	w.settings = append(w.settings, s)
	below := blockInfo{noEffect: s.NoEffect, hardened: s.Hardened}
	switch s.Type = settingType(typ); s.Type {
	case TypeObject:
		w.object(path, typ, def, below)
	case TypeList, TypeMap:
		entry = typ.Elem()
		if entry.Kind() == reflect.Pointer {
			entry = entry.Elem()
		}
		if s.Items = settingType(entry); s.Items != TypeObject {
			break
		}
		suffix := "[]"
		if s.Type == TypeMap {
			suffix = ".*"
		}
		// defaultSettings has one entry in each list and map of blocks that
		// has defaults.
		if def.IsValid() && def.Len() > 0 {
			if s.Type == TypeMap {
				entryDef = def.MapIndex(def.MapKeys()[0])
			} else {
				entryDef = def.Index(0)
			}
			entryDef = reflect.Indirect(entryDef)
		}
		w.object(path+suffix, entry, entryDef, below)
	case TypeAny:
	default:
		if s.InheritsFrom != "" {
			s.ZeroIsUnset = !pointer && (s.Type == TypeInteger || s.Type == TypeNumber)
			break
		}
		s.Default = defaultValue(def, s.Type)
		if s.Required || s.DefaultNote != "" {
			s.Default = nil
		}
		s.ZeroIsUnset = !pointer && (s.Type == TypeInteger || s.Type == TypeNumber) &&
			!w.explicitZero[path] && s.Default != nil && !def.IsZero()
	}
	w.settings[at] = s
}

func cloneLimit(n *float64) *float64 {
	if n == nil {
		return nil
	}
	return limit(*n)
}

// defaultValue is v as the value of Setting.Default; nil for no default.
func defaultValue(v reflect.Value, typ SettingType) any {
	switch {
	case typ == TypeBoolean:
		return v.IsValid() && v.Bool()
	case !v.IsValid():
		return nil
	case typ == TypeInteger:
		return int(v.Int())
	case typ == TypeNumber:
		return v.Float()
	case v.String() == "":
		return nil
	}
	return v.String()
}

var (
	yamlNodeType = reflect.TypeOf(yaml.Node{})
	yamlNodePtr  = reflect.TypeOf((*yaml.Node)(nil))
)

func settingType(typ reflect.Type) SettingType {
	switch typ.Kind() {
	case reflect.Struct:
		return TypeObject
	case reflect.Slice:
		return TypeList
	case reflect.Map:
		return TypeMap
	case reflect.String:
		return TypeString
	case reflect.Int:
		return TypeInteger
	case reflect.Float64:
		return TypeNumber
	case reflect.Bool:
		return TypeBoolean
	}
	return TypeAny // interface{}, *yaml.Node
}

// yamlField is one setting of a config struct.
type yamlField struct {
	key   string
	typ   reflect.Type
	index int
}

// yamlFields lists the settings of a config struct type, as the YAML decoder
// names them.
func yamlFields(typ reflect.Type) []yamlField {
	out := make([]yamlField, 0, typ.NumField())
	for i := range typ.NumField() {
		sf := typ.Field(i)
		if !sf.IsExported() {
			continue
		}
		key, _, _ := strings.Cut(sf.Tag.Get("yaml"), ",")
		if key == "" {
			key = strings.ToLower(sf.Name)
		}
		if key != "-" {
			out = append(out, yamlField{key: key, typ: sf.Type, index: i})
		}
	}
	return out
}

// leafPaths calls f with the path of every setting below typ that is no block.
func leafPaths(path string, typ reflect.Type, f func(string)) {
	for _, field := range yamlFields(typ) {
		p := joinPath(path, field.key)
		if field.typ.Kind() == reflect.Struct {
			leafPaths(p, field.typ, f)
		} else {
			f(p)
		}
	}
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// inheritance maps a setting, or a block with everything in it, to where its
// value comes from when it is left out, as the getters resolve it.
var inheritance = []struct{ path, from string }{
	{"routes[].drop_empty_content", "backends[].drop_empty_content"},
	{"backends[].drop_empty_content", "server.drop_empty_content"},
	{"routes[].defenders", "defenders"},
	{"groups.*.monitoring.alive.unhealthy_after", "groups.*.health_check.unhealthy_after"},
	{"groups.*.monitoring.metrics", "load_balancing.metrics"},
	{"groups.*.monitoring.flow_tracking", "load_balancing.flow_tracking"},
	{"groups.*.monitoring.recovery", "load_balancing.recovery"},
}

// notInherited are the settings in an inheriting block that do not inherit.
var notInherited = []string{
	"routes[].defenders.zero_content_detection.enabled", // a block without it is off
	"routes[].defenders.loop_detection",
}

func inheritedFrom(path string) string {
	if slices.Contains(notInherited, path) {
		return ""
	}
	for _, i := range inheritance {
		if rest, ok := strings.CutPrefix(path, i.path); ok && (rest == "" || rest[0] == '.') {
			return i.from + rest
		}
	}
	return ""
}

// defaultSettings returns a configuration that holds the default of every
// setting: what applyDefaults fills in, what the getters resolve an empty
// block to, and the few defaults that the code using a setting applies.
func defaultSettings() *Config {
	zeroContent := &ZeroContentDetectionConfig{}
	streamLoop := &StreamLoopDetectionConfig{Samples: &StreamLoopSamplesConfig{}}
	c := &Config{
		Defenders: DefenderConfig{ZeroContentDetection: zeroContent, StreamLoopDetection: streamLoop},
		Backends:  []Backend{{URLJoin: "openai"}},
		Routes:    []Route{{}},
		Groups:    map[string]*GroupConfig{"": {}},
	}
	applyDefaults(c, explicitPorts{})

	if c.MinTLS() == tls.VersionTLS13 {
		c.Server.MinTLSVersion = "1.3"
	}
	level, drop := logger.LevelError, c.ShouldDropEmptyContent(nil, nil)
	c.Server.LogLevel, c.Server.DropEmptyContent = &level, &drop
	c.SigMessageCapture.MaxMessages = capture.DefaultMaxMessages

	*zeroContent = c.GetZeroContentDetection(nil)
	loop, samples := c.GetStreamLoopDetection(nil), c.StreamLoopSamples()
	*streamLoop = StreamLoopDetectionConfig{
		Enabled: &loop.Enabled,
		Channels: StreamLoopChannelsConfig{
			Reasoning: loop.Reasoning.settings(), Content: loop.Content.settings(),
		},
		Samples: &StreamLoopSamplesConfig{MaxSamples: &samples.MaxSamples},
	}

	c.LoadBalancing = LoadBalancingConfig{
		Metrics: c.GetMetricsConfig(nil), FlowTracking: c.GetFlowTracking(nil), Recovery: c.GetRecovery(nil),
	}
	g := c.Groups[""]
	g.HealthCheck.Enabled = "true"
	g.MetricsScrape = MetricsScrapeConfig{
		Enabled: "false", IntervalSeconds: g.GetScrapeInterval(), Path: g.GetScrapePath(), StaleThresholdSeconds: g.GetStaleThreshold(),
	}
	g.Monitoring = &GroupMonitoringConfig{Alive: &AliveConfig{Probes: []AliveProbe{{}}}}
	alive := c.GetAliveConfig(g)
	alive.Enabled = "true"
	g.Monitoring.Alive = &alive
	return c
}

// settings is c in the form it has in the document.
func (c StreamLoopChannel) settings() *StreamLoopChannelConfig {
	return &StreamLoopChannelConfig{
		Mode: c.Mode, WindowChars: &c.WindowChars, WarmupWindows: &c.WarmupWindows,
		Threshold: &c.Threshold, ConsecutiveWindows: &c.ConsecutiveWindows, HardThreshold: &c.HardThreshold,
	}
}
