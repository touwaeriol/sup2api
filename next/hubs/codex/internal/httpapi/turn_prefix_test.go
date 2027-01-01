package httpapi_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Every turn that carries the whole conversation starts with the same bytes the turn before it ended with, item ids
// included: the upstream can only reuse its cache for an unchanged prefix.
func TestLaterTurnsKeepThePrefix(t *testing.T) {
	const (
		head   = `{"model":"gpt-6.2-astra","stream":true,"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}]`
		system = `{"type":"message","role":"system","content":"Act as a reviewer."}`
	)
	message := func(role, kind, text string) string {
		return `{"type":"message","role":"` + role + `","content":[{"type":"` + kind + `","text":"` + text + `"}]}`
	}
	history := []string{system, message("user", "input_text", "one"), message("assistant", "output_text", "ok"), message("user", "input_text", "two"),
		message("assistant", "output_text", "fine"), message("user", "input_text", "three")}
	turn := func(fields string, items int) string {
		return head + fields + `,"input":[` + strings.Join(history[:items], ",") + `]}`
	}
	frame := func(body string) string { return `{"type":"response.create",` + strings.TrimPrefix(body, "{") }

	env := bootHubTestEnv(t)
	run := wsTurns(t, env)
	_, ak := enableTierWS(t, env)
	sent := make(chan []byte, 1)
	overHTTP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := readUpstreamBody(r)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n")
	})
	env.upstream.responsesOverride.Store(&overHTTP)

	conversations := map[string][]string{}
	for name, fields := range map[string]string{"cache key": `,"prompt_cache_key":"http"`, "no key": ""} {
		for _, items := range []int{2, 4, 6} {
			if _, err := postRaw(t.Context(), t, env, "/v1/responses", ak, turn(fields, items)); err != nil {
				t.Fatal(err)
			}
			conversations["HTTP, "+name] = append(conversations["HTTP, "+name], string(<-sent))
		}
	}
	const wsKey, prewarmKey = `,"prompt_cache_key":"ws"`, `,"prompt_cache_key":"prewarm"`
	conversations["WebSocket"] = run("", nil, frame(turn(wsKey, 2)), frame(turn(wsKey, 4)), frame(turn(wsKey, 6)))
	conversations["WebSocket, prewarm first"] = run("", nil,
		frame(turn(prewarmKey+`,"generate":false`, 2)), frame(turn(prewarmKey, 2)), frame(turn(prewarmKey, 4)), frame(turn(prewarmKey, 6)))[1:]

	for name, turns := range conversations {
		for i := 1; i < len(turns); i++ {
			before, after := gjson.Get(turns[i-1], "input").Array(), gjson.Get(turns[i], "input").Array()
			if len(after) != len(before)+2 {
				t.Fatalf("%s, turn %d: %d items after %d", name, i+1, len(after), len(before))
			}
			for k := range before {
				if before[k].Raw != after[k].Raw {
					t.Errorf("%s, turn %d, item %d:\n was %s\n now %s", name, i+1, k, before[k].Raw, after[k].Raw)
				}
			}
		}
	}
}
