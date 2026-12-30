package codex

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// The hub judges the tier from the seed before it dials the upstream, so a value
// it would refuse must not get lost on the way.
func TestWSInitSeedKeepsServiceTier(t *testing.T) {
	seedOf := func(t *testing.T, model, tier string) gjson.Result {
		t.Helper()
		body := `{"type":"response.create","input":"hi"}`
		if tier != "" {
			body = fmt.Sprintf(`{"type":"response.create","input":"hi","service_tier":%s}`, tier)
		}
		raw, err := base64.RawURLEncoding.DecodeString(encodeWSInitHeader([]byte(body), gjson.Parse(body), model))
		if err != nil || len(raw) > maxWSSeedJSONBytes || !gjson.ValidBytes(raw) {
			t.Fatalf("seed of tier %.40s: %d bytes, err %v: %s", tier, len(raw), err, raw)
		}
		return gjson.GetBytes(raw, "service_tier")
	}
	long := strings.Repeat("9", 4000)
	for _, model := range []string{
		"gpt-6-sol",
		strings.Repeat("\"\x01\x02\\", 1024), // only the last-resort seed fits
	} {
		for _, tc := range []struct{ tier, want string }{
			{"", ""},
			{"null", ""},
			{`""`, ""},
			{`" ultrafast "`, `"ultrafast"`},
			{"5", "5"},
			{"false", "false"},
			{"true", "true"},
			{long, "0"},
			{`["fast"]`, "0"},
			{`{"tier":"` + long + `"}`, "0"},
			{`"` + long + `"`, `"` + long[:maxWSShortTokenBytes] + `"`},
		} {
			if got := seedOf(t, model, tc.tier).Raw; got != tc.want {
				t.Errorf("model %.8q, tier %.40s: seed carries %q, want %q", model, tc.tier, got, tc.want)
			}
		}
		if got := seedOf(t, model, `"`+strings.Repeat(`\u0001`, 4000)+`"`); got.Type != gjson.String || got.Str == "" {
			t.Errorf("model %.8q: an escaped tier is lost: %s", model, got.Raw)
		}
	}
}

func TestWSInitSkipsAndStripsAlignedSyntheticContextBlocks(t *testing.T) {
	bigPad := strings.Repeat("x", 1200)
	body := `{
		"type": "response.create",
		"model": "gpt-6.3-astra",
		"input": [
			{"role":"developer","content":"base instructions"},
			{"role":"user","content":"<environment_context>` + bigPad + `</environment_context>"},
			{"role":"user","content":"<permissions instructions>sandbox-mode: workspace-write</permissions instructions>"},
			{"role":"user","content":"<collaboration_mode>plan</collaboration_mode>"},
			{"role":"user","content":"<skill>git</skill>"},
			{"role":"user","content":"<skills_instructions>` + bigPad + `</skills_instructions>"},
			{"role":"user","content":"<plugins_instructions>` + bigPad + `</plugins_instructions>"},
			{"role":"user","content":"<app-context editor=\"cursor\">` + bigPad + `</app-context>"},
			{"role":"user","content":"<apps_instructions>` + bigPad + `</apps_instructions>"},
			{"role":"user","content":"<realtime_conversation mode=\"voice\">active</realtime_conversation>"},
			{"role":"user","content":"<turn_aborted>user hit esc</turn_aborted>"},
			{"role":"user","content":"<time_reminder>2026-12-30</time_reminder>"},
			{"role":"user","content":"<current_time_reminder>20:00Z</current_time_reminder>"},
			{"role":"user","content":"<current_time_unavailable>none</current_time_unavailable>"},
			{"role":"user","content":"<user_shell_command>ls -la</user_shell_command>"},
			{"role":"user","content":"<budget_reminder>80%</budget_reminder>"},
			{"role":"user","content":"<rollout_budget>100</rollout_budget>"},
			{"role":"user","content":"<context_window_reminder>50k</context_window_reminder>"},
			{"role":"user","content":"<context_window>200k</context_window>"},
			{"role":"user","content":"<local-command-caveat>Caveat: local slash command output</local-command-caveat>"},
			{"role":"user","content":"<context_note>auto-injected note</context_note>"},
			{"role":"user","content":"<image name=\"screen.png\">"},
			{"role":"user","content":"<local-command-caveat>inline caveat</local-command-caveat>\n<context_note>inline note</context_note>\nFix the sticky routing bug in gateway"},
			{"role":"assistant","content":[{"type":"output_text","text":"working on it"}]},
			{"role":"user","content":[{"type":"input_text","text":"<skills_instructions>unclosed truncated block ` + bigPad + `"},{"type":"input_text","text":"Run all unit tests"}]}
		]
	}`

	encoded := encodeWSInitHeader([]byte(body), gjson.Parse(body), "gpt-6.3-astra")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) > maxWSSeedJSONBytes || !gjson.ValidBytes(raw) {
		t.Fatalf("ws-init seed invalid or over %dB: len=%d err=%v raw=%s", maxWSSeedJSONBytes, len(raw), err, raw)
	}
	doc := gjson.ParseBytes(raw)
	if got := doc.Get("first_user_sample").Str; got != "Fix the sticky routing bug in gateway" {
		t.Fatalf("first_user_sample = %q, want clean user prompt; full seed=%s", got, raw)
	}
	turns := doc.Get("user_turn_texts").Array()
	if len(turns) != 2 || turns[0].Str != "Fix the sticky routing bug in gateway" || turns[1].Str != "Run all unit tests" {
		t.Fatalf("user_turn_texts = %v, want exact 2 real user prompts; full seed=%s", turns, raw)
	}
}
