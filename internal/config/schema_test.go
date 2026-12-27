package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/wentbackward/hikyaku/internal/capture"
	"github.com/wentbackward/hikyaku/internal/logger"
)

// These tests hold the published schema against what the loader, the getters
// and the reload rules do with a document. They walk the schema itself, so a
// new setting joins them without an entry here.

// setIn sets the setting at a schema path in doc, creating what is missing on
// the way: one entry per list, the entry "g" per map. A nil value removes it.
func setIn(doc map[string]any, path string, value any) {
	key, rest, nested := strings.Cut(path, ".")
	name, isList := strings.CutSuffix(key, "[]")
	switch {
	case !nested && isList:
		doc[name] = []any{value}
	case !nested && value == nil:
		delete(doc, key)
	case !nested:
		doc[key] = value
	case isList:
		list, _ := doc[name].([]any)
		if len(list) == 0 {
			list = []any{map[string]any{}}
			doc[name] = list
		}
		setIn(list[0].(map[string]any), rest, value)
	default:
		next, _ := doc[key].(map[string]any)
		if next == nil {
			next = map[string]any{}
			doc[key] = next
		}
		if after, ok := strings.CutPrefix(rest, "*."); ok {
			rest = "g." + after
		} else if rest == "*" {
			rest = "g"
		}
		setIn(next, rest, value)
	}
}

// companions are the other settings a setting needs before it can be tried on
// its own; nil removes one.
var companions = map[string]map[string]any{
	"backends[].id":               {"routes[].backend": nil, "routes[].backend_group": "g"},
	"backends[].ports":            {"backends[].id": "b{port}", "backends[].base_url": "https://provider.example:{port}", "routes[].backend": nil, "routes[].backend_group": "g"},
	"routes[].backend_group":      {"routes[].backend": nil},
	"routes[].auto_route.text":    {"routes[].auto_route.vision": "m"},
	"routes[].auto_route.vision":  {"routes[].auto_route.text": "m"},
	"server.max_response_line_mb": {"server.max_response_body_mb": MaxResponseBodyMBLimit},
}

// docWith returns a document that loads, with the given schema paths set.
func docWith(t *testing.T, path string, value any) string {
	t.Helper()
	doc := map[string]any{
		"backends": []any{map[string]any{"id": "b", "type": "anthropic", "base_url": "https://provider.example", "group": "g"}},
		"routes":   []any{map[string]any{"virtual_model": "m", "backend": "b"}},
		"groups":   map[string]any{"g": map[string]any{}},
	}
	for p, v := range companions[path] {
		setIn(doc, p, v)
	}
	// Each threshold is tried with the other out of its way.
	if channel, ok := strings.CutSuffix(path, ".hard_threshold"); ok {
		setIn(doc, channel+".threshold", 0.9999)
	} else if channel, ok := strings.CutSuffix(path, ".threshold"); ok {
		setIn(doc, channel+".hard_threshold", 0.0001)
	}
	setIn(doc, path, value)
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// omitted is docWith with the setting left out, but the block it is in given.
func omitted(t *testing.T, path string) string {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(docWith(t, path, "x")), &doc); err != nil {
		t.Fatal(err)
	}
	setIn(doc, path, nil)
	switch path { // a route keeps one target
	case "routes[].backend":
		setIn(doc, "routes[].backend_group", "g")
	case "routes[].backend_group":
		setIn(doc, "routes[].backend", "b")
	}
	out, _ := yaml.Marshal(doc)
	return string(out)
}

// scalars calls f for every setting with a single value.
func scalars(t *testing.T, f func(t *testing.T, s Setting)) {
	t.Helper()
	n, settings := 0, CurrentSchema().Settings
	for i := range settings {
		s := settings[i]
		switch s.Type {
		case TypeString, TypeInteger, TypeNumber, TypeBoolean:
			n++
			t.Run(s.Path, func(t *testing.T) { f(t, s) })
		}
	}
	if n < 100 {
		t.Fatalf("the schema has only %d settings with a single value", n)
	}
}

// settingAt returns the schema's setting at path.
func settingAt(t *testing.T, path string) Setting {
	t.Helper()
	settings := CurrentSchema().Settings
	if i := slices.IndexFunc(settings, func(s Setting) bool { return s.Path == path }); i >= 0 {
		return settings[i]
	}
	t.Fatalf("the schema has no setting %s", path)
	return Setting{}
}

// A setting added to a config type without a description fails here, in both
// builds' schemas; so does a description that is left over.
func TestSchema_DescribesEverySetting(t *testing.T) {
	for _, hardened := range []bool{false, true} {
		for _, s := range schemaFor(hardened).Settings {
			if s.Description == "" {
				t.Errorf("setting %s has no description: add it to settingInfo (schema_settings.go)", s.Path)
			}
		}
	}
	for typ, infos := range settingInfo {
		for key := range infos {
			if !slices.ContainsFunc(yamlFields(typ), func(f yamlField) bool { return f.key == key }) {
				t.Errorf("settingInfo describes %s.%s, which is not a setting", typ.Name(), key)
			}
		}
	}
}

// Every value the schema allows loads, and a value outside its limits is
// refused exactly when the schema says that the loader refuses it.
func TestSchema_LimitsAgreeWithTheLoader(t *testing.T) {
	scalars(t, func(t *testing.T, s Setting) {
		try := func(v any, allowed bool) {
			t.Helper()
			_, err := Parse([]byte(docWith(t, s.Path, v)))
			if want := allowed || !s.Enforced; (err == nil) != want {
				t.Errorf("%v: loads = %v, want %v (%v)", v, err == nil, want, err)
			}
		}
		for _, v := range s.Values {
			try(strings.ReplaceAll(v, "<NAME>", "X-Session"), true)
		}
		switch s.Type {
		case TypeBoolean:
			try(true, true)
			try(false, true)
		case TypeString:
			try("bogus", s.Values == nil && s.Ref == "" || s.Ref == RefFile || s.Ref == RefFolder)
		default:
			step := 1.0
			if s.Type == TypeNumber {
				step = 0.001
			}
			inside := 0.0
			if s.Exclusive {
				inside = step
			}
			num := func(f float64) any {
				if s.Type == TypeInteger {
					return int(f)
				}
				return f
			}
			if s.Min != nil {
				try(num(*s.Min+inside), true)
				if below := *s.Min + inside - step; below != 0 || !s.ZeroIsUnset {
					try(num(below), false)
				}
			} else {
				try(num(-1), true)
			}
			if s.Max != nil {
				try(num(*s.Max-inside), true)
				try(num(*s.Max-inside+step), false)
			} else {
				try(num(1<<30), true)
			}
			if s.ZeroIsUnset {
				try(0, true)
			}
		}
	})
}

func TestSchema_RequiredAgreesWithTheLoader(t *testing.T) {
	scalars(t, func(t *testing.T, s Setting) {
		if _, err := Parse([]byte(omitted(t, s.Path))); (err != nil) != s.Required {
			t.Errorf("required = %v, but without it the loader says: %v", s.Required, err)
		}
	})
}

// behavior is what the loaded document makes the proxy do, as the getters
// report it, with the raw values they stand for taken out.
func behavior(t *testing.T, doc string) []any {
	t.Helper()
	c, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("%v\n%s", err, doc)
	}
	r, b, g := c.Routes[0], c.Backends[0], *c.Groups["g"]
	s := c.Server
	s.MinTLSVersion, s.LogLevel, s.DropEmptyContent = "", nil, nil
	rawRoute, rawBackend, rawGroup := r, b, g
	rawRoute.Defenders, rawRoute.DropEmptyContent, rawBackend.Defenders, rawBackend.DropEmptyContent = nil, nil, nil, nil
	rawGroup.MetricsScrape, rawGroup.Monitoring = MetricsScrapeConfig{}, nil
	return []any{
		s, c.Telemetry, c.Journal, c.SigMessageCapture, rawRoute, rawBackend, rawGroup,
		c.MinTLS(), logger.Level(c.Server.LogLevel), c.StreamLoopSamples(),
		c.GetZeroContentDetection(&r), c.GetStreamLoopDetection(&r), c.ShouldDropEmptyContent(&r, &b),
		c.GetZeroContentDetection(nil), c.GetStreamLoopDetection(nil), c.ShouldDropEmptyContent(nil, nil),
		c.GetAliveConfig(&g), c.GetMetricsConfig(&g), c.GetFlowTracking(&g), c.GetRecovery(&g),
		c.GetMetricsConfig(nil), c.GetFlowTracking(nil), c.GetRecovery(nil),
		g.ScrapeEnabled(), g.ScrapeAuto(), g.GetScrapeInterval(), g.GetScrapePath(), g.GetStaleThreshold(),
	}
}

// defaultsElsewhere are the settings whose default is applied by the code that
// uses them, not by this package: their raw value stays empty.
var defaultsElsewhere = []string{
	"backends[].url_join",               // proxy: TestSchema_URLJoinDefault
	"groups.*.health_check.enabled",     // balancer: anything but "false" is on
	"groups.*.monitoring.alive.enabled", // likewise
	"sig_message_capture.max_messages",  // capture.New
}

// Writing a default out changes nothing, and an explicit 0 equals leaving the
// setting out exactly when the schema says so.
func TestSchema_DefaultsAgreeWithTheLoader(t *testing.T) {
	scalars(t, func(t *testing.T, s Setting) {
		if s.Required || slices.Contains(defaultsElsewhere, s.Path) {
			return
		}
		unset := behavior(t, omitted(t, s.Path))
		if s.Default != nil {
			if got := behavior(t, docWith(t, s.Path, s.Default)); !reflect.DeepEqual(got, unset) {
				t.Errorf("the default %v written out gives\n%+v\nleft out\n%+v", s.Default, got, unset)
			}
		}
		if s.Type != TypeInteger && s.Type != TypeNumber || s.NoEffect {
			return
		}
		if s.Enforced && s.Min != nil && *s.Min >= 0 && (*s.Min > 0 || s.Exclusive) && !s.ZeroIsUnset {
			return // 0 is refused: TestSchema_LimitsAgreeWithTheLoader
		}
		same := reflect.DeepEqual(behavior(t, docWith(t, s.Path, 0)), unset)
		if zeroDefault := s.Default == 0 || s.Default == 0.0; same != (s.ZeroIsUnset || zeroDefault) {
			t.Errorf("0 equals unset: %v; the schema says zero_is_unset %v, default %v", same, s.ZeroIsUnset, s.Default)
		}
	})
}

// The defaults operators rely on, as literals: the test above only compares
// two readings of the code.
func TestSchema_KnownDefaults(t *testing.T) {
	for path, want := range map[string]any{
		"server.port":                             4000,
		"server.host":                             "0.0.0.0",
		"server.min_tls_version":                  defaultMinTLS(hardenedBuild),
		"server.max_response_line_mb":             16,
		"server.drop_empty_content":               false,
		"telemetry.prometheus.host":               "127.0.0.1",
		"sig_message_capture.max_messages":        5,
		"backends[].timeout_seconds":              300,
		"backends[].max_concurrency":              0,
		"backends[].url_join":                     "openai",
		"groups.*.strategy":                       "sticky_least_loaded",
		"load_balancing.recovery.ramp_up_seconds": 60,
		"defenders.stream_loop_detection.channels.reasoning.threshold":          0.4,
		"defenders.stream_loop_detection.channels.content.mode":                 "shadow",
		"defenders.stream_loop_detection.samples.max_samples":                   100,
		"defenders.zero_content_detection.min_user_content_chars":               1,
		"defenders.zero_content_detection.min_total_input_tokens":               2000,
		"groups.*.monitoring.alive.interval_seconds":                            60,
		"routes[].defenders.stream_loop_detection.channels.reasoning.threshold": nil, // inherited
	} {
		if got := settingAt(t, path).Default; got != want {
			t.Errorf("%s: default %v (%T), want %v", path, got, got, want)
		}
	}
}

// another returns an allowed value of s that is not its default.
func another(s Setting) any {
	switch s.Type {
	case TypeBoolean:
		return s.Default != true
	case TypeInteger:
		if n, ok := s.Default.(int); ok && s.Max != nil && float64(n+1) > *s.Max {
			return n - 1
		} else if ok {
			return n + 1
		}
		return 7
	case TypeNumber:
		if f, ok := s.Default.(float64); ok {
			return f + 0.01
		}
		return 0.25
	}
	for _, v := range s.Values {
		if v != s.Default && !strings.Contains(v, "<") {
			return v
		}
	}
	return "/other"
}

// The schema says "a reload applies it" of exactly the settings whose change
// ApplyConfig does not refuse.
func TestSchema_ReloadableAgreesWithTheReload(t *testing.T) {
	scalars(t, func(t *testing.T, s Setting) {
		if s.Required || s.Ref == RefBackend {
			return // a change of these is a change of the list they are in
		}
		live := mustParse(t, omitted(t, s.Path))
		next := mustParse(t, docWith(t, s.Path, another(s)))
		if refused := NonReloadableChanges(live, next); (len(refused) == 0) != s.Reloadable {
			t.Errorf("reloadable = %v, but a change to %v is refused for %v", s.Reloadable, another(s), refused)
		}
	})
}

// A setting that inherits behaves, left out, as if it had the value of the
// setting it names.
func TestSchema_InheritanceAgreesWithTheGetters(t *testing.T) {
	resolved := func(doc string) []any {
		c := mustParse(t, doc)
		r, b, g := &c.Routes[0], &c.Backends[0], c.Groups["g"]
		return []any{c.ShouldDropEmptyContent(r, b), c.GetZeroContentDetection(r), c.GetStreamLoopDetection(r),
			c.GetMetricsConfig(g), c.GetFlowTracking(g), c.GetRecovery(g), c.GetAliveConfig(g).UnhealthyAfter}
	}
	n := 0
	scalars(t, func(t *testing.T, s Setting) {
		if s.InheritsFrom == "" {
			return
		}
		n++
		from := settingAt(t, s.InheritsFrom)
		for from.InheritsFrom != "" {
			from = settingAt(t, from.InheritsFrom)
		}
		value := another(from)
		inherited, own := resolved(docWith(t, s.InheritsFrom, value)), resolved(docWith(t, s.Path, value))
		if !reflect.DeepEqual(inherited, own) {
			t.Errorf("%s: %v gives\n%+v\nits own value\n%+v", s.InheritsFrom, value, inherited, own)
		}
		if reflect.DeepEqual(own, resolved(omitted(t, s.Path))) {
			t.Errorf("the value %v changes nothing: the comparison above says nothing", value)
		}
	})
	if n < 20 {
		t.Errorf("only %d settings inherit", n)
	}
}

// ruleBreakers has, per rule of the schema, documents that break only it.
var ruleBreakers = map[string][]map[string]any{
	"one_default_backend": {{"backends": []any{map[string]any{"id": "b", "type": "openai", "base_url": "https://h", "default": true}, map[string]any{"id": "c", "type": "openai", "base_url": "https://h", "default": true}}}},
	"unique_model_names":  {{"routes[].alias": "m"}, {"routes": []any{map[string]any{"virtual_model": "m", "backend": "b"}, map[string]any{"virtual_model": "m", "backend": "b"}}}},
	"model_family": {
		{"routes[].virtual_model": "a*b"},
		{"routes[].virtual_model": "*"},
		{"routes[].virtual_model": "a**"},
		{"routes[].alias": "a-*"},
		{"routes[].examples": []any{"m"}},
		{"routes[].virtual_model": "a-*", "routes[].examples": []any{"b-1"}},
		{"routes[].virtual_model": "a-*", "routes[].examples": []any{"a-*"}},
		{"routes[].virtual_model": "a-*", "routes[].alias": "b"},
		{"routes[].virtual_model": "a-*", "routes[].real_model": "x"},
		{"routes[].virtual_model": "a-*", "routes[].auto_route.text": "x", "routes[].auto_route.vision": "x"},
	},
	"one_route_target":         {{"routes[].backend_group": "g"}, {"routes[].backend": nil}},
	"one_system_prompt_change": {{"routes[].system_prompt.prepend": "a", "routes[].system_prompt.append": "b"}},
	"unique_backend_ids":       {{"backends": []any{map[string]any{"id": "b", "type": "openai", "base_url": "https://h", "group": "g"}, map[string]any{"id": "b", "type": "openai", "base_url": "https://i"}}}},
	"known_names":              {{"backends[].group": "x"}, {"routes[].backend": nil, "routes[].backend_group": "x"}, {"routes[].auto_route.text": "x", "routes[].auto_route.vision": "m"}},
	"port_placeholder":         {{"backends[].ports": 4000}, {"backends[].ports": 4000, "backends[].id": "b{port}"}},
	"line_within_body":         {{"server.max_response_body_mb": 4, "server.max_response_line_mb": 5}},
	"hard_threshold_below_threshold": {
		{"defenders.stream_loop_detection.channels.content.hard_threshold": 0.31},
		{"routes[].defenders.stream_loop_detection.channels.reasoning.threshold": 0.29},
	},
	"caller_authorization": {
		{"backends[].forward_caller_authorization": true, "backends[].type": "openai"},
		{"backends[].forward_caller_authorization": true, "backends[].api_key": "k"},
		{"backends[].forward_caller_authorization": true, "server.api_key": "k"},
		{"backends[].forward_caller_authorization": true, "backends[].base_url": "http://provider.example"},
		{"backends[].forward_caller_authorization": true, "backends[].headers.remove": []any{"Authorization"}},
		{"backends[].forward_caller_authorization": true, "routes[].headers.add": map[string]any{"X-Api-Key": "k"}},
		{"backends[].forward_caller_authorization": true, "groups.*.affinity.key": "header:Authorization"},
	},
	"probe_path": {
		{"groups.*.health_check.path": "@other:80/x"},
		{"groups.*.metrics_scrape.path": "//other/x"},
		{"groups.*.monitoring.alive.probes[].path": "http://other/x"},
	},
	"gateway_tls":         {{"server.allow_plaintext": false}, {"server.allow_plaintext": false, "server.tls.cert": "/c"}},
	"metrics_tls":         {{"telemetry.prometheus.enabled": true, "telemetry.prometheus.host": "0.0.0.0"}},
	"hardened_openai_tls": {{"backends[].type": "openai", "backends[].base_url": "http://provider.example"}},
}

// Every rule the schema states is one that the loader or the listen policy
// refuses to break, and names only settings that exist.
func TestSchema_RulesAreEnforced(t *testing.T) {
	refused := func(sets map[string]any, opts ...ParseOption) error {
		doc := map[string]any{}
		if err := yaml.Unmarshal([]byte(docWith(t, "server.tls.cert", "/c")), &doc); err != nil {
			t.Fatal(err)
		}
		setIn(doc, "server.tls.key", "/k")
		if _, ok := sets["server.allow_plaintext"]; ok {
			delete(doc, "server")
		}
		for p, v := range sets {
			setIn(doc, p, v)
		}
		raw, _ := yaml.Marshal(doc)
		c, err := Parse(raw, opts...)
		if err != nil {
			return err
		}
		return c.ValidateListenPolicy()
	}
	if err := refused(nil); err != nil {
		t.Fatalf("the base document is refused: %v", err)
	}
	ids := map[string]bool{}
	for _, r := range CurrentSchema().Rules {
		ids[r.ID] = true
		if len(ruleBreakers[r.ID]) == 0 {
			t.Errorf("rule %s has no document here that breaks it", r.ID)
		}
		for _, sets := range ruleBreakers[r.ID] {
			if refused(sets, Strict()) == nil {
				t.Errorf("rule %s is not enforced: %v is accepted", r.ID, sets)
			}
			if got := refused(sets); (got == nil) != r.StrictOnly {
				t.Errorf("rule %s: strict_only is %v; without strict mode: %v", r.ID, r.StrictOnly, got)
			}
		}
		for _, p := range r.Settings {
			settingAt(t, p)
		}
		if r.Text == "" {
			t.Errorf("rule %s has no text", r.ID)
		}
	}
	for id := range ruleBreakers {
		if !ids[id] && (hardenedBuild || id != "hardened_openai_tls") {
			t.Errorf("the schema does not state the rule %s", id)
		}
	}
}

// What can hold a credential is marked secret, so that no form, log or export
// built from the schema shows it.
func TestSchema_MarksSecrets(t *testing.T) {
	credential := regexp.MustCompile(`(^|_)(key|token|secret|password)s?$`)
	paths := map[string]bool{"tls.key": true, "affinity.key": true} // a file, a rule
	for _, s := range CurrentSchema().Settings {
		parts := strings.Split(s.Path, ".")
		named := s.Type == TypeString && credential.MatchString(parts[len(parts)-1]) &&
			!paths[strings.Join(parts[max(len(parts)-2, 0):], ".")]
		if want := named || strings.HasSuffix(s.Path, ".headers.add"); s.Secret != want {
			t.Errorf("%s: secret = %v, want %v", s.Path, s.Secret, want)
		}
		if want := strings.HasSuffix(s.Path, "_url"); s.MayHoldLogin != want {
			t.Errorf("%s: may hold a login = %v, want %v", s.Path, s.MayHoldLogin, want)
		}
	}
}

// Where the two builds differ the schema of each says so, and this build's
// schema agrees with this build.
func TestSchema_StatesTheDifferencesBetweenBuilds(t *testing.T) {
	inspect, hardened := schemaFor(false).Settings, schemaFor(true).Settings
	if len(inspect) != len(hardened) {
		t.Fatalf("%d and %d settings: both builds accept the same", len(inspect), len(hardened))
	}
	for i := range inspect {
		if !reflect.DeepEqual(inspect[i], hardened[i]) && (inspect[i].Hardened == "" || hardened[i].Hardened == "") {
			t.Errorf("%s differs between the builds, and the schema does not say how", inspect[i].Path)
		}
	}

	if CurrentSchema().Hardened != hardenedBuild {
		t.Error("CurrentSchema is another build's")
	}
	if got := *settingAt(t, "server.log_level").Max; got != logger.MaxAllowedLevel {
		t.Errorf("log_level: max %v, this build allows %d", got, logger.MaxAllowedLevel)
	}
	c, err := capture.New(capture.Config{Enabled: true, OutputFolder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"enabled", "output_folder", "max_messages"} {
		if s := settingAt(t, "sig_message_capture."+p); s.NoEffect != (c == nil) {
			t.Errorf("%s: no_effect = %v, capture in this build: %v", s.Path, s.NoEffect, c != nil)
		}
	}
	plain := mustParse(t, docWith(t, "server.allow_plaintext", true))
	if s := settingAt(t, "server.allow_plaintext"); s.NoEffect != (plain.ValidateListenPolicy() != nil) {
		t.Errorf("allow_plaintext: no_effect = %v", s.NoEffect)
	}
}

// A file that sets something without effect in every build gets a notice.
func TestSchema_NoticeForSettingsWithoutEffect(t *testing.T) {
	hardened := schemaFor(true).Settings
	n := 0
	for i, s := range schemaFor(false).Settings {
		if !s.NoEffect || !hardened[i].NoEffect || s.Type == TypeObject {
			continue
		}
		n++
		value := another(s)
		if s.Type == TypeAny {
			value = map[string]any{"enabled": true}
		}
		c := mustParse(t, docWith(t, s.Path, value))
		if len(c.Warnings())+len(c.Deprecations()) != 1 {
			t.Errorf("%s: warnings %q, deprecations %q", s.Path, c.Warnings(), c.Deprecations())
		}
	}
	if n < 5 {
		t.Errorf("only %d settings without effect", n)
	}
	if c := mustParse(t, docWith(t, "server.port", 1)); len(c.Warnings()) != 0 {
		t.Errorf("warnings without a cause: %q", c.Warnings())
	}
}

// The schema travels as JSON; its version names its content, so two proxies
// with the same version have the same settings.
func TestSchema_VersionAndJSON(t *testing.T) {
	s := CurrentSchema()
	if s.Version == "" || s.Version != CurrentSchema().Version {
		t.Fatalf("version %q is not stable", s.Version)
	}
	if schemaFor(false).Version == schemaFor(true).Version {
		t.Error("the two builds have one version")
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var back Schema
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(back)
	if !bytes.Equal(again, raw) {
		t.Error("the schema changes on its way through JSON")
	}
	for _, want := range []string{`"path":"backends[].max_concurrency","type":"integer"`, `"default":0`, `"default":false`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the JSON lacks %s", want)
		}
	}
	// A caller may change its copy.
	for i := range s.Settings {
		c := &s.Settings[i]
		c.Path = "changed"
		for _, limit := range []*float64{c.Min, c.Max} {
			if limit != nil {
				*limit = -1
			}
		}
		for j := range c.Values {
			c.Values[j] = "changed"
		}
	}
	for _, r := range s.Rules {
		r.Settings[0] = "changed"
	}
	if after, _ := json.Marshal(CurrentSchema()); !bytes.Equal(after, raw) {
		t.Error("CurrentSchema returns shared memory")
	}
}

// What the loader refuses wherever it is written is not offered.
func TestSchema_LeavesOutRefusedSettings(t *testing.T) {
	for path, value := range map[string]any{
		"routes[].defenders.stream_loop_detection.samples": map[string]any{"folder": "/s"},
		"backends[].defenders.stream_loop_detection":       map[string]any{"enabled": true},
	} {
		if _, err := Parse([]byte(docWith(t, path, value))); err == nil {
			t.Errorf("%s loads", path)
		}
		for _, s := range CurrentSchema().Settings {
			if strings.HasPrefix(s.Path, path) {
				t.Errorf("the schema offers %s", s.Path)
			}
		}
	}
	if len(refusedSettings) != 2 {
		t.Errorf("refusedSettings has %d entries, this test 2: %v", len(refusedSettings), fmt.Sprint(refusedSettings))
	}
}
