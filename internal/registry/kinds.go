package registry

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"agenthub/internal/httputil"
)

// CodeInvalidKindConfig is returned when the per-kind configuration block does
// not match the shape its kind promises. The console renders the code next to
// the offending field, so it has to be machine readable rather than prose.
const CodeInvalidKindConfig = httputil.Code("invalid_kind_config")

// Provider modes a model resource can run in.
const (
	// ProviderModeMock is the deterministic offline provider: no network, no
	// credentials, the same prompt always renders the same completion.
	ProviderModeMock = "mock"
	// ProviderModeOpenAICompatible points the resource at an OpenAI compatible
	// chat completions endpoint, which is what a model router (LiteLLM,
	// OpenRouter, a self hosted gateway) exposes.
	ProviderModeOpenAICompatible = "openai_compatible"
)

// ProviderModes lists every accepted provider mode.
var ProviderModes = []string{ProviderModeMock, ProviderModeOpenAICompatible}

// Model credential modes a model resource can declare. An explicit mode lets
// the API reject "direct mode without a key" instead of relying on the console
// to enforce it. Leaving the field empty keeps the legacy behaviour of older
// clients (inferred from api_key_env / a submitted key / a stored key).
const (
	ModelAPIKeyModeEnv    = "env"
	ModelAPIKeyModeDirect = "direct"
)

// ModelAPIKeyModes lists every accepted explicit credential mode.
var ModelAPIKeyModes = []string{ModelAPIKeyModeEnv, ModelAPIKeyModeDirect}

// ConnectorPolicy values gate external applications invoking a kind=mcp resource
// as a connector. Off is the safe default; AskFirst routes through the existing
// input-required HITL flow.
const (
	ConnectorPolicyAllowed  = "allowed"
	ConnectorPolicyAskFirst = "ask_first"
	ConnectorPolicyOff      = "off"
)

// ConnectorPolicies lists every connector policy value.
var ConnectorPolicies = []string{ConnectorPolicyAllowed, ConnectorPolicyAskFirst, ConnectorPolicyOff}

// NormalizeConnectorPolicy returns a valid policy, falling back to Off for an
// empty or unknown value so an operator can never leave a connector in a partial
// state.
func NormalizeConnectorPolicy(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	for _, c := range ConnectorPolicies {
		if c == s {
			return c
		}
	}
	return ConnectorPolicyOff
}

// Agent capabilities an Agent Card may advertise.
const (
	AgentCapStreaming              = "streaming"
	AgentCapPushNotifications      = "pushNotifications"
	AgentCapStateTransitionHistory = "stateTransitionHistory"
)

// AgentCapabilities lists the capability keys an agent resource may declare.
var AgentCapabilities = []string{AgentCapStreaming, AgentCapPushNotifications, AgentCapStateTransitionHistory}

// KindConfig carries the configuration that only makes sense for one kind.
//
// The generic columns (name / endpoint / version / tags …) stay on Entry so
// discovery keeps working across kinds; everything type specific lives here and
// is persisted as one jsonb column. AWS models the same split: a record has a
// generic envelope plus a resource type specific descriptor.
type KindConfig struct {
	Model  *ModelConfig  `json:"model,omitempty"`
	Agent  *AgentConfig  `json:"agent,omitempty"`
	MCP    *MCPConfig    `json:"mcp,omitempty"`
	Skill  *SkillConfig  `json:"skill,omitempty"`
	CLI    *CLIConfig    `json:"cli,omitempty"`
	Custom *CustomConfig `json:"custom,omitempty"`
	// Sandbox is the execution policy for this resource: which provider runs it,
	// with what limits. It applies to every kind that executes something (cli,
	// mcp over stdio, agent calls made on its behalf) and is validated when the
	// resource is saved, so a typo is an error at registration rather than a
	// surprise at run time.
	Sandbox *SandboxConfig `json:"sandbox,omitempty"`
	// ConnectorPolicy gates external applications invoking this resource as a
	// connector: Allowed runs immediately, AskFirst parks for a human approval
	// (HITL), Off refuses. It defaults to Off so a freshly registered resource
	// is never callable from outside until an operator decides otherwise.
	ConnectorPolicy string `json:"connector_policy,omitempty"`
}

// ModelTarget is one hop of the fallback chain.
type ModelTarget struct {
	Name   string `json:"name"`
	Model  string `json:"model,omitempty"`
	Weight int    `json:"weight,omitempty"`
}

// ModelConfig is the model specific descriptor. ProviderMode decides whether
// the resource talks to a real router or stays offline; Targets is the ordered
// fallback chain the router walks until one provider answers.
type ModelConfig struct {
	ProviderMode string `json:"provider_mode,omitempty"`
	Endpoint     string `json:"endpoint,omitempty"`
	ModelID      string `json:"model_id,omitempty"`
	// APIKeyMode selects the credential source explicitly: "env" reads the
	// variable named by APIKeyEnv, "direct" requires a stored encrypted key
	// (submitted as APIKey, kept from a previous save, or cleared by switching
	// to env). Empty means the legacy implicit mode.
	APIKeyMode string `json:"api_key_mode,omitempty"`
	// APIKeyEnv names the environment variable holding the credential. The
	// secret itself is never stored, logged or returned.
	APIKeyEnv string `json:"api_key_env,omitempty"`
	// APIKey is a write-only input carrying a console-entered provider key.
	// Handlers move it into the encrypted credential column; it is always
	// stripped before validation, persistence or a response.
	APIKey string `json:"api_key,omitempty"`
	// ClearAPIKey asks an update to remove a previously stored direct key.
	ClearAPIKey bool `json:"clear_api_key,omitempty"`
	// APIKeyConfigured is derived from the presence of a stored encrypted key.
	// It is read-only on the wire and never persisted in kind_config.
	APIKeyConfigured bool          `json:"api_key_configured,omitempty"`
	Targets          []ModelTarget `json:"targets,omitempty"`
	TimeoutMS        int           `json:"timeout_ms,omitempty"`
	// MaxTokens caps the completion. Reasoning models spend most of the budget
	// thinking, so this is the knob that trades answer length for latency when a
	// provider is too slow to answer inside timeout_ms.
	MaxTokens int `json:"max_tokens,omitempty"`
	// FallbackMock appends the offline provider at the end of the chain. It is
	// off by default on purpose: answering a failed real call with a mock
	// completion would be a fabricated result, so it has to be switched on
	// deliberately for a walkthrough or a test.
	FallbackMock bool `json:"fallback_mock,omitempty"`
}

// AgentConfig is the A2A Agent Card descriptor.
type AgentConfig struct {
	CardURL         string   `json:"card_url,omitempty"`
	ProtocolVersion string   `json:"protocol_version,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
	// Skills binds kind=skill resources to this agent. The field predates
	// binding: it used to be free text, so a value that names no skill resource
	// is kept and reported as unresolved instead of rejected (see
	// DistributionOf). New writes carry resource ids.
	Skills []string `json:"skills,omitempty"`
	// MCP binds kind=mcp resources to this agent, by resource id. It is the
	// mirror image of Skills: what an agent may use, kept next to the agent
	// rather than in a second table, so one PUT still describes the whole
	// record.
	MCP        []string `json:"mcp,omitempty"`
	AuthScheme string   `json:"auth_scheme,omitempty"`
	// CredentialEnv names the environment variable holding the credential for
	// this agent. The value is injected by the server when it calls out, and it
	// never enters the model's context, the task metadata or the artifacts: the
	// number one way credentials leak is by being handed to the thing being
	// prompt-injected.
	CredentialEnv string `json:"credential_env,omitempty"`
	// TimeoutMS overrides AGENTHUB_AGENT_TIMEOUT for this agent. Zero inherits
	// the instance value. It exists because one A2A call is a whole agent turn:
	// a sandboxed harness pays a cold start before the first token, and a
	// resource that legitimately runs for minutes must not be reported as
	// unreachable by a budget meant for an in-process mock.
	TimeoutMS int `json:"timeout_ms,omitempty"`
	// EgressAllowlist bounds where the call may go. Empty means "no policy was
	// declared", and the connector keeps its pre-existing behaviour rather than
	// inventing one: the agent connector allows the call, and endpoint validation
	// still refuses a non-http(s) target or one carrying userinfo. Making empty
	// mean "refuse" is a deliberate policy decision for an operator, not a
	// default this field silently applies.
	EgressAllowlist []string `json:"egress_allowlist,omitempty"`
}

// MCPConfig is the MCP server descriptor: transport decides whether the server
// is reached through a stdio command or over HTTP.
type MCPConfig struct {
	Transport     string   `json:"transport,omitempty"`
	Command       string   `json:"command,omitempty"`
	Args          []string `json:"args,omitempty"`
	URL           string   `json:"url,omitempty"`
	ToolAllowlist []string `json:"tool_allowlist,omitempty"`
	AuthSchemes   []string `json:"auth_schemes,omitempty"`
	// AuthScheme and CredentialEnv drive outbound HTTP authentication. Only the
	// variable name is stored: the connector reads the token from the server's
	// environment at call time, so no secret enters the registry or a package.
	AuthScheme      string            `json:"auth_scheme,omitempty"`
	CredentialEnv   string            `json:"credential_env,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	EgressAllowlist []string          `json:"egress_allowlist,omitempty"`
}

// SkillConfig is the "job manual" descriptor: what triggers it, which steps it
// runs, which tools it expects, and the markdown documentation.
type SkillConfig struct {
	Version    string   `json:"version,omitempty"`
	Repository string   `json:"repository,omitempty"`
	Package    string   `json:"package,omitempty"`
	Triggers   []string `json:"triggers,omitempty"`
	Steps      []string `json:"steps,omitempty"`
	Tools      []string `json:"tools,omitempty"`
	Docs       string   `json:"docs,omitempty"`
}

// CLIConfig is the command descriptor. The allowlist, timeout and output cap
// are the safety rails the CLI adapter enforces at run time.
type CLIConfig struct {
	Command        string            `json:"command,omitempty"`
	Allowlist      []string          `json:"allowlist,omitempty"`
	TimeoutMS      int               `json:"timeout_ms,omitempty"`
	MaxOutputBytes int               `json:"max_output_bytes,omitempty"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	// ArgsPolicy decides what an argument may be. "none" (the default) allows no
	// caller supplied argument at all: an allowlisted command plus free arguments
	// is the escalation chain the security review found, because gh, hf and
	// modelscope can all execute arbitrary code from a flag.
	ArgsPolicy string `json:"args_policy,omitempty"`
	// ArgsAllowlist is the prefix vocabulary used when ArgsPolicy is "prefix".
	ArgsAllowlist []string `json:"args_allowlist,omitempty"`
}

// CustomConfig holds an arbitrary, caller defined JSON schema. It is the
// agenthub equivalent of the AWS CUSTOM record type: anything that is not a
// model, agent, MCP server, skill or CLI.
type CustomConfig struct {
	Schema string `json:"schema,omitempty"`
}

// DefaultModelProviderMode is the provider mode an entry inherits when neither
// it nor the instance names one. Staying offline by default is deliberate: an
// entry that silently became "real" would start calling a gateway nobody
// configured for it.
const DefaultModelProviderMode = ProviderModeMock

// EffectiveProviderMode returns the provider mode, defaulting to the offline
// mock so an entry registered before the field existed keeps behaving exactly
// as it did.
func (c *ModelConfig) EffectiveProviderMode() string {
	return c.EffectiveProviderModeWith(DefaultModelProviderMode)
}

// EffectiveProviderModeWith resolves the provider mode against the instance wide
// default from AGENTHUB_MODEL_ROUTER_MODE. The entry's own value always wins, so
// a global opt-in can never override a per-entry opt-out. An instance default
// outside the vocabulary is ignored rather than propagated: that keeps the
// "entry informed by config" fallback offline instead of turning into whatever
// typo arrived in the environment.
func (c *ModelConfig) EffectiveProviderModeWith(instanceDefault string) string {
	if c == nil {
		return ProviderModeMock
	}
	if mode := strings.ToLower(strings.TrimSpace(c.ProviderMode)); mode != "" {
		return mode
	}
	if mode := strings.ToLower(strings.TrimSpace(instanceDefault)); knownProviderMode(mode) {
		return mode
	}
	return ProviderModeMock
}

// knownProviderMode reports whether mode is one of ProviderModes.
func knownProviderMode(mode string) bool {
	for _, m := range ProviderModes {
		if mode == m {
			return true
		}
	}
	return false
}

// EffectiveTransport resolves the MCP transport: the kind config wins, the
// generic entry column is the fallback.
func (c *MCPConfig) EffectiveTransport(e *Entry) Transport {
	if c != nil && strings.TrimSpace(c.Transport) != "" {
		if t, err := ParseTransport(c.Transport); err == nil {
			return t
		}
	}
	if e != nil && e.Transport != "" {
		return e.Transport
	}
	return TransportStreamableHTTP
}

// EffectiveEndpoint resolves the endpoint a model provider should call: the
// kind config endpoint first, the generic entry endpoint second.
func (c *ModelConfig) EffectiveEndpoint(e *Entry) string {
	if c != nil && strings.TrimSpace(c.Endpoint) != "" {
		return strings.TrimSpace(c.Endpoint)
	}
	if e != nil {
		return strings.TrimSpace(e.Endpoint)
	}
	return ""
}

// EffectiveModelID falls back to the entry version so an operator who only
// filled the generic fields still gets a usable model name.
func (c *ModelConfig) EffectiveModelID(e *Entry) string {
	if c != nil && strings.TrimSpace(c.ModelID) != "" {
		return strings.TrimSpace(c.ModelID)
	}
	if e != nil {
		if strings.TrimSpace(e.Version) != "" {
			return strings.TrimSpace(e.Version)
		}
		return strings.TrimSpace(e.Name)
	}
	return ""
}

// MaxModelAPIKeyLen bounds a console-entered provider key. It is generous for
// real gateway tokens and small enough that a request body cannot be used as
// secret storage.
const MaxModelAPIKeyLen = 4096

// ModelCredentialIntent is the write-only provider key request extracted from
// an entry before validation and persistence.
type ModelCredentialIntent struct {
	APIKey string
	Clear  bool
}

// TakeModelAPIKey validates and removes the write-only credential fields from
// e, returning what the save should do with the encrypted column. It is the
// single place that enforces the mutually exclusive auth modes: a direct key
// cannot coexist with api_key_env, a direct mode requires a usable credential
// (the submitted key or one already stored, passed as hasStoredKey), and direct
// credentials only make sense for a real OpenAI-compatible model resource.
//
// Only a kind=model record may carry a direct credential: a model block on any
// other kind is not a model record, and storing an encrypted key there would
// leave a secret only the API could clear. Such a write is refused, and the
// write-only fields are still stripped before the error is returned.
func TakeModelAPIKey(e *Entry, instanceDefault string, hasStoredKey bool) (ModelCredentialIntent, error) {
	var intent ModelCredentialIntent
	if e == nil || e.KindConfig == nil || e.KindConfig.Model == nil {
		return intent, nil
	}
	c := e.KindConfig.Model
	key := strings.TrimSpace(c.APIKey)
	intent.Clear = c.ClearAPIKey
	// Strip every write-only field immediately, including on error, so a
	// rejected request can never leak the secret through a retry or a log.
	c.APIKey = ""
	c.ClearAPIKey = false
	c.APIKeyConfigured = false

	if e.Kind != KindModel {
		if key != "" || intent.Clear {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		return ModelCredentialIntent{}, nil
	}

	mode := strings.ToLower(strings.TrimSpace(c.APIKeyMode))
	switch mode {
	case "", ModelAPIKeyModeEnv, ModelAPIKeyModeDirect:
	default:
		return ModelCredentialIntent{}, kindConfigErr("api_key_mode")
	}
	if mode == ModelAPIKeyModeDirect {
		c.APIKeyMode = mode
		if strings.TrimSpace(c.APIKeyEnv) != "" {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		if c.EffectiveProviderModeWith(instanceDefault) != ProviderModeOpenAICompatible {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		if intent.Clear {
			// Clearing the key while remaining in direct mode would leave a
			// keyless direct model; switch to env explicitly instead.
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		if key == "" {
			if !hasStoredKey {
				return ModelCredentialIntent{}, kindConfigErr("api_key")
			}
			return intent, nil
		}
		if len(key) > MaxModelAPIKeyLen {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		intent.APIKey = key
		return intent, nil
	}
	if mode == ModelAPIKeyModeEnv {
		c.APIKeyMode = mode
		if key != "" {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		return intent, nil
	}

	// Legacy implicit mode: a submitted key behaves as a direct key.
	if key == "" && !intent.Clear {
		return intent, nil
	}
	if key != "" {
		c.APIKeyMode = ModelAPIKeyModeDirect
		if intent.Clear {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		if len(key) > MaxModelAPIKeyLen {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		if strings.TrimSpace(c.APIKeyEnv) != "" {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		if c.EffectiveProviderModeWith(instanceDefault) != ProviderModeOpenAICompatible {
			return ModelCredentialIntent{}, kindConfigErr("api_key")
		}
		intent.APIKey = key
	}
	return intent, nil
}

// sanitizeModelCredentialWriteFields removes write-only or derived credential
// fields from a model config before it is stored or returned.
func sanitizeModelCredentialWriteFields(c *ModelConfig) {
	if c == nil {
		return
	}
	c.APIKey = ""
	c.ClearAPIKey = false
	c.APIKeyConfigured = false
}

// DefaultModelMaxTokens caps a completion when the entry does not name one.
const DefaultModelMaxTokens = 1024

// EffectiveMaxTokens is the completion budget for one call. Zero or negative
// means "use the default", so an entry registered before the field existed keeps
// the behaviour it always had.
func (c *ModelConfig) EffectiveMaxTokens() int {
	if c != nil && c.MaxTokens > 0 {
		return c.MaxTokens
	}
	return DefaultModelMaxTokens
}

// ValidateKind checks the per-kind configuration block of an entry. A nil block
// is always valid: the generic columns alone are enough to register a resource,
// which is what every entry created before this existed looks like.
func ValidateKind(e *Entry) error {
	return ValidateKindWithMode(e, DefaultModelProviderMode)
}

// ValidateKindWithMode is ValidateKind resolved against the instance wide
// provider mode from AGENTHUB_MODEL_ROUTER_MODE, so an entry that omits the
// field is validated exactly as the instance intends to run it.
func ValidateKindWithMode(e *Entry, instanceDefault string) error {
	if e == nil {
		return &httputil.Error{Code: CodeInvalidEntry}
	}
	if e.KindConfig == nil {
		return nil
	}
	// The sandbox policy is kind independent, so it is checked once, before the
	// per-kind block: a cli entry with a bad timeout should not have to also have
	// a valid command to hear about it.
	if err := validateSandbox(e.KindConfig.Sandbox); err != nil {
		return err
	}
	// cli.work_dir predates the sandbox block but still feeds the lease profile,
	// so it gets the same structural host-path checks. The instance allowlist is
	// applied at lease time, where the resolved profile is what actually runs.
	if err := validateLegacyWorkDir(e.KindConfig.CLI); err != nil {
		return err
	}
	switch e.Kind {
	case KindModel:
		return validateModel(e.KindConfig.Model, e, instanceDefault)
	case KindAgent:
		return validateAgent(e.KindConfig.Agent)
	case KindMCP:
		return validateMCP(e.KindConfig.MCP, e)
	case KindSkill:
		return validateSkill(e.KindConfig.Skill)
	case KindCLI:
		return validateCLI(e.KindConfig.CLI)
	case KindCustom:
		return validateCustom(e.KindConfig.Custom)
	default:
		return &httputil.Error{Code: CodeInvalidKind}
	}
}

func kindConfigErr(field string) error {
	return newFieldError(CodeInvalidKindConfig, field)
}

// validateModel checks the model block. Endpoint and model id are resolved the
// way the adapter will — kind_config.model first, then the entry's own endpoint
// and version/name — so a record is accepted or rejected for the values it will
// actually be called with rather than for the one place they may be written.
func validateModel(c *ModelConfig, e *Entry, instanceDefault string) error {
	if c == nil {
		return nil
	}
	mode := c.EffectiveProviderModeWith(instanceDefault)
	known := false
	for _, m := range ProviderModes {
		if mode == m {
			known = true
			break
		}
	}
	if !known {
		return kindConfigErr("provider_mode")
	}
	if mode == ProviderModeOpenAICompatible {
		endpoint := c.EffectiveEndpoint(e)
		if strings.TrimSpace(endpoint) == "" {
			return kindConfigErr("endpoint")
		}
		if !isHTTPURL(endpoint) {
			return kindConfigErr("endpoint")
		}
		if strings.TrimSpace(c.EffectiveModelID(e)) == "" {
			return kindConfigErr("model_id")
		}
	}
	if strings.TrimSpace(c.APIKeyEnv) != "" && !validEnvName(c.APIKeyEnv) {
		return kindConfigErr("api_key_env")
	}
	keyMode := strings.ToLower(strings.TrimSpace(c.APIKeyMode))
	switch keyMode {
	case "", ModelAPIKeyModeEnv:
	case ModelAPIKeyModeDirect:
		if strings.TrimSpace(c.APIKeyEnv) != "" {
			return kindConfigErr("api_key")
		}
		if c.EffectiveProviderModeWith(instanceDefault) != ProviderModeOpenAICompatible {
			return kindConfigErr("api_key")
		}
	default:
		return kindConfigErr("api_key_mode")
	}
	// A request carrying a direct key must be normalized through
	// TakeModelAPIKey first so it can never reach persistence in kind_config.
	if strings.TrimSpace(c.APIKey) != "" || c.ClearAPIKey {
		return kindConfigErr("api_key")
	}
	if c.TimeoutMS < 0 {
		return kindConfigErr("timeout_ms")
	}
	if c.MaxTokens < 0 {
		return kindConfigErr("max_tokens")
	}
	for _, t := range c.Targets {
		if strings.TrimSpace(t.Name) == "" {
			return kindConfigErr("targets.name")
		}
		if t.Weight < 0 {
			return kindConfigErr("targets.weight")
		}
	}
	return nil
}

// MaxAgentTimeoutMS is the largest per-agent budget a save may declare. It is a
// ceiling on how long one request can hold a worker, not a recommendation: the
// instance default is far lower.
const MaxAgentTimeoutMS = 30 * 60 * 1000

func validateAgent(c *AgentConfig) error {
	if c == nil {
		return nil
	}
	if strings.TrimSpace(c.CardURL) != "" && !isHTTPURL(c.CardURL) {
		return kindConfigErr("card_url")
	}
	// A negative budget is a form bug; an enormous one would hold a worker for
	// as long as the peer keeps the connection. Both are refused at save time
	// rather than discovered as a hung task.
	if c.TimeoutMS < 0 || c.TimeoutMS > MaxAgentTimeoutMS {
		return kindConfigErr("timeout_ms")
	}
	for _, cap := range c.Capabilities {
		known := false
		for _, k := range AgentCapabilities {
			if cap == k {
				known = true
				break
			}
		}
		if !known {
			return kindConfigErr("capabilities")
		}
	}
	// mcp is a binding written by this version, so it can be strict: a blank
	// reference is a form bug, not an old record. References are deliberately
	// NOT resolved here — Upsert already holds the registry lock, and a lookup
	// from inside it would deadlock. Resolution happens when a package is built,
	// where an unknown id degrades to "unresolved" instead of rejecting a save.
	if len(c.MCP) > MaxAgentBindings {
		return kindConfigErr("mcp")
	}
	for _, ref := range c.MCP {
		if strings.TrimSpace(ref) == "" {
			return kindConfigErr("mcp")
		}
	}
	// skills keeps its historical leniency: the field was free text before it
	// meant resource ids, so an entry saved years ago must still validate.
	return nil
}

func validateMCP(c *MCPConfig, e *Entry) error {
	if c == nil {
		return nil
	}
	t := c.EffectiveTransport(e)
	switch t {
	case TransportStdio:
		if strings.TrimSpace(c.Command) == "" {
			return kindConfigErr("command")
		}
	case TransportStreamableHTTP, TransportSSELegacy:
		if strings.TrimSpace(c.URL) == "" && strings.TrimSpace(e.Endpoint) == "" {
			return kindConfigErr("url")
		}
		if strings.TrimSpace(c.URL) != "" && !isHTTPURL(c.URL) {
			return kindConfigErr("url")
		}
	default:
		return kindConfigErr("transport")
	}
	for _, tool := range c.ToolAllowlist {
		if strings.TrimSpace(tool) == "" {
			return kindConfigErr("tool_allowlist")
		}
	}
	scheme := strings.TrimSpace(c.AuthScheme)
	if scheme != "" && !strings.EqualFold(scheme, "bearer") {
		return kindConfigErr("auth_scheme")
	}
	if scheme != "" {
		if strings.TrimSpace(c.CredentialEnv) == "" || !validEnvName(c.CredentialEnv) {
			return kindConfigErr("credential_env")
		}
	}
	if err := validateEgressAllowlist(c.EgressAllowlist); err != nil {
		return err
	}
	return nil
}

// egressHostPattern matches a bare hostname (no scheme, path or port), the shape
// an operator lists in egress_allowlist. IPs and CIDRs are parsed separately.
var egressHostPattern = regexp.MustCompile(`^[\w.-]+$`)

// validateEgressAllowlist bounds what an operator may list as an egress target:
// an exact IP, a CIDR, or a hostname. A bare wildcard or anything that looks like
// a URL/scheme is refused, so the field can only narrow the SSRF guard, never
// open it back up.
func validateEgressAllowlist(allow []string) error {
	for _, raw := range allow {
		a := strings.TrimSpace(raw)
		// A blank entry, a bare wildcard or embedded whitespace is refused
		// outright: this field can narrow the guard, never open it back up.
		if a == "" || a == "*" || strings.ContainsAny(a, " \t") {
			return kindConfigErr("egress_allowlist")
		}
		if strings.HasPrefix(a, "[") && strings.HasSuffix(a, "]") {
			a = a[1 : len(a)-1]
		}
		// A CIDR is spelled with a slash, so the separator check must not run
		// before this one: it used to reject every "/" and made the ParseCIDR
		// branch below unreachable, which quietly turned "an exact IP, a CIDR,
		// or a hostname" into "no CIDRs at all".
		if _, _, err := net.ParseCIDR(a); err == nil {
			continue
		}
		if net.ParseIP(a) != nil {
			continue
		}
		// Everything else has to be a bare hostname. A URL, a host:port or a
		// path fails here, because the pattern admits no scheme, port or slash.
		if !egressHostPattern.MatchString(a) {
			return kindConfigErr("egress_allowlist")
		}
	}
	return nil
}

func validateSkill(c *SkillConfig) error {
	if c == nil {
		return nil
	}
	for _, t := range c.Triggers {
		if strings.TrimSpace(t) == "" {
			return kindConfigErr("triggers")
		}
	}
	for _, s := range c.Steps {
		if strings.TrimSpace(s) == "" {
			return kindConfigErr("steps")
		}
	}
	if strings.TrimSpace(c.Repository) != "" && !isHTTPURL(c.Repository) {
		return kindConfigErr("repository")
	}
	return nil
}

func validateCLI(c *CLIConfig) error {
	if c == nil {
		return nil
	}
	if strings.TrimSpace(c.Command) == "" {
		return kindConfigErr("command")
	}
	if c.TimeoutMS < 0 {
		return kindConfigErr("timeout_ms")
	}
	if c.MaxOutputBytes < 0 {
		return kindConfigErr("max_output_bytes")
	}
	for _, a := range c.Allowlist {
		if strings.TrimSpace(a) == "" {
			return kindConfigErr("allowlist")
		}
	}
	return nil
}

func validateCustom(c *CustomConfig) error {
	if c == nil || strings.TrimSpace(c.Schema) == "" {
		return nil
	}
	var v any
	if err := json.Unmarshal([]byte(c.Schema), &v); err != nil {
		return kindConfigErr("schema")
	}
	return nil
}

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validEnvName(s string) bool { return envNamePattern.MatchString(strings.TrimSpace(s)) }

func isHTTPURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// KindConfigSummary renders a one line, log safe description of a kind config.
// It never contains credentials: only the provider mode, the target count and
// whether a key is referenced.
func KindConfigSummary(c *KindConfig) string {
	if c == nil {
		return ""
	}
	switch {
	case c.Model != nil:
		return fmt.Sprintf("model(%s, targets=%d, key=%t)",
			c.Model.EffectiveProviderMode(), len(c.Model.Targets),
			strings.TrimSpace(c.Model.APIKeyEnv) != "" || c.Model.APIKeyConfigured)
	case c.Agent != nil:
		return fmt.Sprintf("agent(caps=%d, mcp=%d, skills=%d)",
			len(c.Agent.Capabilities), len(c.Agent.MCP), len(c.Agent.Skills))
	case c.MCP != nil:
		return fmt.Sprintf("mcp(tools=%d)", len(c.MCP.ToolAllowlist))
	case c.Skill != nil:
		return fmt.Sprintf("skill(steps=%d)", len(c.Skill.Steps))
	case c.CLI != nil:
		return fmt.Sprintf("cli(allowlist=%d)", len(c.CLI.Allowlist))
	case c.Custom != nil:
		return "custom"
	}
	return ""
}
