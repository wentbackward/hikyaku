// Package router resolves virtual model names to concrete backends and
// applies per-model parameter profiles (defaults → caller → clamp).
package router

import (
	"fmt"

	"github.com/wentbackward/hikyaku/internal/config"
	"github.com/wentbackward/hikyaku/internal/msgcontent"
)

// samplingKeys are the caller's parameters that take part in the merge, and so
// appear in the log and the journal. The caller's others stay in the body only:
// they may hold text of the conversation.
var samplingKeys = map[string]bool{
	"temperature": true, "top_p": true, "top_k": true,
	"max_tokens": true, "max_completion_tokens": true,
	"presence_penalty":  true,
	"frequency_penalty": true, "seed": true, "stop": true,
	"enable_thinking": true, "thinking_budget": true,
}

// Resolution is the output of routing: a concrete backend, the real model
// name to send upstream, and the merged sampling parameters.
type Resolution struct {
	Backend   *config.Backend
	Route     *config.Route // source route; nil for passthrough
	RealModel string
	// Params contains only sampling parameters — callers must merge these
	// back into the request body themselves. They share no map or list with
	// the configuration.
	Params map[string]interface{}
	// SystemPrompt is the route's optional system-prompt mutation.
	// IsZero() reports whether any mutation was requested.
	SystemPrompt config.SystemPromptOp
	// Inject is the route's optional body deep-merge map. Nil if unset. It is
	// the configuration's own map: read it, never write to it, and copy its
	// values (config.CloneValue) into a request body.
	Inject map[string]interface{}
	// Headers is the route's optional outbound header manipulation. Applied
	// after backend.Headers so route wins on conflict.
	Headers config.HeadersOp
	// Group is the LB group name when the route uses backend_group.
	// Empty string means single-backend mode (existing behavior).
	Group string
}

// Router resolves virtual model names.
type Router struct {
	cfg *config.Config
}

func New(cfg *config.Config) *Router {
	return &Router{cfg: cfg}
}

// Resolve returns a Resolution for the given virtual model name, or an error
// if the model is unknown. body should be the decoded request body; sampling
// params present in it participate in the merge.
func (r *Router) Resolve(modelName string, body map[string]interface{}) (*Resolution, error) {
	return r.resolve(modelName, body, 0)
}

func (r *Router) resolve(modelName string, body map[string]interface{}, depth int) (*Resolution, error) {
	if depth > 1 {
		return nil, fmt.Errorf("routing cycle: auto_route chains more than one level deep (model %q)", modelName)
	}

	route, ok := r.cfg.Route(modelName)
	if !ok {
		return nil, fmt.Errorf("unknown model %q", modelName)
	}

	// Auto-routing: inspect message content then recurse once.
	if route.AutoRoute != nil {
		messages, _ := body["messages"].([]interface{})
		target := route.AutoRoute.Text
		if IsMultimodal(messages) || msgcontent.HasMedia(body) {
			target = route.AutoRoute.Vision
		}
		return r.resolve(target, body, depth+1)
	}

	var backend *config.Backend
	var group string

	if route.BackendGroup != "" {
		// LB group route — backend is selected by the Balancer at runtime.
		// Pick the first backend for model resolution (real_model, etc.).
		group = route.BackendGroup
		backends := r.cfg.GroupBackends(route.BackendGroup)
		if len(backends) == 0 {
			return nil, fmt.Errorf("route %q: group %q has no backends", modelName, route.BackendGroup)
		}
		backend = backends[0]
	} else {
		// Single-backend route (existing path)
		var ok bool
		backend, ok = r.cfg.Backend(route.Backend)
		if !ok {
			return nil, fmt.Errorf("route %q references unknown backend %q", modelName, route.Backend)
		}
	}

	params := mergeParams(route.Defaults, body, route.Clamp)

	// Fall back to the route's canonical name, not the requested one: when
	// the request arrived via an alias, the upstream only knows the model
	// the route actually names. Identical for non-alias requests. A family
	// has no name of its own: the requested one is sent. A model that inject
	// sets is what the backend gets in any case.
	realModel := route.RealModel
	switch {
	case route.Family():
		realModel = modelName
	case realModel == "":
		realModel = route.VirtualModel
	}
	if m, ok := route.Inject["model"].(string); ok {
		realModel = m
	}

	return &Resolution{
		Backend:      backend,
		Route:        route,
		RealModel:    realModel,
		Params:       params,
		SystemPrompt: route.SystemPrompt,
		Inject:       route.Inject,
		Headers:      route.Headers,
		Group:        group,
	}, nil
}

// mergeParams applies the three-layer merge: defaults < caller < clamp. The
// result goes over the request body, so it has no default that the caller's
// body must win over.
// The values of defaults and clamp are copied: the result goes into a request
// body, and later steps write into that.
func mergeParams(defaults, body, clamp map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(defaults)+len(clamp))

	for k, v := range defaults {
		if !callerSends(body, k) {
			out[k] = config.CloneValue(v)
		}
	}
	for k, v := range body {
		if samplingKeys[k] {
			out[k] = v
		}
	}
	// Clamp always wins — caller cannot override.
	for k, v := range clamp {
		out[k] = config.CloneValue(v)
	}
	return out
}

// callerSends reports whether the request already says what the parameter key
// is about: under the same name, or under another one for the same thing.
func callerSends(body map[string]interface{}, key string) bool {
	_, sent := body[key]
	switch {
	case sent:
	case key == "max_tokens":
		_, sent = body["max_completion_tokens"]
	case key == "max_completion_tokens":
		_, sent = body["max_tokens"]
	case key == "enable_thinking":
		if _, sent = body["thinking"]; !sent {
			kwargs, _ := body["chat_template_kwargs"].(map[string]interface{})
			_, sent = kwargs["enable_thinking"]
		}
	}
	return sent
}

// IsMultimodal returns true if any message holds an image, a video or a
// document (see msgcontent.HasMedia).
func IsMultimodal(messages []interface{}) bool {
	for _, m := range messages {
		if msg, ok := m.(map[string]interface{}); ok && msgcontent.HasMedia(msg) {
			return true
		}
	}
	return false
}
