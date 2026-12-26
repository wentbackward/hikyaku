package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

// Whatever is written into a copy, at any depth, must not reach the original:
// that is the configuration all requests share.
func TestCloneValue_SharesNothing(t *testing.T) {
	const doc = `
text: a
map: {n: 1, inner: {list: [1, {deep: x}]}}
list: [[1, 2], {k: v}]
other keys: {1: {k: v}, true: [1, {2: x}]}
empty: [{}, [], null]
`
	load := func() (v map[string]interface{}) {
		if err := yaml.Unmarshal([]byte(doc), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	original := load()
	if _, ok := original["other keys"].(map[interface{}]interface{}); !ok {
		t.Fatalf("other keys decoded to %T", original["other keys"])
	}

	c := CloneValue(original)
	if !reflect.DeepEqual(c, interface{}(load())) {
		t.Errorf("copy = %#v, want %#v", c, load())
	}
	overwrite(c)
	if !reflect.DeepEqual(original, load()) {
		t.Errorf("writing into the copy changed the original to %#v", original)
	}
}

// overwrite replaces every scalar in v and adds a key to every map.
func overwrite(v interface{}) interface{} {
	switch v := v.(type) {
	case map[string]interface{}:
		for k, e := range v {
			v[k] = overwrite(e)
		}
		v["added"] = true
		return v
	case map[interface{}]interface{}:
		for k, e := range v {
			v[k] = overwrite(e)
		}
		v["added"] = true
		return v
	case []interface{}:
		for i, e := range v {
			v[i] = overwrite(e)
		}
		return v
	default:
		return "overwritten"
	}
}
