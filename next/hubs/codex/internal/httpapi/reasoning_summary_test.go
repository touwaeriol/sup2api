package httpapi_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// A third-party caller that asks for a reasoning summary gets it: no stream_options goes out on any turn, and the
// summary comes back exactly as the upstream sent it.
func TestReasoningSummaryReachesTheCaller(t *testing.T) {
	const (
		part = `{"type":"response.reasoning_summary_part.added","item_id":"rs_1","summary_index":0,"part":{"type":"summary_text","text":""}}`
		text = `{"type":"response.reasoning_summary_text.delta", "item_id":"rs_1","delta":"**\u4f60好** <b> …"}`
		item = `{"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"**\u4f60好** <b> …"}]}}`
		done = `{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`

		fields = `"model":"gpt-6.2-astra","stream":true,"reasoning":{"effort":"high","summary":"detailed"}`
		input  = `,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"think"}]}]`
	)
	events := []string{part, text, item, done}
	var stream string
	for _, event := range events {
		stream += "event: " + gjson.Get(event, "type").Str + "\ndata: " + event + "\n\n"
	}
	env := bootHubTestEnv(t)
	_, ak := enableTierWS(t, env)
	allowWSConnections(t, env, 16)
	sent := make(chan []byte, 1)
	checkSent := func(name string) {
		t.Helper()
		raw := <-sent
		if gjson.GetBytes(raw, "stream_options").Exists() || gjson.GetBytes(raw, "reasoning.summary").Str != "detailed" {
			t.Errorf("%s: upstream got %s", name, raw)
		}
	}

	overHTTP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := readUpstreamBody(r)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	})
	env.upstream.responsesOverride.Store(&overHTTP)
	got, err := postRaw(t.Context(), t, env, "/v1/responses", ak, `{`+fields+input+`}`)
	if err != nil || got != stream {
		t.Errorf("stream = %q, %v; want %q", got, err, stream)
	}
	checkSent("HTTP")

	// The protocol the client spoke, which the plugin names, makes no difference; asking for a summary does.
	for _, protocol := range []string{"openai.responses", "openai.chat", "anthropic.messages", "gemini.generate"} {
		for body, asked := range map[string]bool{
			`{` + fields + input + `}`: true,
			`{"model":"gpt-6.2-astra","stream":true,"reasoning":{"effort":"high"}` + input + `}`: false,
			`{"model":"gpt-6.2-astra","stream":true` + input + `}`:                               false,
		} {
			status, _, raw := env.doJSON(t, http.MethodPost, "/v1/responses", ak, map[string]string{"X-Codex-Hub-Client-Protocol": protocol}, body)
			if status != http.StatusOK {
				t.Fatalf("%s: %d %s", protocol, status, raw)
			}
			if got := <-sent; gjson.GetBytes(got, "stream_options").Exists() == asked || gjson.GetBytes(got, "reasoning.summary").Str == "" {
				t.Errorf("%s (summary asked for: %v): upstream got %s", protocol, asked, got)
			}
		}
	}

	overWS := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Codex-Turn-State", "ts-of-the-handshake")
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, frame, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			sent <- frame
			for _, event := range events {
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(event))
			}
		}
	})
	env.upstream.wsOverride.Store(&overWS)
	first := `{"type":"response.create",` + fields + input + `}`
	toolOutput := `,"previous_response_id":"resp_1","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`
	for _, conn := range []struct {
		name, seed string
		frames     []string
	}{
		{"handshake without a turn", "", []string{first, `{"type":"response.create",` + fields + `,"previous_response_id":"resp_1"` + input + `}`}},
		{"handshake for the first turn", first, []string{first, `{"type":"response.create",` + fields + toolOutput}},
		{"prewarm first", first, []string{`{"type":"response.create","generate":false,` + fields + input + `}`, first}},
	} {
		c := dialTierWS(t, env, ak, conn.seed)
		for _, frame := range conn.frames {
			c.send(frame)
			for _, want := range events {
				if raw := c.until(gjson.Get(want, "type").Str); string(raw) != want {
					t.Errorf("%s: frame = %s, want %s", conn.name, raw, want)
				}
			}
			checkSent(conn.name)
		}
		_ = c.conn.Close(websocket.StatusNormalClosure, "")
	}
}
