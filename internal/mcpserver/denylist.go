package mcpserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"

	kdl "github.com/calico32/kdl-go"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DenyClass is one of the three kinds of tool the full-set mode refuses to
// serve unread. The set is closed on purpose: a class nobody named is a reason
// nobody reviewed (COI-3937). See docs/upstream.md.
type DenyClass string

// The three classes.
const (
	DenySendAsOwner        DenyClass = "send-as-owner"
	DenyMoney              DenyClass = "money"
	DenyIrreversibleDelete DenyClass = "irreversible-delete"
)

var denyClasses = []DenyClass{DenySendAsOwner, DenyMoney, DenyIrreversibleDelete}

// ToolDeny is one `deny "<tool>" class=".." reason=".."`.
type ToolDeny struct {
	Tool   string
	Class  DenyClass
	Reason string
}

// ToolAccept is one `accept "<tool>" reason=".."`: a reviewed tool that looks
// like a class and is served anyway, or a destructive tool admitted ahead of
// the upstream adding it.
type ToolAccept struct {
	Tool   string
	Reason string
}

// DenyPolicy is the deny-list half of an upstream proxy. ServeAll opts into the
// upstream's full tool set minus Denies. Accepts are meaningful in both modes,
// because `lint-upstream --deny-check` reads them against an allowlist too.
type DenyPolicy struct {
	ServeAll bool
	Denies   []ToolDeny
	Accepts  []ToolAccept
}

func (p DenyPolicy) denied(tool string) (ToolDeny, bool) {
	for _, d := range p.Denies {
		if d.Tool == tool {
			return d, true
		}
	}
	return ToolDeny{}, false
}

func (p DenyPolicy) accepted(tool string) bool {
	return slices.ContainsFunc(p.Accepts, func(a ToolAccept) bool { return a.Tool == tool })
}

// ValidateDenyPolicy is the one authority on a deny policy's shape, shared by
// the guardfile parse and the flag form. allowlist is the stated `can` or
// `--tool` set, which full-set mode refuses beside it.
func ValidateDenyPolicy(p DenyPolicy, allowlist []string) error {
	if p.ServeAll && len(allowlist) > 0 {
		return fmt.Errorf("mcp-beaver: `serve all` serves the upstream's whole tool set, so it takes no allowlist: drop the `can`/--tool entries or drop `serve all`")
	}
	if !p.ServeAll && len(p.Denies) > 0 {
		return fmt.Errorf("mcp-beaver: `deny` needs `serve all`: a closed allowlist already denies every tool it does not name")
	}
	seen := map[string]string{}
	for _, d := range p.Denies {
		if err := checkPolicyEntry("deny", d.Tool, d.Reason, seen); err != nil {
			return err
		}
		if !slices.Contains(denyClasses, d.Class) {
			return fmt.Errorf("mcp-beaver: `deny %q` class %q is not one of send-as-owner, money, irreversible-delete", d.Tool, d.Class)
		}
	}
	for _, a := range p.Accepts {
		if err := checkPolicyEntry("accept", a.Tool, a.Reason, seen); err != nil {
			return err
		}
	}
	return nil
}

func checkPolicyEntry(node, tool, reason string, seen map[string]string) error {
	if strings.TrimSpace(tool) == "" {
		return fmt.Errorf("mcp-beaver: `%s` needs a non-empty tool name", node)
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("mcp-beaver: `%s %q` needs a non-empty reason", node, tool)
	}
	if prior, dup := seen[tool]; dup {
		return fmt.Errorf("mcp-beaver: tool %q is named by `%s` and `%s`; one decision per tool", tool, prior, node)
	}
	seen[tool] = node
	return nil
}

// parseDenyPolicy reads the top-level `serve`, `deny`, and `accept` siblings.
func parseDenyPolicy(sources []guardSource) (DenyPolicy, error) {
	var out DenyPolicy
	nodes, err := parseInlineNodes(sources, "deny policy")
	if err != nil {
		return out, err
	}
	sawServe := false
	for _, sn := range nodes {
		n := sn.node
		switch n.Name() {
		case "serve":
			if sawServe {
				return out, fmt.Errorf("mcp-beaver: duplicate `serve` node")
			}
			sawServe = true
			if len(n.Arguments()) != 1 || n.Arg(0).String() != "all" || len(n.Properties()) > 0 || len(n.Children().Nodes) > 0 {
				return out, fmt.Errorf("mcp-beaver: `serve` takes exactly `serve all` (fail-closed)")
			}
			out.ServeAll = true
		case "deny":
			d, err := parseDenyNode(n)
			if err != nil {
				return out, err
			}
			out.Denies = append(out.Denies, d)
		case "accept":
			a, err := parseAcceptNode(n)
			if err != nil {
				return out, err
			}
			out.Accepts = append(out.Accepts, a)
		}
	}
	return out, nil
}

func parseDenyNode(n *kdl.Node) (ToolDeny, error) {
	tool, err := oneStringArg(n, "deny")
	if err != nil {
		return ToolDeny{}, err
	}
	d := ToolDeny{Tool: tool}
	props, err := policyProps(n, "deny", "class", "reason")
	if err != nil {
		return d, err
	}
	d.Class, d.Reason = DenyClass(props["class"]), props["reason"]
	return d, nil
}

func parseAcceptNode(n *kdl.Node) (ToolAccept, error) {
	tool, err := oneStringArg(n, "accept")
	if err != nil {
		return ToolAccept{}, err
	}
	props, err := policyProps(n, "accept", "reason")
	if err != nil {
		return ToolAccept{}, err
	}
	return ToolAccept{Tool: tool, Reason: props["reason"]}, nil
}

func policyProps(n *kdl.Node, node string, want ...string) (map[string]string, error) {
	if len(n.Children().Nodes) > 0 {
		return nil, fmt.Errorf("mcp-beaver: `%s` takes properties, not children (fail-closed)", node)
	}
	out := map[string]string{}
	for key, value := range n.Properties() {
		if !slices.Contains(want, key) {
			return nil, fmt.Errorf("mcp-beaver: unknown `%s` property %q (want %s; fail-closed)", node, key, strings.Join(want, ", "))
		}
		if value.Kind() != kdl.String {
			return nil, fmt.Errorf("mcp-beaver: `%s` property %q wants a string", node, key)
		}
		out[key] = value.String()
	}
	return out, nil
}

// ParseDenyFlag reads the `--deny <tool>=<class>:<reason>` form.
func ParseDenyFlag(raw string) (ToolDeny, error) {
	tool, rest, ok := strings.Cut(raw, "=")
	class, reason, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 {
		return ToolDeny{}, fmt.Errorf("mcp-beaver: --deny %q must be <tool>=<class>:<reason>", raw)
	}
	return ToolDeny{Tool: strings.TrimSpace(tool), Class: DenyClass(strings.TrimSpace(class)), Reason: strings.TrimSpace(reason)}, nil
}

// ParseAcceptFlag reads the `--accept <tool>=<reason>` form.
func ParseAcceptFlag(raw string) (ToolAccept, error) {
	tool, reason, ok := strings.Cut(raw, "=")
	if !ok {
		return ToolAccept{}, fmt.Errorf("mcp-beaver: --accept %q must be <tool>=<reason>", raw)
	}
	return ToolAccept{Tool: strings.TrimSpace(tool), Reason: strings.TrimSpace(reason)}, nil
}

// denyRefusal is what a caller gets for a denied tool: the allowlist refusal's
// shape, naming the class and reason the guardfile gave.
func denyRefusal(d ToolDeny) string {
	return fmt.Sprintf("tool %q is denied on this server (%s): %s. The deny list refused the call, and nothing was sent upstream", d.Tool, d.Class, strings.TrimRight(d.Reason, "."))
}

// heldRefusal is what a caller gets for a destructive tool the upstream added
// after this server started.
func heldRefusal(tool string) string {
	return fmt.Sprintf("tool %q is withheld: the upstream added it after this server started and marks it destructiveHint. A guardfile must name it with `accept` or `deny` before it is served, and nothing was sent upstream", tool)
}

func destructive(tool *mcp.Tool) bool {
	return tool.Annotations != nil && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint
}

// DenyFinding is one tool `lint-upstream --deny-check` wants a decision on.
type DenyFinding struct {
	Tool    string
	Class   DenyClass
	Signals []string
}

// denyWords are the name segments and description words behind each class.
// Description words carry the third-person verb forms too, and leave out
// `message`, which a description far more often uses as a noun.
var denyWords = map[DenyClass]struct{ name, description []string }{
	DenySendAsOwner: {
		name:        []string{"send", "post", "publish", "reply", "tweet", "email", "message"},
		description: []string{"send", "sends", "post", "posts", "publish", "publishes", "reply", "replies", "tweet", "tweets", "email", "emails"},
	},
	DenyMoney: {
		name:        []string{"pay", "payment", "transfer", "charge", "refund", "invoice"},
		description: []string{"pay", "pays", "payment", "transfer", "transfers", "charge", "charges", "refund", "refunds", "invoice", "invoices"},
	},
	DenyIrreversibleDelete: {
		name:        []string{"delete", "purge", "destroy"},
		description: []string{"delete", "deletes", "purge", "purges", "destroy", "destroys"},
	},
}

// DenyCheck returns, sorted by tool, each served tool that looks like a deny
// class and is neither denied nor accepted. allowlist is the served set when
// the policy is not full-set. A readOnlyHint tool is spared the word screen,
// since it declares it changes nothing, but never the destructiveHint one.
func DenyCheck(tools []*mcp.Tool, policy DenyPolicy, allowlist []string) []DenyFinding {
	var out []DenyFinding
	for _, tool := range tools {
		if tool == nil || policy.accepted(tool.Name) {
			continue
		}
		if _, denied := policy.denied(tool.Name); denied {
			continue
		}
		if !policy.ServeAll && !slices.Contains(allowlist, tool.Name) {
			continue
		}
		if f, ok := classifyTool(tool); ok {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tool < out[j].Tool })
	return out
}

func classifyTool(tool *mcp.Tool) (DenyFinding, bool) {
	f := DenyFinding{Tool: tool.Name}
	var nameHits, descHits []DenyClass
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		segments := nameSegments(tool.Name)
		words := descriptionWords(tool.Description)
		for _, class := range denyClasses {
			for _, w := range denyWords[class].name {
				if slices.Contains(segments, w) {
					f.Signals = append(f.Signals, fmt.Sprintf("name %q", w))
					nameHits = appendOnce(nameHits, class)
				}
			}
			for _, w := range denyWords[class].description {
				if slices.Contains(words, w) {
					f.Signals = append(f.Signals, fmt.Sprintf("description %q", w))
					descHits = appendOnce(descHits, class)
				}
			}
		}
		all := append(append([]string{}, segments...), words...)
		if slices.Contains(all, "permanently") && (slices.Contains(all, "remove") || slices.Contains(all, "removes")) {
			f.Signals = append(f.Signals, `"remove permanently"`)
			nameHits = appendOnce(nameHits, DenyIrreversibleDelete)
		}
	}
	if destructive(tool) {
		f.Signals = append([]string{"destructiveHint=true"}, f.Signals...)
	}
	switch {
	case len(nameHits) > 0:
		f.Class = nameHits[0]
	case len(descHits) > 0:
		f.Class = descHits[0]
	case destructive(tool):
		f.Class = DenyIrreversibleDelete
	default:
		return f, false
	}
	return f, true
}

func appendOnce(in []DenyClass, c DenyClass) []DenyClass {
	if slices.Contains(in, c) {
		return in
	}
	return append(in, c)
}

func descriptionWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) })
}

// ParseToolsFixture reads a recorded tools/list answer for an offline
// `--deny-check`: the JSON-RPC response, its result, or the bare tool array.
func ParseToolsFixture(raw []byte) ([]*mcp.Tool, error) {
	var envelope struct {
		Result *struct {
			Tools []*mcp.Tool `json:"tools"`
		} `json:"result"`
		Tools []*mcp.Tool `json:"tools"`
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var tools []*mcp.Tool
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, fmt.Errorf("mcp-beaver: tools fixture: %w", err)
		}
		return tools, nil
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("mcp-beaver: tools fixture: %w", err)
	}
	if envelope.Result != nil {
		return envelope.Result.Tools, nil
	}
	if envelope.Tools == nil {
		return nil, fmt.Errorf("mcp-beaver: tools fixture carries no `tools` array")
	}
	return envelope.Tools, nil
}
