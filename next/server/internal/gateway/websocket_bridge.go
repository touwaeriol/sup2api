package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/coder/websocket"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// The HTTP bridge of a Responses WebSocket session (CONVERT-MATRIX §3.5).
// A session whose first turn finds no account type with a WebSocket
// upstream able to take it, but types serving the turn over HTTP, is
// bridged: every response.create is one streaming request of the
// endpoint's protocol, scheduled, converted, failed over, recorded and
// billed exactly as an HTTP request is (dispatch), and every event of its
// answer goes back to the client as one text message.
//
// The route of a bridged turn converts openai.responses_ws to the type's
// protocol: to HTTP Responses by the transport passthrough, which sends the
// turn as it is (hosted tools, encrypted reasoning and all), to any other
// through the IR (convert/responses_ws.go).
//
// HTTP has no connection state, so the session keeps what
// previous_response_id stands for: the full input of the last turn that
// answered and that answer's output items. A turn naming the last response
// of the connection has it spelled out ahead of its own input; any other id
// is answered with a previous_response_not_found error event, the
// connection staying open. Each turn goes to the account the previous one
// was served by while it has room (keeping the upstream's prompt cache),
// and to another when it does not.

// wsMode is how a session serves its turns, decided by its first turn.
type wsMode int8

const (
	wsUndecided wsMode = iota
	wsNative           // on an upstream WebSocket (websocket.go)
	wsBridged          // over HTTP (this file)
)

// wsBridge is the state a bridged session keeps between turns.
type wsBridge struct {
	// history is the input of the last turn that answered followed by its
	// output items, and lastID that answer's id: what a turn naming
	// lastID as its previous_response_id continues.
	history []json.RawMessage
	lastID  string
	// account served the last turn; the next one goes to it first.
	account int64
}

// decideMode chooses how the session serves its turns, for its first turn
// cl: natively when an account of a type with a WebSocket upstream may take
// it, else over HTTP when some type serves the turn that way. A session
// with neither is native, so the turn fails as it always did.
func (s *wsSession) decideMode(ctx context.Context, cl *call) wsMode {
	cl.planRoutes()
	var native, bridged []core.AccountTypeKey
	for _, k := range cl.routeKeys {
		if cl.routes[k].conv != nil {
			bridged = append(bridged, k)
		} else {
			native = append(native, k)
		}
	}
	if len(bridged) == 0 {
		return wsNative
	}
	if len(native) > 0 {
		refs, err := s.g.d.Accounts.Candidates(ctx, cl.principal.Group.ID, native)
		if err != nil {
			return wsNative
		}
		for i := range refs {
			if cl.candidateEligible(&refs[i]) {
				return wsNative
			}
		}
	}
	return wsBridged
}

// bridgeRun is a bridged turn in progress: cancel cuts it as a client
// leaving would, done is closed once it is recorded.
type bridgeRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	// answered is set before the turn's last event goes to the client: a
	// message coming after it is the next turn, not one during this one.
	answered atomic.Bool
}

// startBridging runs the bridged turn cl on a goroutine of its own, under
// the client's presence (s.bridging).
func (s *wsSession) startBridging(cl *call) {
	ctx, cancel := context.WithCancel(s.present)
	r := &bridgeRun{cancel: cancel, done: make(chan struct{})}
	s.bridging = r
	go func() {
		defer close(r.done)
		defer cancel()
		s.bridgeTurn(ctx, r, cl)
	}()
}

// stopBridging cuts the bridged turn in progress, if any, and waits for it
// to be recorded.
func (s *wsSession) stopBridging() {
	if r := s.bridging; r != nil {
		r.cancel()
		<-r.done
		s.bridging = nil
	}
}

// bridgedRoute reports a route serving a turn over HTTP.
func bridgedRoute(rt *typeRoute) bool { return rt.conv != nil }

// bridgeTurn serves one turn of a bridged session, from the message to the
// record, before the session reads the next message. cl is the turn's call,
// its model checked.
func (s *wsSession) bridgeTurn(ctx context.Context, r *bridgeRun, cl *call) {
	w := newWSEventWriter(s, ctx, r)
	gc := cl.c.Copy()
	gc.Writer = w
	cl.c = gc
	body, items, generate, e := s.bridge.compose(cl.body, cl.bodyLimit())
	if e != nil {
		cl.fail(e)
		w.finish()
		cl.submit()
		return
	}
	if !generate {
		// A warm-up turn is answered here, never sent upstream, and costs
		// nothing; its id is one the next turn may continue.
		id := s.warmUp(ctx, r, cl.model)
		if id != "" {
			s.bridge.history, s.bridge.lastID = items, id
		}
		return
	}
	cl.setBody(body)
	// The turn runs as an HTTP request does from its key's caps on
	// (serveRequest), on the routes serving it over HTTP, first on the
	// account of the previous turn.
	cl.keepRoute, cl.preferAccount = bridgedRoute, s.bridge.account
	cl.serveRequest(ctx)
	w.finish()
	if w.cut {
		// The client was told 502; a turn read as served is not one. One
		// already failed (unreported: no usage came) keeps its error type.
		cl.rec.StatusCode = http.StatusBadGateway
		if cl.rec.Success {
			cl.rec.Success, cl.rec.ErrorType = false, errTypeUpstream
		}
		cl.rec.ErrorMessage = "upstream stream ended unexpectedly"
	}
	cl.submit()
	if cl.rec.AccountID != nil && cl.rec.Success {
		s.bridge.account = *cl.rec.AccountID
	}
	if done := w.completed; done.Exists() {
		s.bridge.history = append(items, outputItems(done.Get("output"))...)
		s.bridge.lastID = done.Get("id").String()
	}
}

// compose makes the HTTP request of a turn: the message without its frame
// members (convert.WSFrameMembers), its previous_response_id spelled out as
// the input it stands for, streaming. items are the turn's whole input, for
// the history. generate is false for a warm-up turn, which needs no input.
func (b *wsBridge) compose(msg []byte, limit int64) (body []byte, items []json.RawMessage, generate bool, e *gwError) {
	generate = gjson.GetBytes(msg, "generate").Type != gjson.False
	body = convert.StripWSFrame(msg)
	input := gjson.GetBytes(body, "input")
	switch {
	case !input.Exists() || input.Type == gjson.Null:
	case input.Type == gjson.String:
		items = []json.RawMessage{userItem(input.String())}
	case input.IsArray():
		for _, it := range input.Array() {
			items = append(items, json.RawMessage(it.Raw))
		}
	default:
		return nil, nil, false, &gwError{Status: http.StatusBadRequest, Code: core.ErrInvalidArgument.Code, Type: "invalid_request_error",
			Message: "input must be a string or an array of items"}
	}
	if prev := gjson.GetBytes(body, "previous_response_id"); prev.Exists() && prev.Type != gjson.Null {
		if b.lastID == "" || prev.String() != b.lastID {
			return nil, nil, false, &gwError{Status: http.StatusBadRequest, Code: "previous_response_not_found", Type: "invalid_request_error",
				RecordType: errTypeInvalidRequest,
				Message:    "Previous response with id " + strconvQuote(prev.String()) + " not found: a connection continues only its own last response."}
		}
		items = append(append([]json.RawMessage(nil), b.history...), items...)
		var err error
		if body, err = sjson.DeleteBytes(body, "previous_response_id"); err == nil {
			body, err = sjson.SetRawBytes(body, "input", joinItems(items))
		}
		if err != nil {
			return nil, nil, false, fromCore(core.ErrInternal.WithCause(err), errTypeInternal)
		}
	}
	if !generate {
		return body, items, false, nil
	}
	body, _ = sjson.SetBytes(body, "stream", true)
	if limit > 0 && int64(len(body)) > limit {
		return nil, nil, false, &gwError{Status: http.StatusRequestEntityTooLarge, Code: "request_too_large", Type: "invalid_request_error",
			RecordType: errTypeInvalidRequest,
			Message:    "the conversation of this connection grew beyond the request size limit; start a new one without previous_response_id"}
	}
	return body, items, true, nil
}

// userItem is a string input as the user message item it stands for.
func userItem(text string) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": text}}})
	return raw
}

func joinItems(items []json.RawMessage) []byte {
	if len(items) == 0 {
		return []byte("[]")
	}
	out := []byte{'['}
	for i, it := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, it...)
	}
	return append(out, ']')
}

// outputItems are the output items of an answer as the next turn's input
// carries them: without their ids, which name items an upstream that
// stores nothing does not know (encrypted reasoning, function call ids and
// the rest of each item stay).
func outputItems(output gjson.Result) []json.RawMessage {
	var out []json.RawMessage
	for _, it := range output.Array() {
		raw := []byte(it.Raw)
		if it.Get("id").Exists() {
			if stripped, err := sjson.DeleteBytes(raw, "id"); err == nil {
				raw = stripped
			}
		}
		out = append(out, json.RawMessage(raw))
	}
	return out
}

// warmUp answers a warm-up turn (generate: false) with a response that has
// no output, and returns its id; "" when the client could not be written.
func (s *wsSession) warmUp(ctx context.Context, r *bridgeRun, model string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	id := "resp_" + hex.EncodeToString(b[:])
	resp := map[string]any{"id": id, "object": "response", "created_at": s.g.now().Unix(), "model": model,
		"status": "in_progress", "output": []any{}, "usage": nil}
	for i, typ := range []string{"response.created", "response.completed"} {
		if typ == "response.completed" {
			resp["status"] = "completed"
			r.answered.Store(true)
		}
		msg, _ := json.Marshal(map[string]any{"type": typ, "sequence_number": i, "response": resp})
		if s.write(ctx, websocket.MessageText, msg) != nil {
			return ""
		}
	}
	return id
}

// wsEventWriter is the response writer of a bridged turn: the data of each
// server-sent event of a streaming answer goes to the client as one text
// message, an error answer as an error event (finish). It keeps the
// response of the answer's response.completed or response.incomplete event,
// for the session's history.
type wsEventWriter struct {
	s      *wsSession
	ctx    context.Context
	run    *bridgeRun
	header http.Header
	status int
	size   int
	// pending is the part of the stream after its last complete event; body
	// an answer that is not a stream (an error).
	pending, body []byte
	stream        bool
	failed        error
	completed     gjson.Result
	// ended: an event ending the turn (terminalEvents) was sent; cut: the
	// stream ended without one, and finish ended the turn with an error.
	ended, cut bool
}

func newWSEventWriter(s *wsSession, ctx context.Context, run *bridgeRun) *wsEventWriter {
	return &wsEventWriter{s: s, ctx: ctx, run: run, header: http.Header{}}
}

func (w *wsEventWriter) Header() http.Header { return w.header }

func (w *wsEventWriter) WriteHeader(code int) {
	if w.status == 0 && code > 0 {
		w.status = code
	}
}

func (w *wsEventWriter) WriteHeaderNow() { w.WriteHeader(http.StatusOK) }

func (w *wsEventWriter) Status() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *wsEventWriter) Size() int     { return w.size }
func (w *wsEventWriter) Written() bool { return w.status != 0 }

func (w *wsEventWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *wsEventWriter) Write(p []byte) (int, error) {
	w.WriteHeaderNow()
	if w.failed != nil {
		return 0, w.failed
	}
	w.size += len(p)
	if w.status >= 300 || !strings.HasPrefix(strings.ToLower(w.header.Get("Content-Type")), "text/event-stream") {
		w.body = append(w.body, p...)
		return len(p), nil
	}
	w.stream = true
	w.pending = append(w.pending, p...)
	for {
		end, next := eventEnd(w.pending)
		if end < 0 {
			break
		}
		if err := w.event(w.pending[:end]); err != nil {
			w.failed = err
			return 0, err
		}
		w.pending = w.pending[next:]
	}
	return len(p), nil
}

// eventEnd finds the blank line ending the first event of b: the end of
// the event and where the next one starts, -1 when b holds no whole event.
func eventEnd(b []byte) (end, next int) {
	for i := 0; i < len(b); i++ {
		if b[i] != '\n' {
			continue
		}
		j := i + 1
		if j < len(b) && b[j] == '\r' {
			j++
		}
		if j < len(b) && b[j] == '\n' {
			return i, j + 1
		}
	}
	return -1, 0
}

// event sends the data of one server-sent event as a message.
func (w *wsEventWriter) event(ev []byte) error {
	var data []byte
	for _, line := range bytes.Split(ev, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		v, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}
		v = bytes.TrimPrefix(v, []byte(" "))
		if data != nil {
			data = append(data, '\n')
		}
		data = append(data, v...)
	}
	if len(bytes.TrimSpace(data)) == 0 || string(bytes.TrimSpace(data)) == "[DONE]" {
		return nil
	}
	typ := gjson.GetBytes(data, "type").String()
	switch typ {
	case "response.completed", "response.incomplete":
		w.completed = gjson.GetBytes(data, "response")
	}
	if terminalEvents[typ] {
		w.ended = true
		w.run.answered.Store(true)
	}
	return w.s.write(w.ctx, websocket.MessageText, data)
}

// finish sends what is left once the turn's answer is complete: an answer
// that was not a stream as an error event (a JSON answer that is not one is
// sent as it is), a stream's last event when it did not end with a blank
// line. A stream that ended without an event ending the turn (an upstream
// cut off, gone silent or closed early on the passthrough, which writes no
// error event of its own) is ended with an error event, so the client is
// never left waiting: cut reports it.
func (w *wsEventWriter) finish() {
	if w.failed != nil {
		return
	}
	// Whatever finish sends is the turn's last message.
	w.run.answered.Store(true)
	if w.stream {
		if len(bytes.TrimSpace(w.pending)) > 0 {
			_ = w.event(w.pending)
		}
		if !w.ended && w.ctx.Err() == nil {
			w.cut = true
			w.s.sendError(w.ctx, &gwError{Status: http.StatusBadGateway, Code: codeUpstreamError, Type: "server_error",
				Message: "upstream stream ended unexpectedly"})
		}
		return
	}
	if w.status == 0 || len(w.body) == 0 && w.status < 300 {
		return
	}
	if w.status < 300 {
		_ = w.s.write(w.ctx, websocket.MessageText, w.body)
		return
	}
	e := &gwError{Status: w.status}
	if errObj := gjson.GetBytes(w.body, "error"); errObj.IsObject() {
		e.Type, e.Code, e.Message = errObj.Get("type").String(), errObj.Get("code").String(), errObj.Get("message").String()
	} else if msg := gjson.GetBytes(w.body, "error"); msg.Type == gjson.String {
		e.Message = msg.String()
	}
	w.s.sendError(w.ctx, e)
}

func (w *wsEventWriter) Flush() {}

func (w *wsEventWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, errors.New("gateway: a WebSocket turn cannot be hijacked")
}

//nolint:staticcheck // gin.ResponseWriter still names http.CloseNotifier.
func (w *wsEventWriter) CloseNotify() <-chan bool { return make(chan bool) }

func (w *wsEventWriter) Pusher() http.Pusher { return nil }

// preferredAccount is the account of cands the previous turn of a bridged
// session was served by, acquired, when it may take this turn too: not
// excluded, routed and usable, under its rate limits, available (confirmPick).
// nil sends the turn to the scheduler.
func (c *call) preferredAccount(ctx context.Context, cands []core.AccountRef, excluded, exhausted map[int64]bool) (*core.AccountRef, func()) {
	if c.preferAccount == 0 || excluded[c.preferAccount] {
		return nil, nil
	}
	for i := range cands {
		ref := &cands[i]
		if ref.ID != c.preferAccount {
			continue
		}
		if !c.routed(ref) || !c.usable(ctx, ref) {
			return nil, nil
		}
		if exhausted[ref.ID] && c.stillExhausted(ctx, ref) {
			return nil, nil
		}
		if release, v := c.acquireAccount(ctx, ref); v == core.AdmissionGranted && c.confirmPick(ctx, ref, release, excluded) {
			return ref, release
		}
		return nil, nil
	}
	return nil, nil
}
