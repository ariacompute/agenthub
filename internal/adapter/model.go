package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"agenthub/internal/a2a"
	"agenthub/internal/registry"
)

// ModelAPIKeyResolver resolves the stored provider credential for a resource.
// The credentials service implements it; adapters only see the resource id.
type ModelAPIKeyResolver interface {
	ResolveModelAPIKey(ctx context.Context, resourceID string) (string, error)
}

// ModelProvider is the single surface a model backend has to implement.
//
// Two implementations exist: mockModelProvider, which is deterministic and
// offline, and openAIProvider, which talks to any OpenAI compatible chat
// completions endpoint — the shape every model router (LiteLLM, OpenRouter, a
// self hosted gateway) exposes.
type ModelProvider interface {
	Name() string
	Generate(ctx context.Context, prompt string) (string, error)
}

// StreamingModelProvider is the optional half of a provider: the same call, but
// tokens are handed to sink as they arrive and the returned string is the
// aggregate. A provider that does not implement it is still usable — the router
// calls Generate once and the caller gets a single chunk.
type StreamingModelProvider interface {
	Name() string
	GenerateStream(ctx context.Context, prompt string, sink StreamSink) (string, error)
}

// MultimodalModelProvider is the optional attachment-aware half of a model
// provider. A provider that does not implement it still receives the resolved
// attachments rendered into its prompt, so content is never dropped.
type MultimodalModelProvider interface {
	Name() string
	GenerateParts(ctx context.Context, prompt string, parts []a2a.Part) (string, error)
}

// StreamingMultimodalModelProvider is MultimodalModelProvider for streaming.
type StreamingMultimodalModelProvider interface {
	Name() string
	GeneratePartsStream(ctx context.Context, prompt string, parts []a2a.Part, sink StreamSink) (string, error)
}

// mockModelProvider is deterministic: it renders a structured summary rather
// than prose so the console can display raw artifacts without localisation.
type mockModelProvider struct{}

func (mockModelProvider) Name() string { return MockProviderName }

func (mockModelProvider) Generate(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "provider=mock tokens=" + itoa(tokenCount(prompt)) + " digest=" + digest(prompt)[:16], nil
}

func (m mockModelProvider) GenerateParts(ctx context.Context, prompt string, parts []a2a.Part) (string, error) {
	return m.Generate(ctx, promptWithAttachments(prompt, parts))
}

// ModelRouter selects a provider and falls back down the chain on failure.
//
// The chain is explicit: a real provider failing does not quietly land on the
// mock unless the operator configured that, because a completion nobody produced
// is worse than an error somebody can act on.
type ModelRouter struct {
	providers []ModelProvider
}

// NewModelRouter builds the default router: offline, deterministic, no
// credentials and no network — which is what an instance without a model
// backend has to fall back to.
func NewModelRouter() *ModelRouter {
	return &ModelRouter{providers: []ModelProvider{mockModelProvider{}}}
}

// NewModelRouterFor builds the router a registered model resource asks for:
// router mode produces a real provider plus one provider per fallback target.
// instanceDefault is the mode entries inherit when they do not name one, so an
// adapter built without it keeps the offline behaviour.
func NewModelRouterFor(e *registry.Entry, instanceDefault string, resolvers ...ModelAPIKeyResolver) *ModelRouter {
	return newModelRouterFor(e, instanceDefault, resolvers...)
}

// Generate walks the fallback chain until one provider answers.
func (r *ModelRouter) Generate(ctx context.Context, prompt string) (string, error) {
	out, _, err := r.GenerateWith(ctx, prompt)
	return out, err
}

// GenerateWith is Generate plus the name of the provider that answered, so the
// artifact can say which model produced a completion instead of hiding the
// fallback behind a single string.
func (r *ModelRouter) GenerateWith(ctx context.Context, prompt string) (string, string, error) {
	return r.GenerateWithParts(ctx, prompt, nil)
}

// GenerateWithParts walks the fallback chain carrying the resolved attachments
// of this run. A provider that understands attachments receives them as
// structured parts; an older provider gets them rendered into its prompt.
func (r *ModelRouter) GenerateWithParts(ctx context.Context, prompt string, parts []a2a.Part) (string, string, error) {
	if r == nil || len(r.providers) == 0 {
		return "", "", &mockUnavailable{}
	}
	var lastErr error
	for _, p := range r.providers {
		var out string
		var err error
		if mp, ok := p.(MultimodalModelProvider); ok && hasFileParts(parts) {
			out, err = mp.GenerateParts(ctx, prompt, parts)
		} else if hasFileParts(parts) {
			out, err = p.Generate(ctx, promptWithAttachments(prompt, parts))
		} else {
			out, err = p.Generate(ctx, prompt)
		}
		if err == nil {
			return out, p.Name(), nil
		}
		lastErr = err
	}
	// A non-empty chain always ends here with an error: every provider either
	// answered or recorded why it did not.
	return "", "", lastErr
}

type mockUnavailable struct{}

func (mockUnavailable) Error() string { return "no_model_provider" }

// GenerateStreamWith is GenerateWith for a caller that can consume frames while
// the answer is still being written. Providers that cannot stream keep their
// single-shot behaviour; a provider that already emitted frames is never
// replaced by the next one in the chain, because two answers spliced together
// are worse than one honest failure.
func (r *ModelRouter) GenerateStreamWith(ctx context.Context, prompt string, sink StreamSink) (string, string, error) {
	return r.GenerateStreamWithParts(ctx, prompt, nil, sink)
}

// GenerateStreamWithParts is GenerateStreamWith carrying attachments.
func (r *ModelRouter) GenerateStreamWithParts(ctx context.Context, prompt string, parts []a2a.Part, sink StreamSink) (string, string, error) {
	if r == nil || len(r.providers) == 0 {
		return "", "", &mockUnavailable{}
	}
	var lastErr error
	for _, p := range r.providers {
		emitted := false
		forward := func(a a2a.Artifact) error {
			emitted = true
			if sink == nil {
				return nil
			}
			return sink(a)
		}
		var out string
		var err error
		withFiles := hasFileParts(parts)
		switch {
		case !withFiles:
			if sp, ok := p.(StreamingModelProvider); ok {
				out, err = sp.GenerateStream(ctx, prompt, forward)
			} else {
				out, err = p.Generate(ctx, prompt)
			}
		default:
			if smp, ok := p.(StreamingMultimodalModelProvider); ok {
				out, err = smp.GeneratePartsStream(ctx, prompt, parts, forward)
			} else if mp, ok := p.(MultimodalModelProvider); ok {
				out, err = mp.GenerateParts(ctx, prompt, parts)
			} else if sp, ok := p.(StreamingModelProvider); ok {
				out, err = sp.GenerateStream(ctx, promptWithAttachments(prompt, parts), forward)
			} else {
				out, err = p.Generate(ctx, promptWithAttachments(prompt, parts))
			}
		}
		if err == nil {
			return out, p.Name(), nil
		}
		lastErr = err
		if emitted {
			return "", "", err
		}
	}
	return "", "", lastErr
}

type modelConnector struct {
	router *ModelRouter
	// defaultMode is kept so a connector built without a router can rebuild one
	// against the same instance wide provider mode.
	defaultMode string
	// credentials resolves a stored direct key at call time; resourceID names
	// the record it belongs to. Both stay nil/empty for env-only entries.
	credentials ModelAPIKeyResolver
	resourceID  string
}

func (c *modelConnector) Kind() registry.Kind { return registry.KindModel }

func (c *modelConnector) Invoke(ctx context.Context, req InvokeRequest) (InvokeResult, error) {
	if c.router == nil {
		id := c.resourceID
		if id == "" {
			id = req.ResourceID
		}
		e := req.Entry
		if e.ID == "" {
			e.ID = id
		}
		c.router = newModelRouterFor(&e, c.defaultMode, c.credentials)
	}
	if len(c.router.providers) == 0 {
		c.router = NewModelRouter()
	}
	var out, provider string
	var err error
	if req.Stream != nil {
		out, provider, err = c.router.GenerateStreamWithParts(ctx, req.Prompt, req.Parts, req.Stream)
	} else {
		out, provider, err = c.router.GenerateWithParts(ctx, req.Prompt, req.Parts)
	}
	if err != nil {
		return InvokeResult{}, err
	}
	tokens := tokenCount(req.Prompt)
	data := map[string]any{
		"kind":     string(registry.KindModel),
		"resource": req.Entry.Name,
		"provider": provider,
		"tokens":   tokens,
		"digest":   digest(req.Prompt)[:16],
		"echo":     req.Prompt,
	}
	if attachments := fileAttachments(req.Parts); len(attachments) > 0 {
		data["attachments"] = len(attachments)
	}
	return InvokeResult{
		Text:      out,
		Parts:     []a2a.Part{a2a.NewTextPart(out), a2a.NewDataPart(data)},
		Artifacts: []a2a.Artifact{artifact("model.completion", 0, []a2a.Part{a2a.NewDataPart(data)}, "kind", string(registry.KindModel), "provider", provider)},
	}, nil
}

// Health asks the gateway the provider would call. An offline entry is not
// probed: nothing calls its endpoint, so a network answer would describe an
// address the adapter never uses.
func (c *modelConnector) Health(ctx context.Context, e *registry.Entry) (registry.Health, error) {
	if e == nil {
		return nothingMeasured, nil
	}
	cfg := modelConfigOf(e)
	if cfg.EffectiveProviderModeWith(c.defaultMode) != registry.ProviderModeOpenAICompatible {
		return nothingMeasured, nil
	}
	base := httpEndpoint(cfg.EffectiveEndpoint(e))
	if base == "" {
		return nothingMeasured, nil
	}
	headers, err := modelAuthHeaders(ctx, cfg, e.ID, c.credentials)
	if err != nil {
		return "", err
	}

	// Listing models is free and every OpenAI compatible router serves it.
	health, err := probeHTTP(ctx, http.DefaultClient, http.MethodGet, base+"/models", headers, nil)
	if err != nil {
		return "", err
	}
	if health != registry.HealthUnhealthy {
		return health, nil
	}
	// "unhealthy" can simply mean this router does not serve /models, so ask the
	// endpoint the adapter really calls. One token is a fair price for an answer
	// that is true, and it is bounded by max_tokens.
	payload, _ := json.Marshal(map[string]any{
		"model":      cfg.EffectiveModelID(e),
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		"max_tokens": 1,
	})
	headers["Content-Type"] = "application/json"
	return probeHTTP(ctx, http.DefaultClient, http.MethodPost, base+"/chat/completions", headers, bytes.NewReader(payload))
}

// modelConfigOf never returns nil: an entry that filled only the generic
// columns still resolves through the instance wide provider mode.
func modelConfigOf(e *registry.Entry) *registry.ModelConfig {
	if e != nil && e.KindConfig != nil && e.KindConfig.Model != nil {
		return e.KindConfig.Model
	}
	return &registry.ModelConfig{}
}
