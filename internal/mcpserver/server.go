package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coilyco/umbra/http/mcpverb"
	"github.com/coilyco/umbra/http/opcore"
	"github.com/coilyco/umbra/pkg/exitcode"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
)

// DefaultRequestTimeout bounds one inbound MCP or HTTP tool request end to
// end, including the upstream call it makes.
//
// The runtime previously bound nothing on this axis: `http.Server` was
// constructed with no timeouts and the proxy client was nil, so a wedged
// upstream held a request open for as long as the caller would wait. #49
// recorded one that ran 180.002s inside two healthy pods and outlived the turn
// that issued it. 60s is chosen to sit far enough under any caller's own
// budget that the error arrives as a tool failure the model can react to,
// rather than as the caller's timeout with nothing attributable behind it.
const DefaultRequestTimeout = 60 * time.Second

// Server is a guarded MCP runtime backed by either local opcore grants or an
// allowlisted upstream streamable-HTTP MCP server.
type Server struct {
	name           string
	specPath       string
	descs          []opcore.Descriptor
	cfg            opcore.RuntimeConfig
	tools          []*mcp.Tool
	resources      []mcp.Resource
	apps           []mcp.Resource
	appTools       map[string]string
	vacated        []string
	oauth2Clients  []string
	providers      ProviderSet
	prompts        []mcp.Prompt
	handlers       map[string]mcp.ToolHandler
	upstreams      []adminUpstreamResponse
	sdk            *mcp.Server
	telemetry      *instrumentation
	requestTimeout time.Duration
	// files and filesPrefix serve `serve-files`, nil and empty without it.
	files       http.Handler
	filesPrefix string
	closeFn     func() error
	// logins are the `authorization_code` clients /oauth/callback completes.
	logins map[string]*loginSession
	// refusal names why the proxy refuses an unlisted tool, when it knows.
	refusal func(tool string) (string, bool)
	// mu guards tools and handlers, which a full-set proxy extends at runtime.
	mu sync.RWMutex
}

// SetRequestTimeout overrides the per-request bound. A non-positive value
// disables it, which is the escape hatch for a genuinely long-running upstream
// - stated deliberately rather than reached by forgetting to set one.
func (s *Server) SetRequestTimeout(d time.Duration) {
	s.requestTimeout = d
}

// newRuntime builds the engine runtime with the request deadline as the only
// clock on a live call. opcore's default client carries its own 30s
// Client.Timeout, which cut every call short of `--request-timeout` (COI-1947).
// The default is copied rather than rebuilt so its redirect guard survives.
func newRuntime(cfg opcore.RuntimeConfig) *opcore.Runtime {
	rt := opcore.NewRuntime(cfg)
	defer func() { rt.Client = withLinkCapture(rt.Client) }()
	if cfg.Client == nil {
		client := *rt.Client
		client.Timeout = 0
		rt.Client = &client
	}
	return rt
}

// New parses a `.mcp.kdl` source and builds the SDK-backed server: one MCP tool
// and matching HTTP endpoint per grant, with opcore still owning the guardfile
// parse, guard, and upstream request execution.
func New(name, specPath string, src []byte) (*Server, error) {
	shape, err := ClassifyGuardfile(src)
	if err != nil {
		return nil, err
	}
	if shape == mcpverb.ShapeUpstream {
		return nil, fmt.Errorf("mcp-beaver: this guardfile opens `%s`, which `serve-upstream <spec>` serves; `serve` renders REST grants", mcpverb.UpstreamNode)
	}
	descs, cfg, err := parseSource(specPath, src)
	if err != nil {
		return nil, err
	}
	// The composed chain and its minted clients resolve first: the runtime
	// takes the finished registry, and two sibling parsers below validate
	// against it.
	sources, err := inheritedSources(specPath, src)
	if err != nil {
		return nil, err
	}
	if err := rejectUnknownRESTSiblings(sources); err != nil {
		return nil, err
	}
	oauth2Clients, err := parseOAuth2Clients(sources)
	if err != nil {
		return nil, err
	}
	providers, err := NewProviderSet(oauth2Clients, nil)
	if err != nil {
		return nil, err
	}
	loginClients, err := parseLoginClients(sources)
	if err != nil {
		return nil, err
	}
	logins := newLoginSessions(name, loginClients)
	if len(logins) != len(loginClients) {
		return nil, fmt.Errorf("mcp-beaver: an `oauth2-client` name is declared twice")
	}
	if providers, err = providers.withLogins(logins); err != nil {
		return nil, err
	}
	if err := providers.checkMinted(cfg); err != nil {
		return nil, err
	}
	cfg.Providers = providers.providers
	rt := newRuntime(cfg)
	forwardHeaders, err := parseForwardHeaders(sources)
	if err != nil {
		return nil, err
	}
	if len(forwardHeaders) > 0 {
		rt.Client = withForwardTransport(rt.Client)
	}

	tools, err := localTools(descs)
	if err != nil {
		return nil, err
	}
	// Top-level `icon`, `instructions`, `resource`, `prompt`, `app`,
	// `server-info`, `confirm`, and `withhold` nodes ride beside `wrap`,
	// outside the frozen inline grammar opcore owns (deploy#255) - parsed
	// here, projected onto the served surface below.
	//
	// Composed across the whole `inherit` chain, base first. umbra flattens
	// the wrap body and never sees these, so before #113 a base tier's
	// `confirm` and `withhold` vanished while its grants survived.
	// A control a BASE stated on a tool the child narrowed away is vacated
	// rather than violated, so it is dropped and reported. See compose.go.
	inheritedControls, err := inheritedToolControls(sources)
	if err != nil {
		return nil, err
	}
	minted := make(map[string]bool, len(tools))
	for _, tool := range tools {
		minted[tool.Name] = true
	}
	var vacated []string
	icons, err := parseIcons(sources)
	if err != nil {
		return nil, err
	}
	instructions, err := parseInstructions(sources)
	if err != nil {
		return nil, err
	}
	resources, err := parseResources(sources)
	if err != nil {
		return nil, err
	}
	prompts, err := parsePrompts(sources)
	if err != nil {
		return nil, err
	}
	// A widget's body is a file beside the guardfile that DECLARED it, which
	// is why the chain carries a directory per source rather than one path.
	apps, err := parseApps(sources)
	if err != nil {
		return nil, err
	}
	infoCfg, err := parseServerInfo(sources)
	if err != nil {
		return nil, err
	}
	confirmations, err := parseConfirmations(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(confirmations, inheritedControls, minted)...)
	readOnlys, err := parseReadOnly(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(readOnlys, inheritedControls, minted)...)
	if err := applyReadOnly(readOnlys, descs, tools); err != nil {
		return nil, err
	}
	stubs, err := parseWithheld(sources)
	if err != nil {
		return nil, err
	}
	rateCfg, err := parseRateLimit(sources)
	if err != nil {
		return nil, err
	}
	// The server name is the default bucket key, so two pods rendering the
	// same guardfile charge one budget rather than one each (deploy#549).
	limiter, err := newRateBucket(rateCfg, name)
	if err != nil {
		return nil, err
	}
	caches, err := parseCaches(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(caches, inheritedControls, minted)...)
	extracts, err := parseExtracts(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(extracts, inheritedControls, minted)...)
	if err := validateExtracts(extracts, descs); err != nil {
		return nil, err
	}
	if err := validateCaches(caches, descs, confirmations); err != nil {
		return nil, err
	}
	rejectEmpties, err := parseRejectEmpty(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(rejectEmpties, inheritedControls, minted)...)
	if err := validateRejectEmpty(rejectEmpties, descs); err != nil {
		return nil, err
	}
	emptyArgs, err := parseRejectEmptyArguments(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(emptyArgs, inheritedControls, minted)...)
	if err := validateRejectEmptyArguments(emptyArgs, descs); err != nil {
		return nil, err
	}
	ignoreUndeclared, err := parseIgnoreUndeclared(sources)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(ignoreUndeclared, inheritedControls, minted)...)
	if err := validateIgnoreUndeclared(ignoreUndeclared, descs); err != nil {
		return nil, err
	}
	queryPins, err := parseQueryPins(sources, providers)
	if err != nil {
		return nil, err
	}
	vacated = append(vacated, dropVacantControls(queryPins, inheritedControls, minted)...)
	if err := validateQueryPins(queryPins, descs); err != nil {
		return nil, err
	}
	// Built before telemetry and folded into the tool list, so the info tool
	// is a first-class member of the served surface: bounded in metrics like
	// any grant, and reported by ToolNames and `mcp-beaver lint`.
	infoTool, err := serverInfoTool(infoCfg, name, tools)
	if err != nil {
		return nil, err
	}
	if infoTool != nil {
		tools = append(tools, infoTool)
	}
	// Validated against the grant-backed surface plus the info tool, so a stub
	// cannot shadow anything the spec actually serves.
	stubTools, err := withheldTools(stubs, tools)
	if err != nil {
		return nil, err
	}
	tools = append(tools, stubTools...)
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	if err := validateConfirmations(confirmations, tools); err != nil {
		return nil, err
	}
	// After the surface is final, so an `app` cannot claim the info tool or a
	// `withhold` stub by name and have it pass unnoticed.
	apps, appVacated := dropVacantAppLinks(apps, minted)
	vacated = append(vacated, appVacated...)
	if err := validateApps(apps, tools, resources); err != nil {
		return nil, err
	}
	appMeta := appToolMeta(apps)
	for _, tool := range tools {
		applyAppMeta(appMeta, tool)
	}

	instrumentation, err := newInstrumentation("spec", tools)
	if err != nil {
		return nil, fmt.Errorf("initialize telemetry: %w", err)
	}
	// Before the first handler can fail and report the URL it failed on.
	registerBaseURLPath(context.Background(), rt)

	sort.Strings(vacated)
	s := &Server{
		vacated:        vacated,
		oauth2Clients:  providers.names,
		providers:      providers,
		logins:         logins,
		name:           name,
		specPath:       specPath,
		descs:          descs,
		cfg:            cfg,
		tools:          tools,
		handlers:       make(map[string]mcp.ToolHandler, len(descs)),
		sdk:            newSDKServer(name, icons, instructions),
		telemetry:      instrumentation,
		requestTimeout: DefaultRequestTimeout,
	}

	for _, d := range descs {
		desc := d
		spec := toolSpec(desc)
		markReadOnly(readOnlys, spec)
		applyAppMeta(appMeta, spec)
		_, dropUndeclared := ignoreUndeclared[spec.Name]
		handler := toolHandler(rt, desc, queryPins[spec.Name], extracts[spec.Name], providers, dropUndeclared)
		// Innermost, so it reads the upstream's own answer: an empty result
		// becomes a tool error before anything downstream can cache it.
		if _, declared := rejectEmpties[spec.Name]; declared {
			handler = withRejectEmpty(spec.Name, handler)
		}
		// Inside the confirmation gate: a call awaiting a human's accept must
		// not hold an upstream slot, and a declined call must not have spent
		// one. The bucket is for requests that actually go out.
		handler = withRateLimit(limiter, handler)
		if message, gated := confirmations[spec.Name]; gated {
			handler = withConfirmation(message, handler)
		}
		// Outermost: a hit must not spend a rate-limit slot the community
		// needs for a request that was actually made.
		if ttl, cached := caches[spec.Name]; cached {
			handler = withResponseCache(newResponseCache(ttl), spec.Name, handler)
		}
		// Outermost of all: a write that carries nothing spends no slot and
		// asks no human to confirm what was going to be refused anyway.
		if fields, declared := emptyArgs[spec.Name]; declared {
			handler = withRejectEmptyArguments(spec.Name, fields, handler)
		}
		// Past even that: a call missing a required forwarded header is
		// refused before any other control reads it.
		if len(forwardHeaders) > 0 {
			handler = withForwardHeaders(forwardHeaders, handler)
		}
		s.registerTool(spec, handler)
	}
	s.registerResources(resources)
	s.registerApps(apps)
	s.registerPrompts(prompts)
	s.registerServerInfo(infoTool)
	s.registerWithheld(stubs, stubTools)
	s.installMiddleware()
	return s, nil
}

// NewProxy connects to an upstream streamable-HTTP MCP server and exposes only
// the selected upstream tools. The outward contract preserves the upstream tool
// schemas, descriptions, titles, and annotations where possible.
func NewProxy(ctx context.Context, name, specPath, upstreamURL string, allowTools []string, httpClient *http.Client) (*Server, error) {
	return NewProxyWithPins(ctx, name, specPath, upstreamURL, allowTools, nil, httpClient)
}

// NewProxyWithPins is NewProxy plus server-side argument pins, which bound the
// scope a caller may reach when the scope rides in an argument rather than in
// the tool name. See ArgPin.
func NewProxyWithPins(ctx context.Context, name, specPath, upstreamURL string, allowTools []string, pins []ArgPin, httpClient *http.Client) (*Server, error) {
	return NewProxyWithOptions(ctx, name, specPath, upstreamURL, allowTools, ProxyOptions{Pins: pins, HTTPClient: httpClient})
}

// ProxyOptions carries the optional inputs of an upstream proxy. It exists so
// the third optional input did not mint a third positional constructor.
type ProxyOptions struct {
	// Pins fix arguments the caller may otherwise choose. See ArgPin.
	Pins []ArgPin
	// Stamps append the caller's name to an argument. See ArgStamp.
	Stamps []ArgStamp
	// Headers are presented to the upstream on every request. See UpstreamHeader.
	Headers []UpstreamHeader
	// HTTPClient overrides the default upstream client, for tests and for a
	// caller that has already chosen its own bounds.
	HTTPClient *http.Client
	// Providers is the value registry headers resolve through. The zero value
	// is umbra's built-in readers, which is every caller that mints nothing.
	Providers ProviderSet
	// Instructions is the guardfile's own text under the shared policy
	// sentence, which an `mcp-upstream` file can state and a flag cannot.
	Instructions string
	// DescriptionPrefix goes at the front of every served tool's description,
	// so each names the scope the server acts in. An `mcp-upstream` file can
	// state it and a flag cannot. See projectServed.
	DescriptionPrefix string
	// ToolDescriptions replaces the upstream's description of a named tool, and
	// the prefix still leads it. An `mcp-upstream` file can state it and a
	// flag cannot. See projectServed.
	ToolDescriptions map[string]string
	// Withheld are the `withhold` stubs an `mcp-upstream` guardfile states.
	// They reach no upstream and hold no credential: the proxy mints them
	// beside the allowlist so a deliberate omission is readable in
	// tools/list. A flag states none, and ParseUpstreamSpec fills this.
	Withheld []withheldStub
	// Icons are the `icon` nodes, projected into `serverInfo.icons` on the
	// initialize response exactly as spec mode projects them.
	Icons []mcp.Icon
	// ServerInfo is the resolved `server-info` node, or nil for no info tool.
	//
	// Nil rather than a default, because a struct literal cannot tell "left
	// unset" from "`server-info disabled`". Both CLI paths state one -
	// DefaultServerInfo for the flag form, the parsed node for a guardfile -
	// so what a deployment serves is uniform and only a direct library caller
	// gets nothing.
	ServerInfo *serverInfoConfig
	// Confirmations gate a proxied tool behind an elicitation. A stub or the
	// info tool may be named and is not wrapped: neither reaches an upstream,
	// so there is nothing to confirm.
	Confirmations confirmConfig
	// RateLimit is the `rate-limit` node. The bucket is built here rather than
	// passed in, because the server name is its default key.
	RateLimit *rateLimitConfig
	// Policy is `serve all` with its denies, and the accepts. Zero is the
	// closed allowlist every proxy served before COI-3937.
	Policy DenyPolicy
	// ReadmitText lets a read-only tool change its wording under a running
	// proxy. See docs/upstream-controls.md.
	ReadmitText bool
	// ServeFiles passes GET and HEAD under this path to the upstream, and
	// ResponseLimit caps a tool call's reply. See docs/upstream-controls.md.
	ServeFiles    string
	ResponseLimit int64
}

// NewProxyWithOptions is the full upstream-proxy constructor. NewProxy and
// NewProxyWithPins are the shorthands that predate it.
func NewProxyWithOptions(ctx context.Context, name, specPath, upstreamURL string, allowTools []string, opts ProxyOptions) (*Server, error) {
	pins, httpClient := opts.Pins, opts.HTTPClient
	for _, login := range opts.Providers.logins {
		if err := login.bind(name); err != nil {
			return nil, err
		}
	}
	if err := ValidateDenyPolicy(opts.Policy, allowTools); err != nil {
		return nil, err
	}
	if err := ValidatePinSources(pins, opts.Providers); err != nil {
		return nil, err
	}
	if err := ValidateUpstreamHeaders(opts.Headers); err != nil {
		return nil, err
	}
	// The server name is the default bucket key, so two pods rendering the
	// same guardfile charge one budget rather than one each (deploy#549).
	limiter, err := newRateBucket(opts.RateLimit, name)
	if err != nil {
		return nil, err
	}
	var files http.Handler
	if opts.ServeFiles != "" {
		if files, err = newFilesProxy(upstreamURL, opts.ServeFiles); err != nil {
			return nil, err
		}
	}
	var (
		surface   proxySurface
		telemetry *instrumentation
		proxy     *proxyBackend
	)
	if !opts.Policy.ServeAll {
		// The whole surface, resolved before the dial: the allowlist is exactly
		// what the proxy will serve, since a snapshot fails closed on any tool
		// the upstream does not, so a misstated control is a startup error
		// rather than a connection attempt.
		if surface, err = resolveProxySurface(name, allowTools, opts); err != nil {
			return nil, err
		}
		if telemetry, err = newInstrumentation("upstream", surface.all); err != nil {
			return nil, fmt.Errorf("initialize telemetry: %w", err)
		}
		if proxy, err = newProxyBackend(ctx, upstreamURL, allowTools, nil, opts.Headers, opts.Providers, httpClient, telemetry, opts.ResponseLimit); err != nil {
			return nil, err
		}
	} else {
		// Under `serve all` the surface is the upstream's answer, so the same
		// checks run once the snapshot has it.
		if telemetry, err = newInstrumentation("upstream", nil); err != nil {
			return nil, fmt.Errorf("initialize telemetry: %w", err)
		}
		if proxy, err = newProxyBackend(ctx, upstreamURL, nil, &opts.Policy, opts.Headers, opts.Providers, httpClient, telemetry, opts.ResponseLimit); err != nil {
			return nil, err
		}
		allowTools = proxy.allowlistCopy()
		if surface, err = resolveProxySurface(name, allowTools, opts); err != nil {
			_ = proxy.Close()
			return nil, err
		}
		telemetry.addTools(surface.all...)
	}
	proxy.readmitText = opts.ReadmitText
	pinned := pinsByTool(pins)
	stamped := stampsByTool(opts.Stamps)

	// What clients see differs from what the proxy accepted: pinned arguments
	// leave the schema and the description names the scope. The accepted
	// contract stays the upstream's own. See projectServed.
	project := func(tool *mcp.Tool) *mcp.Tool {
		return projectServed(tool, pinned[tool.Name], opts.DescriptionPrefix, opts.ToolDescriptions[tool.Name])
	}
	selected := proxy.selectedTools()
	served := make([]*mcp.Tool, 0, len(selected)+1)
	for _, tool := range selected {
		served = append(served, project(tool))
	}
	if surface.info != nil {
		surface.info = project(surface.info)
		served = append(served, surface.info)
	}
	for i, stub := range surface.stubs {
		surface.stubs[i] = project(stub)
	}
	s := &Server{
		name:           name,
		specPath:       specPath,
		tools:          append(served, surface.stubs...),
		handlers:       make(map[string]mcp.ToolHandler, len(allowTools)+len(surface.stubs)+1),
		upstreams:      []adminUpstreamResponse{{Kind: "mcp", Mode: "streamable-http", Auth: upstreamAuthScheme(opts.Headers)}},
		oauth2Clients:  opts.Providers.names,
		sdk:            newSDKServer(name, opts.Icons, opts.Instructions),
		telemetry:      telemetry,
		requestTimeout: DefaultRequestTimeout,
		closeFn:        proxy.Close,
		refusal:        proxy.refusal,
		files:          files,
		filesPrefix:    opts.ServeFiles,
		logins:         opts.Providers.logins,
	}
	wrap := func(tool string) mcp.ToolHandler {
		handler := proxy.toolHandler(tool)
		// Inside the confirmation gate, matching spec mode: a call awaiting a
		// human's accept must not hold an upstream slot, and a declined call
		// must not have spent one.
		handler = withRateLimit(limiter, handler)
		if message, gated := opts.Confirmations[tool]; gated {
			handler = withConfirmation(message, handler)
		}
		// Outermost, matching where spec mode puts its argument refusals: a
		// call contradicting the pin is refused whatever else it says, so it
		// spends no slot and asks no human to confirm what was going to be
		// refused anyway. The scoped argument map is what everything below
		// sees, so the upstream still receives it.
		handler = withStamps(stamped[tool], handler)
		return withArgPins(pinned[tool], opts.Providers, handler)
	}
	for _, tool := range served[:len(selected)] {
		s.registerTool(cloneTool(tool), wrap(tool.Name))
	}
	proxy.setOnAdmit(func(tool *mcp.Tool) { s.sdk.AddTool(project(tool), s.handlerFor(tool.Name)) })
	proxy.setOnNew(func(tool *mcp.Tool) {
		telemetry.addTools(tool)
		s.addTool(project(tool), wrap(tool.Name))
	})
	// After the proxied tools, and outside the bucket: the info tool reaches
	// no upstream, so charging it would throttle a liveness probe on behalf of
	// a service it never calls.
	s.registerServerInfo(surface.info)
	s.registerWithheld(opts.Withheld, surface.stubs)
	s.installMiddleware()
	proxy.reserve(append([]*mcp.Tool{surface.info}, surface.stubs...))
	proxy.start()
	return s, nil
}

// proxySurface is what a proxy serves beside the upstream's own tools.
type proxySurface struct {
	info  *mcp.Tool
	stubs []*mcp.Tool
	all   []*mcp.Tool
}

// resolveProxySurface checks every control against the served allowlist and
// mints the info tool and the stubs.
func resolveProxySurface(name string, allowTools []string, opts ProxyOptions) (proxySurface, error) {
	var out proxySurface
	declared := declaredTools(allowTools)
	info, err := serverInfoTool(opts.ServerInfo, name, declared)
	if err != nil {
		return out, err
	}
	surface := append([]*mcp.Tool{}, declared...)
	if info != nil {
		surface = append(surface, info)
	}
	stubs, err := withheldTools(opts.Withheld, surface)
	if err != nil {
		return out, err
	}
	surface = append(surface, stubs...)
	if err := validateConfirmations(opts.Confirmations, surface); err != nil {
		return out, err
	}
	// A pin naming an unserved tool means the operator believes a surface is
	// scoped while nothing applies it, and that belief should not survive
	// startup.
	if err := ValidatePins(opts.Pins, allowTools); err != nil {
		return out, err
	}
	if err := validateStamps(opts.Stamps, allowTools); err != nil {
		return out, err
	}
	if err := validateToolDescriptions(opts.ToolDescriptions, allowTools); err != nil {
		return out, err
	}
	return proxySurface{info: info, stubs: stubs, all: surface}, nil
}

// declaredTools is the allowlist as bare tool contracts, for the checks that
// run before a dial: the surface is exactly these names, since a snapshot
// fails closed on any the upstream does not serve.
func declaredTools(names []string) []*mcp.Tool {
	out := make([]*mcp.Tool, 0, len(names))
	for _, name := range names {
		out = append(out, &mcp.Tool{Name: name})
	}
	return out
}

// ToolNames returns the projected tool names in the order the runtime serves
// them. `mcp-beaver lint` prints these so a consumer can read the minted surface
// off the owning loader instead of writing a second parser for the same file.
func (s *Server) ToolNames() []string {
	return projectedToolNames(s.servedTools())
}

// ToolMethod is one projected tool's resolved HTTP method, plus whether the
// verb reached it by an explicit entry in opcore's table or by the unknown-verb
// POST fallthrough.
type ToolMethod struct {
	Tool        string
	Verb        string
	Method      string
	Fallthrough bool
}

// ToolMethods reports the resolved method behind each grant-backed tool.
//
// The method is otherwise invisible from every surface this project exposes:
// `lint` printed names only, and the MCP tool schema carries no method, so a
// grant whose verb resolved wrongly minted a tool that looked identical to a
// working one and failed at call time (#55). An unknown verb still produces a
// tool - that is the fallthrough working as designed for child sub-collections
// - so the fact worth surfacing is which of the two happened.
//
// Tools with no descriptor (the info tool, proxy grants) are omitted rather
// than reported with an empty method: they have no verb to resolve.
//
// Fallthrough reads opcore's own `MethodInferred` rather than re-deriving it
// from the verb. A grant that states `method "POST"` has an author's decision
// behind it and is owed no warning, and re-deriving would warn anyway - which
// is the whole point of the node existing (mcp-beaver#72).
func (s *Server) ToolMethods() []ToolMethod {
	out := make([]ToolMethod, 0, len(s.descs))
	for _, d := range s.descs {
		if d.Proxy != nil {
			continue
		}
		out = append(out, ToolMethod{
			Tool:        toolName(d),
			Verb:        d.Leaf,
			Method:      d.Method,
			Fallthrough: d.MethodInferred,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tool < out[j].Tool })
	return out
}

// ResourcesWithoutAudience names each resource whose spec states no audience.
//
// A host decides on its own whether to pull a resource into a model's context,
// and the annotation is what it reads to decide. Absence is not a statement, so
// a host that gates on it cannot tell a resource written for a model from one
// written for a person and skips both. The resource then serves correctly,
// lints identically to a working one, and is read by nobody.
//
// An explicit audience is not reported, whichever roles it names: an author who
// wrote `audience "user"` has already answered the question.
func (s *Server) ResourcesWithoutAudience() []string {
	out := make([]string, 0, len(s.resources))
	for _, res := range s.resources {
		if res.Annotations != nil && len(res.Annotations.Audience) > 0 {
			continue
		}
		out = append(out, res.Name)
	}
	sort.Strings(out)
	return out
}

// VacatedControls names each inherited control dropped because the tool it
// gated is not minted here. Reported rather than silent: the author wrote the
// control in a base tier and cannot see from this guardfile that it stopped
// applying.
func (s *Server) VacatedControls() []string {
	return append([]string(nil), s.vacated...)
}

// WithheldTools returns the served tool names that are `withhold` stubs. A
// stub and the info tool both resolve no HTTP method, so an operator reading
// lint needs the two told apart: one is policy, the other is plumbing.
func (s *Server) WithheldTools() []string {
	var out []string
	for _, tool := range s.servedTools() {
		if tool == nil {
			continue
		}
		if marked, _ := tool.GetMeta()[withheldMetaKey].(bool); marked {
			out = append(out, tool.Name)
		}
	}
	sort.Strings(out)
	return out
}

// NotReadOnly returns the served tool names the upstream does not annotate
// `readOnlyHint: true`, sorted. A tool with no annotations counts, since the
// MCP default for the hint is false: an upstream that stays silent has not
// promised anything, and a read-only allowlist must not assume one.
func (s *Server) NotReadOnly() []string {
	var out []string
	for _, tool := range s.servedTools() {
		if tool == nil {
			continue
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			out = append(out, tool.Name)
		}
	}
	sort.Strings(out)
	return out
}

// Close releases any upstream session resources. Local opcore-backed servers do
// not hold additional runtime state, so Close is a no-op there.
func (s *Server) Close() error {
	var errs []error
	// The upstream session first: its closing request still presents the token.
	if s.closeFn != nil {
		errs = append(errs, s.closeFn())
	}
	for _, login := range s.logins {
		errs = append(errs, login.close())
	}
	return errors.Join(errs...)
}

// Handler exposes the runtime on /mcp using the official SDK streamable HTTP
// handler, automatically projects each tool at /api/{tool-name}, and retains
// the pod health probe plus operator admin endpoints.
//
// Stateless is required, not merely preferred: the SDK rejects a 2026-07-28
// client outright on a session-backed handler. Older clients still negotiate
// their own version here, they just stop receiving an `Mcp-Session-Id`.
// mcp-beaver holds no cross-call state of its own, so nothing is lost.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s.sdk
	}, &mcp.StreamableHTTPOptions{
		JSONResponse: true,
		Stateless:    true,
		// Ties the in-flight handler to the originating HTTP request, so a
		// caller that has gone away stops work here instead of leaving it
		// running against an upstream with nowhere to deliver the answer.
		// That abandoned-but-still-running shape is what #49 caught: a root
		// span with no parent, outliving the turn that issued it.
		//
		// The SDK applies this only to >= 2026-07-28 clients, where the POST
		// is the whole request lifecycle. Older clients are unaffected, which
		// is why the per-call bound below is not redundant with it.
		PropagateRequestCancellation: true,
	})
	mux.Handle("/mcp", captureTransportSpan(mcpHandler))
	mux.HandleFunc(apiPrefix, s.serveAPITool)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc(adminDescribePath, s.serveAdminDescribe)
	mux.HandleFunc(adminReloadPath, s.serveAdminReload)
	if len(s.logins) > 0 {
		mux.HandleFunc(oauthCallbackPath, s.serveOAuthCallback)
		mux.HandleFunc(oauthLoginPath, func(w http.ResponseWriter, r *http.Request) { serveOAuthLogin(s.logins, w, r) })
	}
	if s.files != nil {
		mux.Handle(s.filesPrefix, s.files)
	}
	return otelhttp.NewHandler(withRequestDeadline(s.transportDeadline(), mux), "mcp-beaver HTTP",
		// A file link is its own capability, and a callback URL carries the
		// authorization code, so both are kept out of traces.
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && r.URL.Path != oauthCallbackPath && (s.files == nil || !strings.HasPrefix(r.URL.Path, s.filesPrefix))
		}),
	)
}

// responseGrace is the headroom the transport deadline keeps over the per-call
// one, so the tool is always what expires first.
//
// Without it both deadlines fire on the same tick and the request context dies
// while the runtime is still serializing the timeout error, so the caller gets
// an empty body rather than a stated failure - a wedged upstream would then be
// indistinguishable from a crashed pod, which is the confusion #49 started in.
const responseGrace = 5 * time.Second

func (s *Server) transportDeadline() time.Duration {
	if s.requestTimeout <= 0 {
		return 0
	}
	return s.requestTimeout + responseGrace
}

// withRequestDeadline bounds every request but the health probe. The deadline
// rides the request context, so it reaches the outbound upstream call rather
// than only cutting the response: opcore's Execute and the proxy client both
// take this context, and both abort on it. That is the difference between a
// bounded tool error and a socket the runtime holds until the caller gives up.
//
// /healthz is exempt because a liveness probe that can be failed by a wedged
// upstream turns one slow dependency into a pod restart loop.
func withRequestDeadline(timeout time.Duration, next http.Handler) http.Handler {
	if timeout <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func captureTransportSpan(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloned := r.Clone(r.Context())
		cloned.Header = r.Header.Clone()
		cloned.Header.Del(transportTraceparentHeader)
		spanContext := trace.SpanContextFromContext(r.Context())
		if !spanContext.IsValid() {
			next.ServeHTTP(w, cloned)
			return
		}
		cloned.Header.Set(transportTraceparentHeader, fmt.Sprintf(
			"00-%s-%s-%02x",
			spanContext.TraceID(), spanContext.SpanID(), byte(spanContext.TraceFlags()),
		))
		next.ServeHTTP(w, cloned)
	})
}

func (s *Server) installMiddleware() {
	s.sdk.AddReceivingMiddleware(s.telemetry.serverMiddleware, func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if method == "tools/call" {
				if jerr, ok := err.(*jsonrpc.Error); ok && jerr.Code == jsonrpc.CodeInvalidParams {
					if strings.HasPrefix(jerr.Message, "unknown tool") {
						// The call never reaches withLogging, so this is the only
						// server-side record of the refusal.
						tool := toolFromRequest(req)
						refusal, rule := allowlistRefusal(tool), "allowlist"
						if s.refusal != nil {
							if why, ok := s.refusal(tool); ok {
								refusal, rule = toolError(errors.New(why)), "withheld"
							}
						}
						recordRefusal(ctx, tool, rule)
						logger.WarnContext(ctx, "tool call refused",
							slog.String("tool", tool), slog.String("outcome", "tool_error"),
							slog.String("reason", redactReason(firstTextContent(refusal))))
						return refusal, nil
					}
				}
			}
			if err == nil {
				s.applyCacheTTL(res)
			}
			return res, err
		}
	})
}

// Cache TTLs for list results. 2026-07-28 requires `ttlMs` on every cacheable
// list result, and the SDK leaves it at 0, which tells a client the response is
// immediately stale and to re-list on every turn.
//
// A spec-driven surface is fixed for the process lifetime: the spec is baked
// into the image and `/admin/reload` answers restart-required, so the list can
// only change by the pod restarting. A proxied surface mirrors an upstream that
// can change under us, so it re-lists far more often. A client holding a stale
// list still fails closed, since an absent grant is an absent tool.
const (
	specListTTLMs     = 300_000
	upstreamListTTLMs = 60_000
)

// applyCacheTTL stamps the freshness hint on list results. cacheScope is left
// to the SDK, which defaults it to "public": a mcp-beaver tool list is derived
// from policy, identical for every caller of the server, and never per-user.
func (s *Server) applyCacheTTL(res mcp.Result) {
	ttl := specListTTLMs
	if len(s.upstreams) > 0 {
		ttl = upstreamListTTLMs
	}
	switch typed := res.(type) {
	case *mcp.ListToolsResult:
		typed.TTLMs = ttl
	case *mcp.ListPromptsResult:
		typed.TTLMs = ttl
	case *mcp.ListResourcesResult:
		typed.TTLMs = ttl
	case *mcp.ListResourceTemplatesResult:
		typed.TTLMs = ttl
	case *mcp.ReadResourceResult:
		typed.TTLMs = ttl
	}
}

// Registration is where logging is applied rather than in New, so every served
// tool is covered by construction: grants, the info tool, withheld stubs, the
// SSM readers, and the upstream proxy all arrive here. Inside the telemetry
// wrapper, so a logged call carries the span it belongs to.
func (s *Server) registerTool(tool *mcp.Tool, handler mcp.ToolHandler) {
	handler = withLogging(tool.Name, handler)
	handler = s.telemetry.toolHandler(tool.Name, handler)
	handler = s.withToolDeadline(handler)
	s.mu.Lock()
	s.handlers[tool.Name] = handler
	s.mu.Unlock()
	s.sdk.AddTool(tool, handler)
}

// addTool registers a tool the upstream added after startup.
func (s *Server) addTool(tool *mcp.Tool, handler mcp.ToolHandler) {
	s.mu.Lock()
	s.tools = append(s.tools, tool)
	s.mu.Unlock()
	s.registerTool(tool, handler)
}

func (s *Server) handlerFor(name string) mcp.ToolHandler {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.handlers[name]
}

// servedTools is the served surface, copied under the lock.
func (s *Server) servedTools() []*mcp.Tool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]*mcp.Tool(nil), s.tools...)
}

// withToolDeadline bounds one tool call at the handler, independent of how the
// call arrived.
//
// The transport-level deadline is not sufficient on its own. The SDK
// propagates HTTP request cancellation only for >= 2026-07-28 clients, so an
// older client's call would otherwise run unbounded no matter what the inbound
// request said - which is the case #49 hit, and the reason a bound written
// only at the edge would have looked correct and done nothing.
//
// The deadline is read at call time rather than captured at registration, so
// SetRequestTimeout works after the tools are wired.
func (s *Server) withToolDeadline(next mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		timeout := s.requestTimeout
		if timeout <= 0 {
			return next(ctx, req)
		}
		// Never extend a deadline the caller already set tighter than ours.
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
			return next(ctx, req)
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return next(ctx, req)
	}
}

func localTools(descs []opcore.Descriptor) ([]*mcp.Tool, error) {
	out := make([]*mcp.Tool, 0, len(descs))
	seen := map[string]bool{}
	sort.Slice(descs, func(i, j int) bool { return toolName(descs[i]) < toolName(descs[j]) })
	for _, d := range descs {
		tname := toolName(d)
		if seen[tname] {
			return nil, fmt.Errorf("mcp-beaver: duplicate tool name %q from grant %q", tname, d.Grant)
		}
		seen[tname] = true
		out = append(out, toolSpec(d))
	}
	return out, nil
}

func toolSpecFromUpstream(tool *mcp.Tool) *mcp.Tool {
	if tool == nil {
		return nil
	}
	return cloneTool(tool)
}

func cloneTool(tool *mcp.Tool) *mcp.Tool {
	if tool == nil {
		return nil
	}
	cloned := *tool
	return &cloned
}

func newSDKServer(name string, icons []mcp.Icon, instructions string) *mcp.Server {
	return mcp.NewServer(
		&mcp.Implementation{Name: name, Version: Version, Icons: icons},
		&mcp.ServerOptions{
			Instructions: renderInstructions(instructions),
			// Empty rather than nil: nil means the SDK's historical
			// {"logging":{}} default, and 2026-07-28 deprecates Logging along
			// with Roots and Sampling. The suggested migration is
			// OpenTelemetry, which this runtime already emits. tools,
			// prompts, and resources are still inferred from what is
			// registered, so this drops only the deprecated claim.
			Capabilities: &mcp.ServerCapabilities{},
		},
	)
}

func toolSpec(d opcore.Descriptor) *mcp.Tool {
	return &mcp.Tool{
		Name:         toolName(d),
		Title:        toolTitle(d),
		Description:  describe(d),
		InputSchema:  json.RawMessage(d.InputSchema().JSONSchema()),
		OutputSchema: resultOutputSchema,
		Annotations:  toolAnnotations(d),
	}
}

func toolHandler(rt *opcore.Runtime, desc opcore.Descriptor, pins []queryPin, extract *extractSpec, providers ProviderSet, dropUndeclared bool) mcp.ToolHandler {
	schema := desc.InputSchema()
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var rawArgs map[string]any
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &rawArgs); err != nil {
				return toolError(fmt.Errorf("invalid tool arguments: %w", err)), nil
			}
		}
		// `ignore-undeclared-arguments` leaves the drop to splitArgs below.
		if unknown := undeclaredArgs(schemaNames(schema), rawArgs); len(unknown) > 0 && !dropUndeclared {
			recordRefusal(ctx, toolName(desc), "undeclared-arg")
			return toolError(undeclaredArgError(toolName(desc), unknown, schemaNames(schema))), nil
		}
		args := splitArgs(schema, rawArgs)
		keepNumberDigits(args, req.Params.Arguments)
		if desc.SQL == nil {
			keepBodyDigits(args.Body, req.Params.Arguments)
		}
		// A pinned parameter is absent from the schema, so a caller supplying it
		// is now refused above rather than silently overruled here, and this
		// assignment still cannot be contested.
		if len(pins) > 0 {
			resolved, err := resolveQueryPins(ctx, pins, providers)
			if err != nil {
				return toolError(err), nil
			}
			for name, value := range resolved {
				args.Query[name] = value
			}
		}
		callCtx, links := captureLinks(ctx)
		resp, err := (&opcore.Operation{Desc: desc, RT: rt}).Execute(callCtx, args)
		if err != nil {
			// umbra's own guards fail with this code and emit their own audit span.
			if exitcode.Of(err) == exitcode.PolicyDenied {
				markRefusal(ctx, "policy-denied")
			}
			return toolError(err), nil
		}
		if extract != nil {
			return extractToolSuccess(ctx, resp, extract), nil
		}
		return toolSuccess(resp, desc, nextPageFrom(*links, desc, authQueryNames(rt.Auth))), nil
	}
}

// toolName projects a descriptor onto its MCP tool name: `verb_resource`, e.g.
// `create_issue`. Leaf is the verb, Group the resource. See docs/FEATURES.md.
func toolName(d opcore.Descriptor) string {
	return d.Leaf + "_" + d.Group
}

func toolTitle(d opcore.Descriptor) string {
	title := strings.NewReplacer("_", " ", "-", " ").Replace(toolName(d))
	if title == "" {
		return ""
	}
	return strings.ToUpper(title[:1]) + title[1:]
}

// describe is the tool's human description: the Guardfile `describe "..."` note
// when present, else a user-goal sentence derived from the authorizing grant.
func describe(d opcore.Descriptor) string {
	if strings.TrimSpace(d.Describe) != "" {
		return d.Describe
	}
	return fmt.Sprintf("Use this when the user wants to %s %s through the configured upstream service.", d.Leaf, d.Group)
}

func toolAnnotations(d opcore.Descriptor) *mcp.ToolAnnotations {
	destructive := d.Destructive
	openWorld := true
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    isReadOnlyMethod(d.Method),
		DestructiveHint: &destructive,
		IdempotentHint:  isIdempotentMethod(d.Method),
		OpenWorldHint:   &openWorld,
	}
}

func isReadOnlyMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isIdempotentMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

func (s *Server) specName() string {
	if s.specPath == "" {
		return s.name
	}
	base := s.specPath
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	base = strings.TrimSuffix(base, ".kdl")
	base = strings.TrimSuffix(base, ".mcp")
	if base == "" {
		return s.name
	}
	return base
}

// fingerprintTool serializes the upstream tool contract into a stable digest.
func fingerprintTool(tool *mcp.Tool) (string, error) {
	raw, err := json.Marshal(tool)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
