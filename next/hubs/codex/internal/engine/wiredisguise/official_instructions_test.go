package wiredisguise

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// officialOpenings are the first lines of the official base prompts.
var officialOpenings = []string{
	"You are GPT-5.1 running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
	"You are GPT-5.2 running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
	"You are a coding agent running in the Codex CLI, a terminal-based coding assistant. Codex CLI is an open source project led by OpenAI.",
	"You are Codex, based on GPT-5. You are running as a coding agent in the Codex CLI on a user's computer.",
	"You are Codex, a coding agent based on GPT-5. You and the user share the same workspace",
	"You are Codex, a coding agent based on GPT-5. You and the user share one workspace",
	"You are Codex, an agent based on GPT-5. You and the user share one workspace",
	"You are Codex, an agent based on GPT-6. You and the user share one workspace",
	"You are Codex, an agent based on GPT-6. You and the user share a workspace",
}

func userInput(text string) string {
	return `{"type":"message","role":"user","content":[{"type":"input_text","text":` + strconv.Quote(text) + `}]}`
}

func TestEveryOfficialOpeningIsOfficial(t *testing.T) {
	for _, opening := range officialOpenings {
		for _, lead := range []string{"", "\n  "} {
			base := lead + opening + "\n" + localText
			for _, ws := range []bool{false, true} {
				for _, input := range []string{`[` + userInput(localText) + `]`, userInput(localText), strconv.Quote(localText)} {
					got := shapeClientTurn(t, nativeProtocol(ws), ws, nil,
						`{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},"instructions":`+strconv.Quote(base)+`,"input":`+input+`}`)
					if !environmentNormalized(got) || countText(got.Get("input"), base) != 1 ||
						got.Get("stream_options").Raw != `{"reasoning_summary_delivery":"sequential_cutoff"}` {
						t.Errorf("%.60q (ws=%v): sent %s", base, ws, got.Raw)
					}
				}
			}
		}
	}
}

func TestSimilarOpeningsAreNotOfficial(t *testing.T) {
	bodies := map[string]string{}
	for _, instructions := range []string{
		"You are GPT-5.1, a helpful assistant",
		"You are GPT-5.1 running in my editor, a terminal-based coding assistant.",
		"You are GPT-5.3 running in the Codex CLI, a terminal-based coding assistant.",
		"You are GPT-5.2",
		"You are Codexter, a coding agent.",
		"You are a coding agent running in the Acme CLI.",
		"you are gpt-5.1 running in the codex cli, a terminal-based coding assistant.",
		"Act as a reviewer. " + officialOpenings[0],
	} {
		bodies[instructions] = `"instructions":` + strconv.Quote(instructions) + `,"input":[` + userInput(localText) + `]`
	}
	for _, opening := range officialOpenings { // official, but not at the top level
		developer := strings.Replace(userInput(opening), `"user"`, `"developer"`, 1)
		bodies["input: "+opening] = `"input":[` + developer + `,` + userInput(localText) + `]`
	}
	for name, fields := range bodies {
		for _, ws := range []bool{false, true} {
			got := shapeClientTurn(t, nativeProtocol(ws), ws, nil, `{"model":"gpt-6.2-astra","reasoning":{"summary":"auto"},`+fields+`}`)
			if countText(got.Get("input"), localText) != 1 || got.Get("stream_options").Exists() {
				t.Errorf("%q (ws=%v): sent %s", name, ws, got.Raw)
			}
		}
	}
}

// derivedValue matches the ids and times derived from the text or drawn at random.
var derivedValue = regexp.MustCompile(`\b[0-9]{10}(\.[0-9]+)?\b|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// At the top level an official prompt is laid out like any other. In a third party's developer message it is no base
// instructions: the message stays what it is.
func TestOfficialOpeningsKeepTheirLayout(t *testing.T) {
	const custom = "Act as a reviewer."
	const before = `"role":"developer","content":[{"type":"input_text","text":TEXT}],"internal_chat_message_metadata_passthrough":{`
	const base = before + `"content_item_kinds":["model.base_instructions"]`
	for _, model := range []string{"gpt-6.2-astra", "gpt-5.4"} {
		for _, ws := range []bool{false, true} {
			layout := func(text, fields string) string {
				got := shapeClientTurn(t, nativeProtocol(ws), ws, nil,
					`{"model":"`+model+`","tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],`+fields+`}`)
				return strings.ReplaceAll(derivedValue.ReplaceAllString(got.Raw, "DERIVED"), string(marshalJSONNoEscape(text)), "TEXT")
			}
			topLevel := func(text string) string {
				return layout(text, `"instructions":`+strconv.Quote(text)+`,`+inputOf(userInput("hi")))
			}
			developer := func(text string) string {
				return layout(text, inputOf(textMessage("developer", text), userInput("hi")))
			}
			wantTop, wantDeveloper := topLevel(custom), developer(custom)
			if !strings.Contains(wantTop, base) || !strings.Contains(wantDeveloper, before) || strings.Contains(wantDeveloper, base) {
				t.Errorf("%s (ws=%v): custom instructions sent as\n%s\n%s", model, ws, wantTop, wantDeveloper)
			}
			for _, opening := range officialOpenings {
				if got := topLevel(opening); got != wantTop {
					t.Errorf("%s (ws=%v) %.60q at the top level:\n got %s\nwant %s", model, ws, opening, got, wantTop)
				}
				if got := developer(opening); got != wantDeveloper {
					t.Errorf("%s (ws=%v) %.60q in a developer message:\n got %s\nwant %s", model, ws, opening, got, wantDeveloper)
				}
			}
		}
	}
}

// An official client may send its base instructions as the first message. They go out with the id official clients give
// them, whether or not the message says what it is.
func TestOfficialLeadingBaseInstructions(t *testing.T) {
	const claim = `"internal_chat_message_metadata_passthrough":{"content_item_kinds":["model.base_instructions"]}`
	const tools = `{"type":"additional_tools","role":"developer","tools":[]}`
	official := map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`}
	for _, opening := range officialOpenings {
		text := opening + "\n" + localText
		plain := textMessage("developer", text)
		for name, message := range map[string]string{"plain": plain, "claimed": strings.TrimSuffix(plain, "}") + "," + claim + "}"} {
			for _, model := range []string{"gpt-6.2-astra", "gpt-5.4"} {
				for _, ws := range []bool{false, true} {
					for at, lead := range [][]string{nil, {tools}} { // at is where the message stands
						got := shapeClientTurn(t, nativeProtocol(ws), ws, official, `{"model":"`+model+`",`+inputOf(append(lead, message, userInput("hi"))...)+`}`)
						id, wantID := got.Get("input").Array()[at].Get("id").Str, "msg_"+ThreadContentUUIDv5(got.Get("client_metadata.thread_id").Str, []byte(text))
						want := []string{"additional_tools", `developer ["model.base_instructions"] ` + text, "user hi"}[1-at:]
						if sent := outline(got.Get("input")); !slices.Equal(sent, want) || id != wantID {
							t.Errorf("%s (%s, ws=%v, tools first: %v) %.60q: id %q, want %q; sent %q", name, model, ws, at == 1, opening, id, wantID, sent)
						}
					}
				}
			}
		}
	}
}

// Apart from that, messages of official clients keep their place and kind: no system prompt is taken out of input.
func TestOfficialLayout(t *testing.T) {
	const (
		custom    = "Act as a reviewer."
		base      = `developer ["model.base_instructions"] ` + custom
		developer = `developer ["generic.developer_instructions"] ` + custom
		claim     = `"internal_chat_message_metadata_passthrough":{"content_item_kinds":["model.base_instructions"]}`
		tools     = `{"type":"additional_tools","role":"developer","tools":[]}`
	)
	s, u, a := textMessage("system", custom), userInput("hi"), textMessage("assistant", "ok")
	claimed := strings.TrimSuffix(textMessage("developer", custom), "}") + "," + claim + "}"
	for _, sender := range []struct {
		name, metadata string
		headers        map[string]string
	}{
		{name: "turn metadata", headers: map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`}},
		{name: "compaction metadata", metadata: `,"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"compaction\"}"}`},
		{name: "memory metadata", headers: map[string]string{"x-codex-turn-metadata": `{"request_kind":"memory"}`}},
		{name: "prewarm metadata", headers: map[string]string{"x-codex-turn-metadata": `{"request_kind":"prewarm"}`}},
		{name: "thread title metadata", headers: map[string]string{"x-codex-turn-metadata": `{"request_kind":"thread_title"}`}},
		{name: "metadata of an unknown kind", headers: map[string]string{"x-codex-turn-metadata": `{"request_kind":"new-kind"}`}},
		{name: "originator", headers: map[string]string{"originator": "codex_exec"}},
		{name: "window", headers: map[string]string{"x-codex-window-id": "w"}},
		{name: "guardian", headers: map[string]string{"x-codex-guardian": "reviewer"}},
		{name: "memory", headers: map[string]string{"x-openai-memgen-request": "true"}},
	} {
		for _, tc := range []struct {
			fields string
			want   []string
		}{
			{inputOf(s, u, a, u), []string{developer, "user hi", "assistant ok", "user hi"}},
			{inputOf(claimed, u), []string{base, "user hi"}},
			{inputOf(tools, claimed, u), []string{"additional_tools", base, "user hi"}},
			{inputOf(tools, s, u), []string{"additional_tools", developer, "user hi"}},
			{inputOf(u, claimed), []string{"user hi", developer}},
			{`"instructions":"` + custom + `",` + inputOf(tools, s, u), []string{"additional_tools", base, developer, "user hi"}},
		} {
			for _, frame := range []string{"", `,"previous_response_id":"resp_1"`, `,"generate":false`} {
				for _, ws := range []bool{false, true} {
					got := shapeClientTurn(t, nativeProtocol(ws), ws, sender.headers, `{"model":"gpt-6.2-astra",`+tc.fields+frame+sender.metadata+`}`)
					if sent := outline(got.Get("input")); !slices.Equal(sent, tc.want) {
						t.Errorf("%s (ws=%v) %s%s: sent %q, want %q", sender.name, ws, tc.fields, frame, sent, tc.want)
					}
				}
			}
		}
	}
}
