package mcpserver

import (
	"net/http/httptest"
	"strings"
	"testing"
)

const siblingBody = `
mcp-upstream "test/hc" {
    url "http://127.0.0.1:1/mcp"
    can "browse"
}
`

// A hosted upstream whose credential is two secrets joined: the guardfile
// states one header with two value sources, and the upstream sees them joined.
func TestUpstreamHeaderNodeJoinsTwoSourcesOnTheWire(t *testing.T) {
	t.Setenv("HC_KEY_ID", "id-1")
	t.Setenv("HC_KEY_SECRET", "secret-9")
	up, seen := authedUpstream(t, "Bearer id-1:secret-9")
	s := proxyFromSpec(t, "hc", `upstream-header "Authorization" "Bearer {env:HC_KEY_ID}:{env:HC_KEY_SECRET}"

mcp-upstream "test/hc" {
    url "`+up.URL+`/mcp"
    can "browse"
}
`)
	defer func() { _ = s.Close() }()
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()

	body := decodeAPIResult(t, postAPI(t, proxy.Client(), proxy.URL+"/api/browse", "application/json", `{"q":"ramen"}`))
	if got := firstText(t, body); got != "upstream:ramen" {
		t.Fatalf("body = %v, want the call to pass the upstream's credential check", body)
	}
	for _, got := range seen() {
		if got != "Bearer id-1:secret-9" {
			t.Errorf("upstream saw Authorization %q, want the two sources joined", got)
		}
	}
}

func TestUpstreamHeaderNodeFailsClosed(t *testing.T) {
	cases := map[string]string{
		"no argument":      `upstream-header`,
		"one argument":     `upstream-header "Authorization"`,
		"three arguments":  `upstream-header "Authorization" "Bearer {env:A}" "x"`,
		"a child":          `upstream-header "Authorization" "Bearer {env:A}" { text "x" }`,
		"a property":       `upstream-header "Authorization" "Bearer {env:A}" mode="x"`,
		"no source":        `upstream-header "Authorization" "Bearer abc"`,
		"unknown provider": `upstream-header "Authorization" "Bearer {vault:A}"`,
		"same header twice": `upstream-header "Authorization" "Bearer {env:A}"` + "\n" +
			`upstream-header "authorization" "Bearer {env:B}"`,
	}
	for name, node := range cases {
		if _, err := ParseUpstreamSpec("hc.mcp.kdl", []byte(node+"\n"+siblingBody)); err == nil {
			t.Errorf("%s: the guardfile was accepted, want fail-closed", name)
		}
	}
}

// The node may not shadow umbra's `auth`: two sources for one header would let
// the later silently win.
func TestUpstreamHeaderNodeRefusesTheHeaderAuthAlreadyPresents(t *testing.T) {
	src := `upstream-header "Authorization" "Bearer {env:A}:{env:B}"

mcp-upstream "test/hc" {
    url "http://127.0.0.1:1/mcp"
    auth header-token { header "Authorization"; prefix "Bearer "; value env "C" }
    can "browse"
}
`
	_, err := ParseUpstreamSpec("hc.mcp.kdl", []byte(src))
	if err == nil || !strings.Contains(err.Error(), "set twice") {
		t.Fatalf("err = %v, want the duplicate header refused", err)
	}
}

func TestToolDescriptionReachesToolsListUnderThePrefix(t *testing.T) {
	up := accountUpstream(t)
	defer up.Close()
	s := proxyFromSpec(t, "mail", `description-prefix "Acts as kai@coilyco.ai."
tool-description "search_mail" "Search one mailbox by query."

mcp-upstream "test/mail" {
    url "`+up.URL+`/mcp"
    can "search_mail"
}
`)
	defer func() { _ = s.Close() }()
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()

	mail := listServedTools(t, proxy)["search_mail"]
	if mail.Description != "Acts as kai@coilyco.ai. Search one mailbox by query." {
		t.Errorf("description = %q, want the override under the prefix and the upstream's text gone", mail.Description)
	}
}

func TestToolDescriptionLeavesOtherToolsAndTheCallPathAlone(t *testing.T) {
	up := accountUpstream(t)
	defer up.Close()
	s := proxyFromSpec(t, "mail", `tool-description "search_mail" "Search one mailbox by query."

mcp-upstream "test/mail" {
    url "`+up.URL+`/mcp"
    can "search_mail"
}
`)
	defer func() { _ = s.Close() }()
	proxy := httptest.NewServer(s.Handler())
	defer proxy.Close()

	mail := listServedTools(t, proxy)["search_mail"]
	if mail.Description != "Search one mailbox by query." {
		t.Errorf("description = %q, want the bare override with no prefix stated", mail.Description)
	}
	if _, has := mail.InputSchema.Properties["query"]; !has {
		t.Errorf("properties = %v, want the schema untouched", mail.InputSchema.Properties)
	}
	body := decodeAPIResult(t, postAPI(t, proxy.Client(), proxy.URL+"/api/search_mail", "application/json", `{"user_google_email":"a@b.c","query":"x"}`))
	if got := firstText(t, body); got != "as=a@b.c q=x" {
		t.Errorf("call returned %q, want the upstream reached as before", got)
	}
}

func TestToolDescriptionFailsClosed(t *testing.T) {
	cases := map[string]string{
		"no argument":    `tool-description`,
		"one argument":   `tool-description "browse"`,
		"a child":        `tool-description "browse" "x" { text "y" }`,
		"a property":     `tool-description "browse" "x" mode="y"`,
		"empty text":     `tool-description "browse" " "`,
		"empty tool":     `tool-description "" "x"`,
		"too long":       `tool-description "browse" "` + strings.Repeat("x", maxToolDescriptionLen+1) + `"`,
		"duplicate tool": `tool-description "browse" "a"` + "\n" + `tool-description "browse" "b"`,
		"unserved tool":  `tool-description "other" "x"`,
	}
	for name, node := range cases {
		if _, err := ParseUpstreamSpec("hc.mcp.kdl", []byte(node+"\n"+siblingBody)); err == nil {
			t.Errorf("%s: the guardfile was accepted, want fail-closed", name)
		}
	}
	spec, err := ParseUpstreamSpec("hc.mcp.kdl", []byte(`tool-description "browse" "Browse the index."`+"\n"+siblingBody))
	if err != nil {
		t.Fatalf("ParseUpstreamSpec: %v", err)
	}
	if spec.ToolDescriptions["browse"] != "Browse the index." {
		t.Errorf("descriptions = %v", spec.ToolDescriptions)
	}
}

// Under `serve all` the surface is the upstream's answer, so a rewrite of a
// denied tool is the one offline check left: nothing would apply it.
func TestToolDescriptionOnADeniedToolIsRefusedUnderServeAll(t *testing.T) {
	src := `serve all
deny "send_email" class="send-as-owner" reason="Mails as the owner."
tool-description "send_email" "Send."

mcp-upstream "test/mail" {
    url "http://127.0.0.1:1/mcp"
}
`
	_, err := ParseUpstreamSpec("mail.mcp.kdl", []byte(src))
	if err == nil || !strings.Contains(err.Error(), toolDescriptionNode) {
		t.Fatalf("err = %v, want the rewrite of a denied tool refused", err)
	}
}
