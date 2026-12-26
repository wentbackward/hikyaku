package config

import (
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/wentbackward/hikyaku/internal/logger"
)

// parseStrict returns the unknown settings strict mode refuses raw for.
func parseStrict(t *testing.T, raw string) []UnknownSetting {
	t.Helper()
	_, err := Parse([]byte(raw), Strict())
	if err == nil {
		return nil
	}
	var unknown *UnknownSettingsError
	if !errors.As(err, &unknown) {
		t.Fatalf("refused for another reason: %v", err)
	}
	return unknown.Settings
}

// In every block the schema knows, at every depth, an unknown setting is
// refused in strict mode, with its path and line. Without it the document
// loads and the warning names the setting (stream_loop_detection, which has
// always refused unknown keys, still does).
func TestStrict_UnknownSettingInEveryBlock(t *testing.T) {
	const key = "real_modell" // close to a setting, so the log names it
	blocks := []string{""}
	for _, s := range CurrentSchema().Settings {
		switch {
		case s.Type == TypeObject:
			blocks = append(blocks, s.Path+".")
		case s.Items == TypeObject && s.Type == TypeList:
			blocks = append(blocks, s.Path+"[].")
		case s.Items == TypeObject:
			blocks = append(blocks, s.Path+".*.")
		}
	}
	if len(blocks) < 40 {
		t.Fatalf("only %d blocks", len(blocks))
	}
	for _, block := range blocks {
		t.Run(block+key, func(t *testing.T) {
			raw := docWith(t, block+key, 1)
			before, _, _ := strings.Cut(raw, key)
			path := strings.NewReplacer("[]", "[0]", "*", "g").Replace(block + key)
			want := []UnknownSetting{{Path: path, Line: strings.Count(before, "\n") + 1}}

			if got := parseStrict(t, raw); !reflect.DeepEqual(got, want) {
				t.Errorf("strict mode found %v, want %v", got, want)
			}
			cfg, err := Parse([]byte(raw))
			if strings.Contains(block, "stream_loop_detection") {
				if err == nil {
					t.Error("stream_loop_detection accepted an unknown key")
				}
				return
			}
			if strings.Contains(block, "auto_route") {
				return // text and vision are missing
			}
			if err != nil {
				t.Fatalf("without strict mode: %v", err)
			}
			if got := cfg.UnknownSettings(); !reflect.DeepEqual(got, want) {
				t.Errorf("UnknownSettings = %v, want %v", got, want)
			}
			if w := cfg.Warnings(); !slices.ContainsFunc(w, func(line string) bool { return strings.Contains(line, path+" (line ") }) {
				t.Errorf("warnings %q do not name %s", w, path)
			}
		})
	}
}

// Each way YAML can write a setting: the map form of backends and routes,
// merge keys and aliases, several at once. The lines are those of the
// document as written.
func TestStrict_PathsAndLines(t *testing.T) {
	got := parseStrict(t, `server:
  allow_plaintext: true
  portt: 1
x-common: &common
  timeout_seconds: 9
  timeout: 9
backends:
  gpu.one:
    <<: *common
    type: openai
    base_url: http://localhost:9
    real_modell: r
  two: &two
    <<: [*common]
    type: openai
    base_url: http://localhost:9
groups:
  pool: {affinity: {keys: a, key: none}}
routes:
  - virtual_model: m
    backend: two
    defaults: {anything: {goes: here}}
    inject: {anything: 1}
    headers: {add: {X-Any: v}}
`)
	want := []UnknownSetting{
		{Path: "server.portt", Line: 3},
		{Path: "x-common", Line: 4},
		{Path: `backends."gpu.one".timeout`, Line: 6},
		{Path: `backends."gpu.one".real_modell`, Line: 12},
		{Path: "groups.pool.affinity.keys", Line: 18},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

// The entries of a map can come from a merge key, as the decoder reads them.
func TestStrict_MergedMapEntries(t *testing.T) {
	const doc = `server: {allow_plaintext: true}
groups:
  <<: [{a: {strategy: round_robin}}, {b: {STRATEGY: single}}]
  c: {strategy: single}
`
	raw := strings.Replace(doc, "STRATEGY", "strategy", 1)
	cfg, err := Parse([]byte(raw), Strict())
	if err != nil {
		t.Fatalf("a valid document is refused: %v", err)
	}
	if g := cfg.Groups["a"]; len(cfg.Groups) != 3 || g == nil || g.Strategy != "round_robin" {
		t.Errorf("groups %v", cfg.Groups)
	}
	want := []UnknownSetting{{Path: "groups.b.stratgy", Line: 3}}
	if got := parseStrict(t, strings.Replace(doc, "STRATEGY", "stratgy", 1)); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Only the first YAML document of a file is the configuration. The settings of
// another one would do nothing without a word.
func TestStrict_SecondDocument(t *testing.T) {
	const first = "server:\n  allow_plaintext: true\n"
	for raw, extra := range map[string]bool{
		first + "---\nserver: {port: 1}\n":      true,
		first + "---\n---\nserver: {port: 1}\n": true,
		first + "---\na: [\n":                   true,
		first + "---\n":                         false,
		first + "...\n":                         false,
		"---\n" + first + "---\n# nothing\n":    false,
	} {
		if _, err := Parse([]byte(raw), Strict()); errors.Is(err, ErrMultipleDocuments) != extra || (err != nil) != extra {
			t.Errorf("%q in strict mode: %v", raw, err)
		}
		cfg, err := Parse([]byte(raw))
		if err != nil {
			t.Errorf("%q: %v", raw, err)
		} else if w := cfg.Warnings(); (len(w) == 1) != extra {
			t.Errorf("%q: warnings %q", raw, w)
		}
	}
}

// The shipped example is a strict document, and a clean one has no warning.
func TestStrict_AcceptsTheExampleConfig(t *testing.T) {
	raw, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("../../config.example.yaml", Strict())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if w := cfg.Warnings(); len(w) != 0 || cfg.UnknownSettings() != nil {
		t.Errorf("warnings %q", w)
	}
	if _, err := ParseWithLookup(raw, func(string) string { return "x" }, Strict()); err != nil {
		t.Errorf("ParseWithLookup: %v", err)
	}
}

// Strict mode changes nothing else: the other refusals keep their errors.
func TestStrict_KeepsOtherErrors(t *testing.T) {
	if _, err := Parse([]byte("# nothing\n"), Strict()); !errors.Is(err, ErrEmptyDocument) {
		t.Errorf("empty document: %v", err)
	}
	for _, raw := range []string{"a: [", "server: 5\n", "- a\n", "backends: &a {b: *a}\n", "server: &s {tls: *s}\n"} {
		if _, err := Parse([]byte(raw), Strict()); err == nil {
			t.Errorf("%q loads", raw)
		}
	}
}

// A name that is not close to any setting may be a value in the wrong place, a
// key even: log lines show its length and line, the error its text.
func TestStrict_LogShowsOnlyNamesOfSettings(t *testing.T) {
	const raw = "server:\n  allow_plaintext: true\n  sk-live-4f9a1c: x\n  real_modell: x\n  correcthorsebattery: x\n"
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	_, strictErr := Parse([]byte(raw), Strict())
	if !strings.Contains(strictErr.Error(), "server.sk-live-4f9a1c (line 3)") {
		t.Errorf("error %q does not name the setting", strictErr)
	}
	for _, line := range []string{cfg.Warnings()[0], logger.SafeErr(strictErr)} {
		if strings.Contains(line, "4f9a1c") || strings.Contains(line, "horse") || !strings.Contains(line, "server.<name len=14> (line 3)") ||
			!strings.Contains(line, "server.real_modell (line 4)") {
			t.Errorf("log line %q", line)
		}
	}
}
