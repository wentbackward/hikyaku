package config

import (
	"fmt"
	"strings"
	"testing"
)

// callerAuthYAML is a loadable config whose backend "login" forwards the
// caller's Authorization; each argument adds to or replaces one part of it.
func callerAuthYAML(server, backend, routes string) string {
	if backend == "" {
		backend = "type: anthropic, base_url: \"https://provider.example\""
	}
	return fmt.Sprintf(`
server: {allow_plaintext: true%s}
backends:
  - {id: login, forward_caller_authorization: true, group: g, %s}
  - {id: keyed, type: anthropic, base_url: "https://provider.example", api_key: be-key, group: g}
  - {id: apart, type: openai, base_url: "http://gpu.example:8000"}
groups:
  g: {strategy: round_robin}
routes:
  - {virtual_model: direct, backend: login}
  - {virtual_model: grouped, backend_group: g}
%s`, server, backend, routes)
}

// The setting is off unless set, and loads for an anthropic backend over
// https, or over http on this machine only.
func TestCallerAuthorization_LoadsAndDefaultsToOff(t *testing.T) {
	for _, base := range []string{
		"https://provider.example", "HTTPS://provider.example/v1",
		"http://127.0.0.1:9", "http://127.8.8.8:9", "http://[::1]:9", "http://localhost:9",
	} {
		cfg, err := Parse([]byte(callerAuthYAML("", fmt.Sprintf("type: anthropic, base_url: %q", base), "")))
		if err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		for i := range cfg.Backends {
			b := &cfg.Backends[i]
			if b.ForwardCallerAuthorization != (b.ID == "login") {
				t.Errorf("%s: backend %s: ForwardCallerAuthorization = %v", base, b.ID, b.ForwardCallerAuthorization)
			}
		}
	}
}

// Credential rules stay allowed where the login cannot go.
func TestCallerAuthorization_OtherRoutesAndHeadersAreFree(t *testing.T) {
	_, err := Parse([]byte(callerAuthYAML("",
		`type: anthropic, base_url: "https://provider.example", headers: {add: {X-Team: a}, remove: [X-Gone], rename: {X-Old: X-New}}`,
		`  - {virtual_model: free, backend: apart, headers: {add: {Authorization: Bearer static}}}`)))
	if err != nil {
		t.Fatal(err)
	}
}

// Every combination that would send the login, or the proxy's own key, where
// it does not belong, or leave the request without the login, is refused; the
// error names the setting and the entry to fix.
func TestCallerAuthorization_RefusedCombinations(t *testing.T) {
	const ok = `type: anthropic, base_url: "https://provider.example"`
	http := func(base string) string { return fmt.Sprintf("type: anthropic, base_url: %q", base) }
	route := func(target, headers string) string {
		return fmt.Sprintf("  - {virtual_model: ruled, %s, headers: %s}", target, headers)
	}
	cases := []struct {
		name, server, backend, routes, want string
	}{
		{"backend api_key", "", ok + ", api_key: k", "", "api_key"},
		{"openai backend", "", `type: openai, base_url: "https://provider.example"`, "", "type"},
		{"ollama backend", "", `type: ollama, base_url: "https://provider.example"`, "", "type"},
		{"server api_key", ", api_key: shared", "", "", "server.api_key"},
		{"cleartext", "", http("http://provider.example"), "", "https"},
		{"cleartext private address", "", http("http://10.0.0.1"), "", "https"},
		{"cleartext all interfaces", "", http("http://0.0.0.0:9"), "", "https"},
		{"cleartext name that looks like loopback", "", http("http://127.0.0.1.provider.example"), "", "https"},
		{"cleartext localhost as user info", "", http("http://localhost@provider.example"), "", "https"},
		{"no scheme", "", http("provider.example"), "", "https"},
		{"expanded port", "", `id: "login-{port}", ports: 9, ` + http("http://provider.example:{port}"), "", "https"},
		{"backend adds", "", ok + ", headers: {add: {authorization: Bearer x}}", "", "Authorization"},
		{"backend adds a key", "", ok + ", headers: {add: {x-api-key: x}}", "", "X-Api-Key"},
		{"backend removes", "", ok + ", headers: {remove: [AUTHORIZATION]}", "", "Authorization"},
		{"backend renames away", "", ok + ", headers: {rename: {Authorization: X-Audit}}", "", "Authorization"},
		{"backend renames into", "", ok + ", headers: {rename: {X-Token: Cookie}}", "", "Cookie"},
		{"route adds", "", "", route("backend: login", "{add: {Authorization: Bearer x}}"), `"ruled"`},
		{"route removes", "", "", route("backend: login", "{remove: [Authorization]}"), `"ruled"`},
		{"route renames", "", "", route("backend: login", "{rename: {Authorization: X-Audit}}"), `"ruled"`},
		{"group route adds", "", "", route("backend_group: g", "{add: {x-api-key: x}}"), `"ruled"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := callerAuthYAML(tc.server, tc.backend, tc.routes)
			if strings.HasPrefix(tc.backend, "id:") { // the case brings its own id
				text = strings.Replace(text, "id: login, ", "", 1)
				text = strings.Replace(text, "backend: login", "backend: login-9", 1)
			}
			_, err := Parse([]byte(text))
			if err == nil {
				t.Fatal("the config loaded")
			}
			for _, want := range []string{"forward_caller_authorization", tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
		})
	}
}

// A group that receives the login cannot use a credential header as its
// affinity key: the balancer would keep the login after the request. Any other
// key loads, and so does a credential key in a group without the login.
func TestCallerAuthorization_AffinityKeyIsNotTheLogin(t *testing.T) {
	for key, loads := range map[string]bool{
		"header:Authorization": false, "header:authorization": false, "header:X-Api-Key": false,
		"header:X-Session": true, "first_user_message": true, "none": true,
	} {
		text := strings.Replace(callerAuthYAML("", "", ""), "{strategy: round_robin}",
			fmt.Sprintf("{affinity: {key: %q}}\n  unrelated: {affinity: {key: \"header:Authorization\"}}", key), 1)
		_, err := Parse([]byte(text))
		if (err == nil) != loads {
			t.Errorf("affinity key %s: error %v, want loads = %v", key, err, loads)
		}
		if err != nil && !strings.Contains(err.Error(), `group "g"`) {
			t.Errorf("error %q does not name the group", err)
		}
	}
}

// An error about a base_url leaves out the login in it: an embedder may show the
// error's text, and level 3 logs it.
func TestCallerAuthorization_ErrorHasNoLoginOfTheBaseURL(t *testing.T) {
	for _, login := range []string{"SECRETUSER:SECRETPASS", "SECRETUSER:SECRET%zz", "SECRET/SECRETREST"} {
		_, err := Parse([]byte("backends: [{id: be, type: anthropic, forward_caller_authorization: true, base_url: \"http://" + login + "@h.example\"}]"))
		if err == nil || !strings.Contains(err.Error(), "requires an https:// base_url") || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%v", err)
		}
	}
}
