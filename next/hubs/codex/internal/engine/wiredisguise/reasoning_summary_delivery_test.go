package wiredisguise

import (
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func shapeClientTurn(t *testing.T, protocol string, ws bool, headers map[string]string, body string) gjson.Result {
	t.Helper()
	return shapeClientTurnWithOptions(t, InspectOptions{EmulateClient: true, ClientProtocol: protocol, ApiKeyID: 3, WebSocket: ws}, headers, headers, body)
}

// shapeClientTurnWithOptions takes the headers twice: a WebSocket continuation is shaped without some it was inspected with.
func shapeClientTurnWithOptions(t *testing.T, opts InspectOptions, inspected, headers map[string]string, body string) gjson.Result {
	t.Helper()
	nowMs := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	opts.NowMs = nowMs
	env, err := InspectInbound([]byte(body), inspected, opts)
	if err != nil {
		t.Fatal(err)
	}
	ids := DeriveBaseIdentity(7, 3, "", "seatbelt", true, env, nowMs)
	shaped, err := ShapeRequest([]byte(body), env, ids, agent, ShapeOptions{
		InboundHeaders: headers, Auth: HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}, NowMs: nowMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	return gjson.ParseBytes(shaped.Body)
}

func nativeProtocol(ws bool) string {
	if ws {
		return ProtocolResponsesWS
	}
	return ProtocolResponses
}

func TestSequentialCutoffIsNotAddedToAnExplicitSummary(t *testing.T) {
	const (
		added     = `{"reasoning_summary_delivery":"sequential_cutoff"}`
		user      = `"input":"hi"`
		metadata  = `{"request_kind":"turn"}`
		baseInput = `"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are Codex, based on GPT-5."}]},{"type":"message","role":"user","content":"hi"}]`
	)
	type headers = map[string]string
	frames := []struct {
		name, fields string
		ws           bool
	}{
		{"HTTP", "", false},
		{"first frame", `,"type":"response.create"`, true},
		{"continuation frame", `,"type":"response.create","previous_response_id":"resp_1"`, true},
		{"prewarm frame", `,"type":"response.create","generate":false`, true},
	}
	for _, tc := range []struct {
		name, body  string
		headers     headers
		wantSummary string
		want        string // stream_options
	}{
		{"auto", user + `,"reasoning":{"summary":"auto"}`, nil, "auto", ""},
		{"concise", user + `,"reasoning":{"effort":"high","summary":"concise"}`, nil, "concise", ""},
		{"detailed", user + `,"reasoning":{"summary":" Detailed "}`, nil, "detailed", ""},
		{"effort none", user + `,"reasoning":{"effort":"none","summary":"concise"}`, nil, "concise", ""},
		{"turn state header", user + `,"reasoning":{"summary":"auto"}`, headers{"X-Codex-Turn-State": "ts"}, "auto", ""},
		{"turn state in the body", user + `,"reasoning":{"summary":"auto"},"client_metadata":{"x-codex-turn-state":"ts"}`, nil, "auto", ""},
		{"stream_options null", user + `,"reasoning":{"summary":"auto"},"stream_options":null`, nil, "auto", ""},
		{"another client's headers", user + `,"reasoning":{"summary":"auto"}`, headers{"originator": "opencode", "session-id": "s"}, "auto", ""},

		{"no reasoning", user, nil, "auto", added},
		{"no summary", user + `,"reasoning":{"effort":"high"}`, nil, "auto", added},
		{"null summary", user + `,"reasoning":{"effort":"high","summary":null}`, nil, "auto", added},
		{"invalid summary", user + `,"reasoning":{"summary":"verbose"}`, nil, "auto", added},
		{"summary of another type", user + `,"reasoning":{"summary":true}`, nil, "auto", added},
		{"none", user + `,"reasoning":{"summary":"none"}`, nil, "", ""},
		{"own sequential_cutoff", user + `,"reasoning":{"summary":"auto"},"stream_options":{"reasoning_summary_delivery":"sequential_cutoff"}`, nil, "auto", added},
		{"own other stream_options", user + `,"reasoning":{"summary":"auto"},"stream_options":{"include_usage":true}`, nil, "auto", ""},

		{"turn metadata header", user + `,"reasoning":{"summary":"auto"}`, headers{"x-codex-turn-metadata": metadata}, "auto", added},
		{"turn metadata in the body", user + `,"reasoning":{"summary":"auto"},"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"turn\"}"}`, nil, "auto", added},
		{"official originator", user + `,"reasoning":{"summary":"detailed"}`, headers{"originator": "codex_cli_rs"}, "detailed", added},
		{"window id header", user + `,"reasoning":{"summary":"auto"}`, headers{"x-codex-window-id": "w"}, "auto", added},
		{"copied base instructions", baseInput + `,"reasoning":{"summary":"auto"}`, nil, "auto", ""},
	} {
		for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
			for _, tools := range []string{"", `,"tools":[{"type":"web_search"}]`} {
				for _, f := range frames {
					got := shapeClientTurn(t, nativeProtocol(f.ws), f.ws, tc.headers, `{"model":"`+model+`",`+tc.body+tools+f.fields+`}`)
					if got.Get("stream_options").Raw != tc.want || got.Get("reasoning.summary").Str != tc.wantSummary {
						t.Errorf("%s (%s%s, %s): stream_options = %s, reasoning = %s", tc.name, model, tools, f.name, got.Get("stream_options").Raw, got.Get("reasoning").Raw)
					}
				}
			}
		}
	}
}

// Neither what the upstream returned nor an official-looking prompt tells who sends it.
func TestSequentialCutoffIsNotAddedToReplayedHistory(t *testing.T) {
	const (
		user       = `{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}`
		developer  = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"Be brief."}]}`
		assistant  = `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}],"internal_chat_message_metadata_passthrough":{"turn_id":"0197c520-0000-7000-8000-000000000001"}}`
		base       = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"You are Codex, based on GPT-5."}]}`
		perms      = `{"type":"message","role":"developer","content":[{"type":"input_text","text":"<permissions instructions>x</permissions instructions>"}]}`
		envContext = `{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}`
		tools      = `{"type":"additional_tools","role":"developer","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}]}`
		ownMeta    = `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}],"internal_chat_message_metadata_passthrough":{"turn_id":"0197c520-0000-7000-8000-000000000001"}}`
	)
	enc := "gAAAAAB" + codexprim.ShortSHA256Hex("a", 32) + codexprim.ShortSHA256Hex("b", 32) + codexprim.ShortSHA256Hex("c", 32)
	reasoning := `{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"` + enc + `"}`
	compaction := `{"id":"cmp_1","type":"compaction","encrypted_content":"` + enc + `"}`
	for _, tc := range []struct {
		name, input string
		headers     map[string]string
		official    bool
	}{
		{"full history", user + "," + reasoning + "," + assistant + "," + user, nil, false},
		{"full history with the turn state", user + "," + reasoning + "," + assistant + "," + user, map[string]string{"x-codex-turn-state": "ts"}, false},
		{"assistant first", assistant + "," + user, nil, false},
		{"reasoning first", reasoning + "," + assistant + "," + user, nil, false},
		{"encrypted assistant first", `{"type":"message","role":"assistant","content":[],"encrypted_content":"` + enc + `"},` + user, nil, false},
		{"developer, then assistant", developer + "," + assistant + "," + user, nil, false},
		{"compaction first", compaction + "," + user, nil, false},
		{"compaction_summary first", `{"type":"compaction_summary","encrypted_content":"` + enc + `"},` + user, nil, false},
		{"context_compaction first", `{"type":"context_compaction"},` + user, nil, false},
		{"only an assistant message", assistant, nil, false},

		{"base instructions after a compaction", compaction + "," + base + "," + user, nil, false},
		{"permissions after an assistant message", assistant + "," + perms + "," + user, nil, false},
		{"environment context after a compaction", compaction + "," + envContext + "," + user, nil, false},
		{"additional_tools", tools + "," + user, nil, false},
		{"own message with passthrough", ownMeta, nil, false},
		{"turn metadata", assistant + "," + user, map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`}, true},
	} {
		for _, ws := range []bool{false, true} {
			for _, prev := range []string{"", `,"previous_response_id":"resp_1"`} {
				got := shapeClientTurn(t, nativeProtocol(ws), ws, tc.headers,
					`{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},"input":[`+tc.input+`]`+prev+`}`)
				if got.Get("stream_options").Exists() != tc.official {
					t.Errorf("%s (ws=%v%s): stream_options = %s", tc.name, ws, prev, got.Get("stream_options").Raw)
				}
			}
		}
	}
	single := shapeClientTurn(t, ProtocolResponses, false, nil, `{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},"input":`+assistant+`}`)
	if single.Get("stream_options").Exists() {
		t.Errorf("object input: stream_options = %s", single.Get("stream_options").Raw)
	}
}

// Converters write a summary only for clients that asked for thinking. The summary the Hub fills in for the others is not
// the client's, so sequential_cutoff still goes with it.
func TestSequentialCutoffOnConvertedRequests(t *testing.T) {
	for _, protocol := range []string{ProtocolChat, "anthropic.messages", "gemini.generate"} {
		for _, ws := range []bool{false, true} {
			for reasoning, want := range map[string]string{
				`,"reasoning":{"effort":"high","summary":"auto"}`: "",
				`,"reasoning":{"effort":"high"}`:                  `{"reasoning_summary_delivery":"sequential_cutoff"}`,
				"":                                                `{"reasoning_summary_delivery":"sequential_cutoff"}`,
			} {
				got := shapeClientTurn(t, protocol, ws, nil, `{"model":"gpt-6.2-astra","input":"hi"`+reasoning+`}`)
				if got.Get("stream_options").Raw != want || got.Get("reasoning.summary").Str != "auto" {
					t.Errorf("%s (ws=%v%s): stream_options = %s, reasoning = %s", protocol, ws, reasoning, got.Get("stream_options").Raw, got.Get("reasoning").Raw)
				}
			}
		}
	}
}
