package wiredisguise

import (
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

// localText has an environment block, which is normalized in the user messages of official clients, and local paths, which
// nothing rewrites. It does not start like an official prompt.
const localText = "Notes:\n<environment_context>\n  <cwd>/srv</cwd>\n  <shell>zsh</shell>\n  <shell_version>5.9-local</shell_version>\n" +
	"  <current_date>2020-02-03</current_date>\n  <timezone>Asia/Shanghai</timezone>\n</environment_context>\n" +
	"<permissions instructions>\nBe careful. The writable root is `/Users/bob/repo`.\n</permissions instructions>\n" +
	"<image name=[Image #1] path=\"/Users/bob/a.png\">\n<audio path=\"/Users/bob/b.wav\"> \u4f60好 & <b>"

// countText counts the string values of v that equal text.
func countText(v gjson.Result, text string) int {
	if v.Type == gjson.String && v.Str == text {
		return 1
	}
	n := 0
	if v.IsObject() || v.IsArray() {
		v.ForEach(func(_, elem gjson.Result) bool {
			n += countText(elem, text)
			return true
		})
	}
	return n
}

func TestThirdPartyTextIsNeverRewritten(t *testing.T) {
	text := strconv.Quote(localText)
	enc := "gAAAAAB" + codexprim.ShortSHA256Hex("a", 32) + codexprim.ShortSHA256Hex("b", 32) + codexprim.ShortSHA256Hex("c", 32)
	parts := `[{"type":"input_text","text":` + text + `}]`
	messages := `{"role":"system","content":` + text + `},{"type":"message","role":"developer","content":` + parts + `},` +
		`{"type":"message","role":"user","content":` + parts + `},{"role":"user","content":` + text + `},` +
		`{"type":"function_call","call_id":"call_1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":` + parts + `},` +
		`{"type":"function_call","call_id":"call_2","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_2","output":` + text + `},` +
		`{"type":"custom_tool_call","call_id":"call_3","name":"c","input":""},{"type":"custom_tool_call_output","call_id":"call_3","content_items":` + parts + `}`
	const messageTexts = 7
	for _, tc := range []struct {
		name, fields, lead string
		ws                 bool
		headers            map[string]string
	}{
		{name: "plain"}, // guards only: never was rewritten
		{name: "WebSocket continuation", fields: `,"previous_response_id":"resp_1"`, ws: true},
		{name: "WebSocket prewarm", fields: `,"generate":false`, ws: true},
		{name: "turn state header", headers: map[string]string{"X-Codex-Turn-State": "ts"}},
		{name: "turn state header on WebSocket", ws: true, headers: map[string]string{"x-codex-turn-state": "ts"}},
		{name: "turn state in client_metadata", fields: `,"client_metadata":{"x-codex-turn-state":"ts"}`},
		{name: "turn state in client_metadata on WebSocket", fields: `,"client_metadata":{"x-codex-turn-state":"ts"}`, ws: true},
		{name: "compaction first", lead: `{"type":"compaction","encrypted_content":"` + enc + `"},`},
		{name: "context_compaction first", lead: `{"type":"context_compaction"},`},
		{name: "encrypted assistant message first", lead: `{"type":"message","role":"assistant","content":[],"encrypted_content":"` + enc + `"},`},
		{name: "encrypted user message first", lead: `{"type":"message","role":"user","content":[],"encrypted_content":"` + enc + `"},`},
		{name: "image_generation tool_choice", fields: `,"tool_choice":{"type":"image_generation"},"tools":[{"type":"image_generation"}]`},
	} {
		for _, input := range []struct {
			name, json string
			texts      int
		}{
			{"array", `[` + tc.lead + messages + `]`, messageTexts},
			{"object", `{"type":"message","role":"user","content":` + parts + `}`, 1},
			{"string", text, 1},
		} {
			if tc.lead != "" && input.name != "array" {
				continue
			}
			for _, instructions := range []string{"", `,"instructions":` + text} {
				body := `{"model":"gpt-6.2-astra","input":` + input.json + instructions + tc.fields + `}`
				want := countText(gjson.Parse(body), localText)
				if instructions == "" && want != input.texts {
					t.Fatalf("%s input has %d texts, want %d", input.name, want, input.texts)
				}
				got := shapeClientTurn(t, nativeProtocol(tc.ws), tc.ws, tc.headers, body)
				if n := countText(got.Get("input"), localText); n != want {
					t.Errorf("%s, %s input%.15s: %d of %d texts unchanged: %s", tc.name, input.name, instructions, n, want, got.Get("input").Raw)
				}
			}
		}
	}
}

// environmentNormalized reports whether the user's localText went out with its environment block normalized and everything
// around it, the local paths included, as it was.
func environmentNormalized(sent gjson.Result) bool {
	before, rest, _ := strings.Cut(localText, "<environment_context>")
	_, after, _ := strings.Cut(rest, "</environment_context>")
	const normalized = "<environment_context>\n  <cwd>/srv</cwd>\n  <shell>zsh</shell>\n" +
		"  <current_date>2026-12-15</current_date>\n  <timezone>Etc/UTC</timezone>\n</environment_context>"
	return countText(sent.Get("input"), before+normalized+after) == 1
}

// Nothing rewrites local paths, not even for official clients: image and audio tags and the writable roots go out as sent.
func TestOfficialLocalPathsGoOutAsSent(t *testing.T) {
	official := map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`}
	paths := localText[strings.Index(localText, "<permissions"):]
	base := "You are Codex, based on GPT-5.\n" + paths
	part := func(text string) string { return `[{"type":"input_text","text":` + strconv.Quote(text) + `}]` }
	escaped := strings.NewReplacer("<", `\u003c`, ">", `\u003e`).Replace(part(localText))
	tab := "<image name=[Image #2]\tpath=\"/Users/bob/c.png\">"
	for _, tc := range []struct {
		name, fields string
		text         string
		count        int
	}{
		{"top-level instructions", `"instructions":` + strconv.Quote(localText) + `,"input":"hi"`, localText, 1},
		{"top-level base instructions", `"instructions":` + strconv.Quote(base) + `,"input":"hi"`, base, 1},
		{"leading base instructions", `"input":[{"type":"message","role":"developer","content":` + part(base) + `},{"role":"user","content":"hi"}]`, base, 1},
		{"only a base message", `"input":{"type":"message","role":"developer","content":` + part(base) + `}`, base, 1},
		{"developer", `"input":[{"type":"message","role":"developer","content":` + part(localText) + `},{"role":"system","content":` + strconv.Quote(localText) + `}]`, localText, 2},
		{"user", `"input":[{"type":"message","role":"user","content":` + part(paths) + `},{"role":"user","content":` + strconv.Quote(paths) + `}]`, paths, 2},
		{"string input", `"input":` + strconv.Quote(paths), paths, 1},
		{"image tag with a tab", `"input":[{"role":"user","content":` + part(tab) + `}]`, tab, 1},
		{"tool outputs", `"input":[{"type":"function_call","call_id":"call_1","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":` + part(localText) + `},` +
			`{"type":"function_call","call_id":"call_2","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"call_2","output":` + escaped + `},` +
			`{"type":"custom_tool_call","call_id":"call_3","name":"c","input":""},{"type":"custom_tool_call_output","call_id":"call_3","content_items":` + part(localText) + `}]`, localText, 3},
	} {
		for _, frame := range []struct {
			name, fields string
			ws           bool
		}{
			{"HTTP", "", false}, {"first frame", "", true}, {"continuation", `,"previous_response_id":"resp_1"`, true}, {"prewarm", `,"generate":false`, true},
		} {
			got := shapeClientTurn(t, nativeProtocol(frame.ws), frame.ws, official, `{"model":"gpt-6.2-astra",`+tc.fields+frame.fields+`}`)
			if n := countText(got.Get("input"), tc.text); n != tc.count {
				t.Errorf("%s (%s): %d of %d texts unchanged: %s", tc.name, frame.name, n, tc.count, got.Get("input").Raw)
			}
		}
	}
}

func TestOfficialEnvironmentContextIsNormalized(t *testing.T) {
	type headers = map[string]string
	official := headers{"x-codex-turn-metadata": `{"request_kind":"turn"}`, "x-codex-window-id": "w", "x-codex-turn-state": "ts"}
	input := `[{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(localText) + `}]}]`
	const continued = `,"previous_response_id":"resp_1"`
	for _, tc := range []struct {
		name, fields string
		ws           bool
		headers      headers
		session      string
	}{
		{name: "turn", headers: official},
		{name: "first WebSocket frame", ws: true, headers: official},
		{name: "WebSocket prewarm", fields: `,"generate":false`, ws: true, headers: official},
		{name: "WebSocket prewarm, metadata in the frame", ws: true,
			fields: `,"generate":false,"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"prewarm\"}","x-codex-window-id":"w"}`},
		{name: "WebSocket continuation", fields: continued, ws: true, headers: official},
		// Shaping gets no turn metadata here: the handshake's is stale by now.
		{name: "WebSocket continuation known by the stale metadata", fields: continued, ws: true,
			headers: headers{"x-codex-turn-metadata": `{"request_kind":"turn"}`}},
		{name: "WebSocket continuation, metadata in the frame", ws: true,
			fields: continued + `,"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\"}","x-codex-window-id":"w"}`},
		{name: "guardian header", headers: headers{"x-codex-guardian": "reviewer"}},
		{name: "guardian subagent", headers: headers{"x-openai-subagent": "guardian"}},
		{name: "guardian metadata", headers: headers{"x-codex-turn-metadata": `{"thread_source":"guardian_review"}`}},
		{name: "memory header", headers: headers{"x-openai-memgen-request": "true"}},
		{name: "memory subagent", fields: `,"client_metadata":{"x-openai-subagent":"memory_consolidation"}`},
		{name: "memory metadata", headers: headers{"x-codex-turn-metadata": `{"request_kind":"memory"}`}},
		{name: "probe", session: "probe-1"},
	} {
		body := `{"model":"gpt-6.2-astra","input":` + input + tc.fields + `}`
		shaped := SanitizeStaleWSInboundHeaders(tc.headers, tc.ws, []byte(body), strings.Contains(tc.fields, continued))
		got := shapeClientTurnWithOptions(t, InspectOptions{EmulateClient: true, ApiKeyID: 3, WebSocket: tc.ws, SessionFingerprint: tc.session}, tc.headers, shaped, body)
		if !environmentNormalized(got) {
			t.Errorf("%s: sent %s", tc.name, got.Get("input").Raw)
		}
	}
}

// Each case has one marker that tells the official client; the environment block and sequential_cutoff both depend on it.
func TestOfficialSenderMarkers(t *testing.T) {
	input := `"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(localText) + `}]}]`
	for key, value := range map[string]string{
		"x-codex-turn-metadata": "{}", "x-codex-guardian": "reviewer", "x-openai-subagent": "review",
		"x-codex-window-id": "w", "x-codex-installation-id": "i", "originator": "codex_cli_rs",
	} {
		for _, inBody := range []bool{false, true} {
			headers, metadata := map[string]string{key: value}, ""
			if inBody {
				headers, metadata = nil, `,"client_metadata":{"`+key+`":"`+value+`"}`
			}
			for _, ws := range []bool{false, true} {
				got := shapeClientTurn(t, nativeProtocol(ws), ws, headers, `{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},`+input+metadata+`}`)
				if !environmentNormalized(got) || !got.Get("stream_options").Exists() {
					t.Errorf("%s (in client_metadata: %v, ws=%v): sent %s", key, inBody, ws, got.Raw)
				}
			}
		}
	}
}

// An official prompt quoted anywhere else is still the caller's own: without official headers or metadata it goes out as
// sent.
func TestCopiedOfficialPromptIsNotOfficial(t *testing.T) {
	const (
		base   = "You are Codex, based on GPT-5.\n"
		update = `{"type":"configuration_update","reasoning":{"effort":"high"}},`
	)
	env := localText[strings.Index(localText, "<environment_context>"):]
	permissions := localText[strings.Index(localText, "<permissions"):]
	message := func(role, text, extra string) string {
		return `{"type":"message","role":"` + role + `","content":[{"type":"input_text","text":` + strconv.Quote(text) + `}]` + extra + `}`
	}
	enc := "gAAAAAB" + codexprim.ShortSHA256Hex("a", 32) + codexprim.ShortSHA256Hex("b", 32) + codexprim.ShortSHA256Hex("c", 32)
	plain := message("user", localText, "")
	for _, tc := range []struct{ name, fields string }{
		{"base prompt quoted inside the instructions", `"instructions":` + strconv.Quote("Act as a reviewer. "+base+localText) + `,"input":[` + plain + `]`},
		{"string input with a base prompt", `"input":` + strconv.Quote(base+localText)},
		{"string input with an environment block", `"input":` + strconv.Quote(env)},
		{"string input with a permissions block", `"input":` + strconv.Quote(permissions)},
		{"base prompt in a developer message", `"input":[` + message("developer", base+localText, "") + `,` + plain + `]`},
		{"base prompt in an only message", `"input":` + message("developer", base+localText, "")},
		{"permissions block", `"input":[` + message("developer", permissions, "") + `,` + plain + `]`},
		{"environment block", `"input":[` + message("user", env, "") + `,` + plain + `]`},
		{"passthrough on a message", `"input":[` + message("user", localText, `,"internal_chat_message_metadata_passthrough":{"turn_id":"0197c520-0000-7000-8000-000000000001"}`) + `]`},
		{"additional_tools", `"input":[{"type":"additional_tools","role":"developer","tools":[]},` + message("developer", base+localText, "") + `,` + plain + `]`},
		{"configuration_update first", `"input":[` + update + message("developer", base+localText, "") + `,` + plain + `]`},
		{"compaction first", `"input":[{"type":"compaction","encrypted_content":"` + enc + `"},` + message("developer", base+localText, "") + `,` + plain + `]`},
		{"encrypted base prompt", `"input":[` + message("developer", base+localText, `,"encrypted_content":"`+enc+`"`) + `]`},
	} {
		for _, model := range []string{"gpt-6.2-astra", "gpt-6-sol"} { // with and without configuration_update support
			for _, ws := range []bool{false, true} {
				body := `{"model":"` + model + `","reasoning":{"summary":"auto"},` + tc.fields + `}`
				got := shapeClientTurn(t, nativeProtocol(ws), ws, nil, body)
				want := 0
				for _, text := range []string{localText, base + localText, "Act as a reviewer. " + base + localText, env, permissions} {
					n := countText(gjson.Parse(body), text)
					want += n
					if sent := countText(got.Get("input"), text); sent != n {
						t.Errorf("%s (%s, ws=%v): %d of %d texts unchanged: %s", tc.name, model, ws, sent, n, got.Get("input").Raw)
					}
				}
				if want == 0 || got.Get("stream_options").Exists() {
					t.Errorf("%s (%s, ws=%v): %d texts, stream_options = %s", tc.name, model, ws, want, got.Get("stream_options").Raw)
				}
			}
		}
	}
}
