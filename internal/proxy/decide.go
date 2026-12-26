package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/router"
)

// endpoints are the paths whose requests are routed by their model, and what
// is particular to each.
var endpoints = map[string]proxyOpts{
	"/v1/chat/completions": {},
	"/v1/messages":         {},
	"/v1/completions":      {protocol: "openai"},
	"/v1/embeddings":       {protocol: "openai", neverStreams: true},
	"/api/chat":            {protocol: "ollama", streamByDefault: true},
	"/api/generate":        {protocol: "ollama", streamByDefault: true},
	"/api/embed":           {protocol: "ollama", neverStreams: true},
	"/api/embeddings":      {protocol: "ollama", neverStreams: true},
}

var (
	// ErrNotRouted: the request's path is none that is routed by a model.
	ErrNotRouted = errors.New("the path is not routed by a model")
	// ErrInvalidBody: the request's body is no JSON object, or its "stream" is
	// neither a boolean nor null.
	ErrInvalidBody = errors.New("invalid JSON body")
	// ErrUnknownModel: no route serves the model, and passthrough_unrouted is off.
	ErrUnknownModel = errors.New("no route for the model")
	// ErrNoBackend: there is no backend at all.
	ErrNoBackend = errors.New("no backends configured")
)

// Decision is where a request goes and how it is served, as the configuration
// says. The names in Route, Target, Backend and Group come from the
// configuration; Model does not, and RealModel only if Family is false and
// Route is not empty.
type Decision struct {
	// Protocol is the caller's API: "openai", "anthropic" or "ollama".
	Protocol string
	// Model is the model name in the request, as the caller chose it.
	Model string
	// Route is the virtual_model of the route the name leads to, also when it
	// is an alias; for a family it is the pattern, such as "claude-*". "" for a
	// request that passthrough_unrouted lets through.
	Route string
	// Target is the virtual_model of the route that serves the request: the
	// one auto_route picked, else Route.
	Target string
	// Family is true when Target is a family, so that RealModel is not a name
	// from its route.
	Family bool
	// RealModel is the model name the backend gets.
	RealModel string
	// Backend is the id of the backend, "" when a group serves the request.
	Backend string
	// Group is the group whose balancer picks the backend, or "".
	Group string
	// Stream says whether a stream is asked for, after what the route's
	// defaults, clamp and inject do to the caller's "stream". The backend can
	// answer otherwise (UsageEvent.Streamed).
	Stream bool
}

// Decide returns what this generation does with the request r, whose body is
// body. It routes by the function that serves requests, so its answer is the
// proxy's. It contacts no backend and changes neither r nor body.
//
// An error means that the request is refused: ErrNotRouted, ErrInvalidBody,
// ErrUnknownModel or ErrNoBackend, by errors.Is. Its text is fixed or from the
// configuration, never the caller's.
//
// It is meant to be called once per request, before the proxy's own call. The
// proxy does not reuse the result: it routes again, on the generation it
// serves with. The cost is parsing the body once more, some milliseconds for
// each MiB; the routing itself takes microseconds.
//
// A request can still be refused for other reasons, and a reload can come
// between this call and the request: compare the generation's ID in a
// GenerationAdmission to be sure that the decision holds.
//
// Access rules need both names. Route alone lets a caller use every model of a
// family, those that do not exist yet included; Model alone is the caller's
// word for an alias or an auto_route.
func (g Generation) Decide(r *http.Request, body []byte) (Decision, error) {
	opts, ok := endpoints[r.URL.Path]
	if !ok || g.cfg == nil {
		return Decision{}, ErrNotRouted
	}
	var parsed map[string]interface{}
	if json.Unmarshal(body, &parsed) != nil || parsed == nil {
		return Decision{}, ErrInvalidBody
	}
	d, err := decide(g.cfg, router.New(g.cfg), opts, r, parsed)
	if err != nil {
		return Decision{}, err
	}
	return d.Decision, nil
}

// decided is a Decision with what the pipeline needs to carry it out.
type decided struct {
	Decision
	res     *router.Resolution // nil for a request without a route
	backend *config.Backend    // for a group, any of its backends

	// ollamaKeys are the parameters that go under "options" on the Ollama
	// lane, nil on the others.
	ollamaKeys map[string]struct{}
}

// decide routes a request. It moves Ollama's options to the top level of body,
// where the merge of the route's parameters sees them. With an error the result
// has only the Protocol and the Model.
func decide(cfg *config.Config, rtr *router.Router, opts proxyOpts, r *http.Request, body map[string]interface{}) (*decided, error) {
	d := &decided{}
	d.Protocol = opts.protocol
	if d.Protocol == "" {
		d.Protocol = detectProtocol(r)
	}
	d.Model, _ = body["model"].(string)
	if d.Protocol == "ollama" {
		d.ollamaKeys = make(map[string]struct{})
		if options, ok := body["options"].(map[string]interface{}); ok {
			for k, v := range options {
				if isOllamaOption(k) {
					d.ollamaKeys[k] = struct{}{}
					body[k] = v
				}
			}
			delete(body, "options")
		}
	}
	if !opts.neverStreams {
		if err := normalizeStream(body); err != nil {
			return d, err
		}
	}

	res, err := rtr.Resolve(d.Model, body)
	family := cfg.FamilyRefusing(d.Model)
	switch {
	case err == nil:
		d.res, d.backend = res, res.Backend
		d.RealModel, d.Group = res.RealModel, res.Group
		d.Target, d.Family = res.Route.VirtualModel, res.Route.Family()
		if entry, ok := cfg.Route(d.Model); ok {
			d.Route = entry.VirtualModel
		}
	// A family's own name is never passed through: in usage events it means
	// the family.
	case !cfg.Server.PassthroughUnrouted, family != nil && family.VirtualModel == d.Model:
		if family != nil {
			return d, fmt.Errorf("%w: a model name of the family %q has at most %d bytes, something in the place of the *, and no * itself",
				ErrUnknownModel, family.VirtualModel, config.MaxFamilyModelBytes)
		}
		return d, ErrUnknownModel
	default:
		if d.backend = cfg.DefaultBackend(); d.backend == nil {
			return d, ErrNoBackend
		}
		d.RealModel = d.Model
	}
	if d.Group == "" {
		d.Backend = d.backend.ID
	}
	d.Stream = !opts.neverStreams && streams(body, res, opts.streamByDefault)
	return d, nil
}

// normalizeStream makes the caller's "stream" mean the same to the proxy and to
// every backend. Some backends take "true" or 1 for true, and would stream
// without having been asked to report usage, so only a boolean is accepted; null
// is the same as no value. Some match names without regard to case, so another
// spelling of the members that decide about usage is dropped.
func normalizeStream(body map[string]interface{}) error {
	dropOtherSpellings(body, "stream")
	dropOtherSpellings(body, "stream_options")
	if options, ok := body["stream_options"].(map[string]interface{}); ok {
		dropOtherSpellings(options, "include_usage")
	}
	switch body["stream"].(type) {
	case nil:
		delete(body, "stream")
	case bool:
	default:
		return fmt.Errorf(`%w: "stream" must be true or false`, ErrInvalidBody)
	}
	return nil
}

func dropOtherSpellings(obj map[string]interface{}, name string) {
	for k := range obj {
		if k != name && strings.EqualFold(k, name) {
			delete(obj, k)
		}
	}
}

// streams reports whether the request that goes to the backend asks for a
// stream: the value of inject, else of clamp, the caller or defaults
// (Resolution.Params), else the endpoint's default.
func streams(body map[string]interface{}, res *router.Resolution, byDefault bool) bool {
	v := body["stream"]
	if res != nil {
		if p, ok := res.Params["stream"]; ok {
			v = p
		}
		if p, ok := res.Inject["stream"]; ok {
			v = p
		}
	}
	if v == nil {
		return byDefault
	}
	stream, _ := v.(bool)
	return stream
}

// isOllamaOption reports whether a parameter set on a route goes under
// "options" on the Ollama lane. Ollama reads these only beside it.
func isOllamaOption(key string) bool { return key != "stream" && key != "model" }

// virtualModel is the name of the request's route in usage events, the journal
// and captures: the one the caller used, but the pattern for a family.
func (d *decided) virtualModel() string {
	if d.res != nil && d.Route == d.Target && d.Family {
		return d.Route
	}
	return d.Model
}

// metricModel is the "model" label: a name from the configuration, never one
// that a caller chooses. For a family it is the pattern.
func (d *decided) metricModel() string {
	switch {
	case d.res == nil:
		return unrouted
	case d.Family:
		return d.Target
	}
	return d.RealModel
}
