package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"agenthub/internal/a2a"
	"agenthub/internal/httputil"
	"agenthub/internal/registry"
)

// Provider failure codes. They are generic on purpose: a provider body is
// untrusted input and never reaches the caller or the log.
const (
	CodeProviderUnauthorized          = httputil.Code("model_provider_unauthorized")
	CodeProviderMalformed             = httputil.Code("model_provider_malformed")
	CodeProviderCredentialUnavailable = httputil.Code("model_provider_credential_unavailable")
)

// Defaults for a real model call.
const (
	DefaultModelTimeout = 30 * time.Second
	// DefaultModelMaxBytes caps a completion. A runaway generation must not
	// exhaust memory just because the gateway kept streaming.
	DefaultModelMaxBytes = 1 << 20
)

// openAIProvider talks to any OpenAI compatible chat completions endpoint,
// which is exactly what a model router — LiteLLM, OpenRouter, a self hosted
// gateway — exposes. One provider therefore covers "a model" and "a router with
// a fallback chain": the chain is several providers with different models in
// front of the same endpoint.
//
// Generate asks for a single completion; GenerateStream sets stream=true and
// translates the SSE frames into incremental artifacts. Both paths share the
// same request shape, limits and error codes.
type openAIProvider struct {
	name      string
	endpoint  string
	model     string
	apiKeyEnv string
	// When the resource stores a direct key, credentials resolves it by
	// resourceID at call time instead of reading the environment.
	useStoredKey bool
	resourceID   string
	credentials  ModelAPIKeyResolver
	client       *http.Client
	maxTokens    int
}

// newOpenAIProvider builds a provider. apiKeyEnv names the environment variable
// holding the credential: the secret itself is never stored or logged. maxTokens
// is the completion budget; <= 0 keeps the built-in default.
func newOpenAIProvider(name, endpoint, model, apiKeyEnv string, timeout time.Duration, maxTokens int) *openAIProvider {
	if timeout <= 0 {
		timeout = DefaultModelTimeout
	}
	return &openAIProvider{
		name:      name,
		endpoint:  completionsURL(endpoint),
		model:     model,
		apiKeyEnv: strings.TrimSpace(apiKeyEnv),
		client:    newProviderClient(timeout),
		maxTokens: maxTokens,
	}
}

// applyAuthorization adds the bearer token for whichever auth mode the
// resource uses. A stored key that cannot be resolved fails the call before any
// request is sent: silently dropping the header would turn a decrypt failure
// into a misleading upstream 401.
func (p *openAIProvider) applyAuthorization(ctx context.Context, req *http.Request) error {
	if p.apiKeyEnv != "" {
		if key := strings.TrimSpace(os.Getenv(p.apiKeyEnv)); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		return nil
	}
	if p.useStoredKey {
		key, err := resolveStoredModelAPIKey(ctx, p.credentials, p.resourceID)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+key)
	}
	return nil
}

func resolveStoredModelAPIKey(ctx context.Context, resolver ModelAPIKeyResolver, resourceID string) (string, error) {
	if resolver == nil || strings.TrimSpace(resourceID) == "" {
		return "", &httputil.Error{Code: CodeProviderCredentialUnavailable}
	}
	key, err := resolver.ResolveModelAPIKey(ctx, resourceID)
	if err != nil {
		return "", &httputil.Error{Code: CodeProviderCredentialUnavailable}
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", &httputil.Error{Code: CodeProviderCredentialUnavailable}
	}
	return key, nil
}

// newProviderClient builds the outbound client for an endpoint an operator
// declared on a resource. The address blocklist of netutil.SafeClient does not
// apply here: the destination is written by an operator, not by a caller (that
// is the surface SafeClientWithAllowlist guards). Redirects still are not
// followed — the first hop is trusted, the second is not.
func newProviderClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultModelTimeout
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// completionsURL accepts either a base URL or an endpoint that already points
// at /chat/completions, because both appear in the wild.
func completionsURL(endpoint string) string {
	e := strings.TrimSpace(endpoint)
	if e == "" {
		return ""
	}
	if strings.HasSuffix(e, "/chat/completions") {
		return e
	}
	return strings.TrimSuffix(e, "/") + "/chat/completions"
}

func (p *openAIProvider) Name() string { return p.name }

// effectiveMaxTokens falls back to the shared default so a provider built
// without a budget keeps asking for the same one it always did.
func (p *openAIProvider) effectiveMaxTokens() int {
	if p != nil && p.maxTokens > 0 {
		return p.maxTokens
	}
	return registry.DefaultModelMaxTokens
}

func (p *openAIProvider) Generate(ctx context.Context, prompt string) (string, error) {
	if p == nil || p.endpoint == "" {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	payload := map[string]any{
		"model":      p.model,
		"stream":     false,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens": p.effectiveMaxTokens(),
	}
	// Marshal of this payload cannot fail; the only real failure below is the
	// request itself, which is where the error is checked.
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	req.Header.Set("Content-Type", "application/json")
	if err := p.applyAuthorization(ctx, req); err != nil {
		return "", err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", &httputil.Error{Code: CodeProviderUnauthorized}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, DefaultModelMaxBytes))
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				// Reasoning models answer in reasoning_content and leave content
				// empty, so the visible text has to be read from there.
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", &httputil.Error{Code: CodeProviderMalformed}
	}
	for _, c := range parsed.Choices {
		if text := visibleChoiceText(c.Message.Content, c.Message.ReasoningContent, c.Message.Reasoning, c.Text); text != "" {
			return text, nil
		}
	}
	return "", &httputil.Error{Code: CodeProviderMalformed}
}

// visibleChoiceText is the field preference both completion paths share:
// visible content first, then reasoning_content, then the alternate reasoning
// spelling, then the legacy text field. The first non-empty value wins.
func visibleChoiceText(content, reasoningContent, reasoning, text string) string {
	for _, candidate := range []string{content, reasoningContent, reasoning, text} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

// completionFrame is one chunk of a streamed completion. Gateways disagree on
// where the visible text lives — delta.content is the specification, reasoning
// models use reasoning_content, and a few proxies keep message.text — so every
// documented location is read in order.
type completionChoice struct {
	Index *int `json:"index"`
	Delta struct {
		Content          string `json:"content"`
		ReasoningContent string `json:"reasoning_content"`
		Reasoning        string `json:"reasoning"`
	} `json:"delta"`
	Message struct {
		Content          string `json:"content"`
		ReasoningContent string `json:"reasoning_content"`
		Reasoning        string `json:"reasoning"`
	} `json:"message"`
	Text string `json:"text"`
}

type completionFrame struct {
	Choices []completionChoice `json:"choices"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func choiceIndex(c completionChoice) int {
	if c.Index != nil {
		return *c.Index
	}
	return 0
}

// choiceKey identifies which alternative a streamed choice belongs to. An
// explicit index wins; a lone unlabelled choice is the primary one; several
// unlabelled choices in the same frame keep their array positions so an empty
// first alternative can fall through to the next, matching Generate.
func choiceKey(c completionChoice, pos, count int) int {
	if c.Index != nil {
		return *c.Index
	}
	if count <= 1 {
		return 0
	}
	return pos
}

func (c completionChoice) contentPiece() string {
	for _, candidate := range []string{c.Delta.Content, c.Message.Content, c.Text} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

func (c completionChoice) reasoningContentPiece() string {
	for _, candidate := range []string{c.Delta.ReasoningContent, c.Message.ReasoningContent} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

func (c completionChoice) reasoningPiece() string {
	for _, candidate := range []string{c.Delta.Reasoning, c.Message.Reasoning} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

// textAt returns the visible answer fragment: the final content field, never
// the model's chain of thought. Reasoning models keep their thoughts in
// reasoning_content while content carries what the user should see.
func (f completionFrame) textAt(primary int) string {
	for _, c := range f.Choices {
		if choiceIndex(c) != primary {
			continue
		}
		if piece := c.contentPiece(); piece != "" {
			return piece
		}
	}
	return ""
}

// reasoningContentAt and reasoningAt read the two reasoning field spellings
// separately so the streamed path can apply the same field preference as the
// non-streamed path: a gateway that fills both must not have its thought
// concatenated twice.
func (f completionFrame) reasoningContentAt(primary int) string {
	for _, c := range f.Choices {
		if choiceIndex(c) != primary {
			continue
		}
		if piece := c.reasoningContentPiece(); piece != "" {
			return piece
		}
	}
	return ""
}

func (f completionFrame) reasoningAt(primary int) string {
	for _, c := range f.Choices {
		if choiceIndex(c) != primary {
			continue
		}
		if piece := c.reasoningPiece(); piece != "" {
			return piece
		}
	}
	return ""
}

// streamedChoice accumulates one alternative completion across SSE frames.
// Choices are alternatives, never spliced: Generate returns the first choice
// that carries any visible field, and the streamed path must pick the same one.
type streamedChoice struct {
	content                strings.Builder
	contentPieces          []string
	reasoningContent       strings.Builder
	reasoningContentPieces []string
	reasoning              strings.Builder
	reasoningPieces        []string
}

func (c *streamedChoice) visible() (pieces []string, text string) {
	if c == nil {
		return nil, ""
	}
	if strings.TrimSpace(c.content.String()) != "" {
		return c.contentPieces, c.content.String()
	}
	if strings.TrimSpace(c.reasoningContent.String()) != "" {
		return c.reasoningContentPieces, c.reasoningContent.String()
	}
	if strings.TrimSpace(c.reasoning.String()) != "" {
		return c.reasoningPieces, c.reasoning.String()
	}
	return nil, ""
}

func pickStreamedChoice(choices map[int]*streamedChoice) *streamedChoice {
	if len(choices) == 0 {
		return nil
	}
	keys := make([]int, 0, len(choices))
	for key := range choices {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	for _, key := range keys {
		if _, text := choices[key].visible(); text != "" {
			return choices[key]
		}
	}
	return nil
}

func (f completionFrame) text() string { return f.textAt(0) }

// reasoning returns a chain-of-thought fragment. It is only used as the answer
// when the stream never produces visible content at all, matching the
// non-streamed path.
func (f completionFrame) reasoning() string {
	if piece := f.reasoningContentAt(0); piece != "" {
		return piece
	}
	return f.reasoningAt(0)
}

// GenerateStream asks for stream=true and hands every non-empty delta to sink.
// The aggregate it returns is byte-identical to what a non-streamed call would
// have produced for the same upstream, which is what lets the hub persist one
// final artifact while the subscriber watches the chunks arrive.
//
// Reasoning models stream reasoning_content before the visible content. Those
// thought deltas are buffered out of band and only become the answer if the
// stream ends without any content at all; otherwise the user receives the
// final reply alone, as on the non-streamed path.
//
// Alternative choices are kept apart. The answer is the lowest-index choice
// that produced any visible field, which is the same choice Generate returns
// when it walks the non-streamed array and skips empty prefixes.
func (p *openAIProvider) GenerateStream(ctx context.Context, prompt string, sink StreamSink) (string, error) {
	if p == nil || p.endpoint == "" {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	payload := map[string]any{
		"model":      p.model,
		"stream":     true,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
		"max_tokens": p.effectiveMaxTokens(),
	}
	// Marshal of this payload cannot fail; the only real failure below is the
	// request itself, which is where the error is checked.
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if err := p.applyAuthorization(ctx, req); err != nil {
		return "", err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", &httputil.Error{Code: CodeProviderUnauthorized}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &httputil.Error{Code: CodeResourceUnreachable}
	}

	decoder := newSSEDecoder(resp.Body)
	choices := map[int]*streamedChoice{}
	var out strings.Builder
	index := 0
	emit := func(piece string) error {
		if sink == nil {
			return nil
		}
		chunk := streamChunk("model.stream", index, a2a.NewTextPart(piece),
			"kind", string(registry.KindModel), "provider", p.name)
		if err := sink(chunk); err != nil {
			return err
		}
		index++
		return nil
	}
	for {
		_, data, ok, err := decoder.Next()
		if err != nil {
			if errors.Is(err, errStreamTooLarge) {
				return "", &httputil.Error{Code: CodeProviderMalformed}
			}
			return "", &httputil.Error{Code: CodeResourceUnreachable}
		}
		if !ok {
			break
		}
		if strings.TrimSpace(data) == "" {
			continue
		}
		var frame completionFrame
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			return "", &httputil.Error{Code: CodeProviderMalformed}
		}
		if frame.Error != nil {
			// The upstream answered inside the stream and named its own
			// failure; its message is untrusted input and never reaches the
			// caller, only the machine code does.
			return "", &httputil.Error{Code: CodeResourceUnreachable}
		}
		for pos, choice := range frame.Choices {
			key := choiceKey(choice, pos, len(frame.Choices))
			acc := choices[key]
			if acc == nil {
				acc = &streamedChoice{}
				choices[key] = acc
			}
			if piece := choice.contentPiece(); piece != "" {
				acc.contentPieces = append(acc.contentPieces, piece)
				acc.content.WriteString(piece)
				// The lowest index is the one Generate would return once it
				// has content, so those deltas can leave immediately. Later
				// alternatives stay buffered until the stream ends and the
				// empty-prefix rule has had a chance to skip them.
				if key == 0 {
					out.WriteString(piece)
					if err := emit(piece); err != nil {
						return out.String(), err
					}
				}
				continue
			}
			if strings.TrimSpace(acc.content.String()) != "" {
				continue
			}
			if piece := choice.reasoningContentPiece(); piece != "" {
				acc.reasoningContentPieces = append(acc.reasoningContentPieces, piece)
				acc.reasoningContent.WriteString(piece)
			}
			if piece := choice.reasoningPiece(); piece != "" {
				acc.reasoningPieces = append(acc.reasoningPieces, piece)
				acc.reasoning.WriteString(piece)
			}
		}
	}
	if out.Len() == 0 {
		winner := pickStreamedChoice(choices)
		pieces, fallback := winner.visible()
		if fallback != "" {
			for _, piece := range pieces {
				if err := emit(piece); err != nil {
					return fallback, err
				}
			}
			out.WriteString(fallback)
		}
	}
	if out.Len() == 0 {
		// A 200 with no completion is a malformed answer, exactly as it is on
		// the non-streamed path.
		return "", &httputil.Error{Code: CodeProviderMalformed}
	}
	return out.String(), nil
}

// defaultMode normalises the instance wide provider mode (AGENTHUB_MODEL_ROUTER_MODE)
// coming from the options: empty or unknown degrades to the offline default, so a
// typo in the environment keeps every model entry offline instead of turning it
// into a gateway call nobody configured.
func defaultMode(opts Options) string {
	if opts.ModelRouterMode != "" {
		return opts.ModelRouterMode
	}
	return registry.DefaultModelProviderMode
}

// newModelRouterFor builds the provider chain a model entry asks for. instanceDefault
// is the provider mode entries inherit when they do not name one
// (AGENTHUB_MODEL_ROUTER_MODE); the entry's own value still wins.
//
// Mock mode stays entirely offline. Router mode puts the configured endpoint
// first and appends one provider per fallback target, so a router that fronts
// several models degrades down the list instead of failing outright. The mock is
// only appended when the operator asked for it explicitly: silently answering
// with a mock after a real provider failed would fabricate a completion.
func newModelRouterFor(e *registry.Entry, instanceDefault string, resolvers ...ModelAPIKeyResolver) *ModelRouter {
	if e == nil || e.KindConfig == nil || e.KindConfig.Model == nil {
		return NewModelRouter()
	}
	cfg := e.KindConfig.Model
	if cfg.EffectiveProviderModeWith(instanceDefault) != registry.ProviderModeOpenAICompatible {
		return NewModelRouter()
	}
	endpoint := cfg.EffectiveEndpoint(e)
	if endpoint == "" {
		return NewModelRouter()
	}
	var resolver ModelAPIKeyResolver
	if len(resolvers) > 0 {
		resolver = resolvers[0]
	}
	timeout := time.Duration(cfg.TimeoutMS) * time.Millisecond
	maxTokens := cfg.EffectiveMaxTokens()
	storedKey := cfg.APIKeyConfigured && strings.TrimSpace(cfg.APIKeyEnv) == ""
	providerFor := func(name, model string) *openAIProvider {
		p := newOpenAIProvider(name, endpoint, model, cfg.APIKeyEnv, timeout, maxTokens)
		p.useStoredKey = storedKey
		p.resourceID = e.ID
		p.credentials = resolver
		return p
	}
	providers := []ModelProvider{
		providerFor("openai:"+cfg.EffectiveModelID(e), cfg.EffectiveModelID(e)),
	}
	for _, t := range cfg.Targets {
		model := strings.TrimSpace(t.Model)
		if model == "" || model == cfg.EffectiveModelID(e) {
			continue
		}
		providers = append(providers, providerFor("openai:"+t.Name, model))
	}
	if cfg.FallbackMock {
		providers = append(providers, mockModelProvider{})
	}
	return &ModelRouter{providers: providers}
}

// modelLabel renders the provider chain for logs and artifacts. It names
// providers and models only — never credentials, prompts or completions.
func modelLabel(r *ModelRouter) string {
	if r == nil || len(r.providers) == 0 {
		return "none"
	}
	names := make([]string, 0, len(r.providers))
	for _, p := range r.providers {
		names = append(names, p.Name())
	}
	return fmt.Sprintf("%d:%s", len(r.providers), strings.Join(names, ">"))
}
