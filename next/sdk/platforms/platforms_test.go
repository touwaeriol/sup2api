package platforms

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

func TestBuiltinPlatforms(t *testing.T) {
	ids := []string{}
	protocols := map[string]string{}
	for _, p := range Builtin() {
		ids = append(ids, p.ID)
		if len(p.Endpoints) == 0 {
			t.Fatalf("%s has no endpoints", p.ID)
		}
		if p.Usage.Semantics != "exclusive" && p.Usage.Semantics != "inclusive" {
			t.Errorf("%s: usage semantics %q", p.ID, p.Usage.Semantics)
		}
		endpointIDs := map[string]bool{}
		for _, e := range p.Endpoints {
			if !strings.HasPrefix(e.Protocol, p.ID+".") {
				t.Errorf("%s: protocol %q must start with the platform id", p.ID, e.Protocol)
			}
			if owner, dup := protocols[e.Protocol]; dup && owner != p.ID {
				t.Errorf("protocol %s declared by %s and %s", e.Protocol, owner, p.ID)
			}
			protocols[e.Protocol] = p.ID
			if endpointIDs[e.ID] {
				t.Errorf("%s: duplicate endpoint id %s", p.ID, e.ID)
			}
			endpointIDs[e.ID] = true
			if (e.Kind != manifest.EndpointKindProxy && e.Kind != manifest.EndpointKindWebSocket) || (e.Billing != "usage" && e.Billing != "free") || e.ErrorFormat != p.ID {
				t.Errorf("%s/%s: kind %q billing %q errorFormat %q", p.ID, e.ID, e.Kind, e.Billing, e.ErrorFormat)
			}
			if e.Request.ModelPath == "" && e.Request.ModelParam == "" {
				t.Errorf("%s/%s: no model source", p.ID, e.ID)
			}
			if e.Request.ModelParam != "" && !strings.Contains(e.Path, ":"+e.Request.ModelParam) {
				t.Errorf("%s/%s: modelParam %q not in path %s", p.ID, e.ID, e.Request.ModelParam, e.Path)
			}
			if len(e.Auth.Headers) == 0 && e.Auth.Query == "" {
				t.Errorf("%s/%s: no auth source", p.ID, e.ID)
			}
			if u := e.Usage; u != nil && u.Semantics == "" {
				t.Errorf("%s/%s: endpoint usage without semantics", p.ID, e.ID)
			}
		}
		for _, r := range p.StickyRules {
			// Built-in rules match by protocol only (user requirement 2026-11-10)
			// and omit "model" from keyIncludes so mid-session model switches and
			// auxiliary helper calls stay bound to the same account.
			if len(r.Match.Protocols) == 0 || len(r.Match.Models) > 0 || len(r.Match.UserAgentContains) > 0 {
				t.Errorf("%s: sticky rule %s must match by protocol only, got %+v", p.ID, r.Name, r.Match)
			}
			if !slices.Equal(r.KeyIncludes, []string{"group", "rule"}) {
				t.Errorf("%s: sticky rule %s keyIncludes = %v, want [group rule]", p.ID, r.Name, r.KeyIncludes)
			}
			for _, pr := range r.Match.Protocols {
				if !slices.Contains(p.Protocols(), pr) {
					t.Errorf("%s: sticky rule %s matches foreign protocol %s", p.ID, r.Name, pr)
				}
			}
			switch r.Name {
			case "openai-prompt-cache-key":
				wantProtocols := []string{"openai.chat", "openai.responses", "openai.responses_ws", "openai.images"}
				if !slices.Equal(r.Match.Protocols, wantProtocols) {
					t.Errorf("openai-prompt-cache-key match.protocols = %v, want %v", r.Match.Protocols, wantProtocols)
				}
				if r.TTLSeconds != 14400 {
					t.Errorf("openai-prompt-cache-key ttlSeconds = %d, want 14400", r.TTLSeconds)
				}
				// Parent-thread keys MUST precede prompt_cache_key so spawned subagents
				// and guardian reviews route to the parent thread's account. Every source
				// MUST remain session-scoped (CONTRACTS §169): low-cardinality user-level
				// fields such as body:metadata.user_id and body:user would collapse all
				// conversations of a user onto one session and prompt_cache_key.
				wantSources := []manifest.StickyKeySource{
					{Type: "header", Name: "x-codex-parent-thread-id"},
					{Type: "body", Path: "client_metadata.x-codex-parent-thread-id"},
					{Type: "body", Path: "prompt_cache_key"},
					{Type: "header", Name: "session-id"},
					{Type: "header", Name: "thread-id"},
					{Type: "header", Name: "session_id"},
					{Type: "header", Name: "conversation_id"},
					{Type: "header", Name: "x-session-id"},
					{Type: "header", Name: "x-codex-image-turn-id"},
				}
				if !slices.Equal(r.KeySources, wantSources) {
					t.Errorf("openai-prompt-cache-key keySources = %+v, want %+v", r.KeySources, wantSources)
				}
			case "claude-code-session":
				wantProtocols := []string{"anthropic.messages"}
				if !slices.Equal(r.Match.Protocols, wantProtocols) {
					t.Errorf("claude-code-session match.protocols = %v, want %v", r.Match.Protocols, wantProtocols)
				}
				if r.TTLSeconds != 14400 {
					t.Errorf("claude-code-session ttlSeconds = %d, want 14400", r.TTLSeconds)
				}
				wantSources := []manifest.StickyKeySource{
					{Type: "body", Path: "metadata.user_id"},
					{Type: "header", Name: "x-claude-code-session-id"},
					{Type: "header", Name: "x-session-id"},
					{Type: "header", Name: "session_id"},
				}
				if !slices.Equal(r.KeySources, wantSources) {
					t.Errorf("claude-code-session keySources = %+v, want %+v", r.KeySources, wantSources)
				}
			}
		}
	}
	if !slices.Equal(ids, []string{manifest.PlatformAnthropic, manifest.PlatformGemini, manifest.PlatformOpenAI}) {
		t.Fatalf("builtin ids %v", ids)
	}
	if !IsBuiltin("anthropic") || !IsBuiltin("openai") || !IsBuiltin("gemini") || IsBuiltin("relay") {
		t.Fatal("IsBuiltin")
	}
}

// No two built-in endpoints may match the same request (same method and
// overlapping path patterns, including ":param" and ":param:suffix").
func TestBuiltinEndpointsDoNotConflict(t *testing.T) {
	type ep struct{ owner, method, path string }
	var all []ep
	for _, p := range Builtin() {
		for _, e := range p.Endpoints {
			all = append(all, ep{p.ID + "/" + e.ID, e.Method, e.Path})
		}
	}
	for i := range all {
		for j := i + 1; j < len(all); j++ {
			a, b := all[i], all[j]
			if a.method == b.method && patternsOverlap(a.path, b.path) {
				t.Errorf("%s %s overlaps %s %s", a.owner, a.path, b.owner, b.path)
			}
		}
	}
	// The overlap check itself.
	if !patternsOverlap("/v1/:x", "/v1/messages") || patternsOverlap("/v1beta/models/:m:generateContent", "/v1beta/models/:m:countTokens") ||
		!patternsOverlap("/v1beta/models/:m:countTokens", "/v1beta/models/:model") || patternsOverlap("/v1/a", "/v1/a/b") {
		t.Fatal("patternsOverlap")
	}
}

func TestProtocols(t *testing.T) {
	want := map[string][]string{
		"anthropic": {"anthropic.messages", "anthropic.count_tokens"},
		"openai":    {"openai.chat", "openai.responses", "openai.responses_ws", "openai.embeddings", "openai.images"},
		"gemini":    {"gemini.generate", "gemini.count_tokens", "gemini.embed", "gemini.batch_embed"},
	}
	for _, p := range Builtin() {
		if got := p.Protocols(); !slices.Equal(got, want[p.ID]) {
			t.Errorf("%s protocols %v, want %v", p.ID, got, want[p.ID])
		}
	}
}

// Only the two image endpoints restrict the account test: a generation costs an
// image (explicit), an edit needs an input image (never).
func TestEndpointTests(t *testing.T) {
	want := map[string]string{"images_generations": manifest.EndpointTestExplicit, "images_edits": manifest.EndpointTestNever}
	for _, p := range Builtin() {
		for _, e := range p.Endpoints {
			if e.Test != want[e.ID] {
				t.Errorf("%s: test %q, want %q", e.ID, e.Test, want[e.ID])
			}
		}
	}
}

// patternsOverlap reports whether some path matches both patterns (segments
// "static", ":param", ":param:suffix").
func patternsOverlap(a, b string) bool {
	sa, sb := strings.Split(strings.Trim(a, "/"), "/"), strings.Split(strings.Trim(b, "/"), "/")
	if len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if !segmentsOverlap(sa[i], sb[i]) {
			return false
		}
	}
	return true
}

func segmentsOverlap(a, b string) bool {
	suffix := func(s string) (param bool, suf string) {
		if !strings.HasPrefix(s, ":") {
			return false, s
		}
		if i := strings.IndexByte(s[1:], ':'); i >= 0 {
			return true, s[1+i:]
		}
		return true, ""
	}
	pa, xa := suffix(a)
	pb, xb := suffix(b)
	switch {
	case !pa && !pb:
		return a == b
	case pa && pb:
		return strings.HasSuffix(xa, xb) || strings.HasSuffix(xb, xa)
	case pa:
		return len(b) > len(xa) && strings.HasSuffix(b, xa)
	default:
		return len(a) > len(xb) && strings.HasSuffix(a, xb)
	}
}

// Gemini reports image tokens per modality (usageMetadata.promptTokensDetails
// and candidatesTokensDetails, arrays of {modality, tokenCount}); the
// platform-wide rules read the IMAGE share with the filter-sum form, so the
// four generation endpoints (v1beta and v1, JSON and stream), which declare no
// rules of their own, bill an image model's output as image tokens.
func TestGeminiImageTokenRules(t *testing.T) {
	var gem manifest.Platform
	for _, p := range Builtin() {
		if p.ID == manifest.PlatformGemini {
			gem = p
		}
	}
	want := map[string]manifest.UsageFilterSum{
		manifest.UsageImageInputTokens:  {Array: "usageMetadata.promptTokensDetails", Key: "modality", Value: "IMAGE", Field: "tokenCount"},
		manifest.UsageImageOutputTokens: {Array: "usageMetadata.candidatesTokensDetails", Key: "modality", Value: "IMAGE", Field: "tokenCount"},
	}
	maps := map[string]map[string]string{"json": gem.Usage.JSON.Map}
	for i, s := range gem.Usage.SSE {
		maps["sse"+strconv.Itoa(i)] = s.Map
	}
	if len(maps) < 2 {
		t.Fatalf("gemini usage has no SSE rules: %+v", gem.Usage)
	}
	for name, m := range maps {
		for field, w := range want {
			got, ok := manifest.ParseUsageFilterSum(m[field])
			if !ok || got != w {
				t.Errorf("%s %s = %q (%+v), want %+v", name, field, m[field], got, w)
			}
		}
	}
	gen := 0
	for _, e := range gem.Endpoints {
		if e.Protocol == "gemini.generate" {
			gen++
			if e.Usage != nil {
				t.Errorf("%s declares its own usage rules; the image token mapping is platform-wide", e.ID)
			}
		}
	}
	if gen != 4 {
		t.Fatalf("%d generation endpoints, want 4 (v1beta and v1)", gen)
	}
}

// The Gemini stream endpoints are the other form of the generate endpoint of
// their version (CONTRACTS §156), and every formOf is valid.
func TestFormOf(t *testing.T) {
	formOf := map[string]string{"stream_generate_content": "generate_content", "stream_generate_content_v1": "generate_content_v1"}
	partner := map[string]string{
		"generate_content": "stream_generate_content", "stream_generate_content": "generate_content",
		"generate_content_v1": "stream_generate_content_v1", "stream_generate_content_v1": "generate_content_v1",
	}
	for _, p := range Builtin() {
		for _, e := range p.Endpoints {
			if e.FormOf != formOf[e.ID] || p.FormOfProblem(e) != "" {
				t.Errorf("%s: formOf %q (%s), want %q", e.ID, e.FormOf, p.FormOfProblem(e), formOf[e.ID])
			}
			if o, _ := p.FormPartner(e); o.ID != partner[e.ID] {
				t.Errorf("%s: form partner %q, want %q", e.ID, o.ID, partner[e.ID])
			}
		}
	}
}

func TestEndpoint(t *testing.T) {
	if e, ok := Endpoint(manifest.PlatformGemini, "stream_generate_content_v1"); !ok || e.Path != "/v1/models/:model:streamGenerateContent" {
		t.Fatalf("got %+v %v", e, ok)
	}
	if _, ok := Endpoint(manifest.PlatformGemini, "images_edits"); ok {
		t.Fatal("found an openai endpoint on gemini")
	}
}
