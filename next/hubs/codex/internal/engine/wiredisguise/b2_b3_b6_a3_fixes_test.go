package wiredisguise

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func TestB2OutputSchemaPreservationAndDefaultNonStrict(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	macAgent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "tok", ChatGPTAccountID: "acct-guard"}

	// 1. Official codex-rs Guardian unscored output_schema (strict: false, required: ["outcome"]).
	guardianBody := []byte(`{
		"model": "codex-auto-review",
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "review action"}]}],
		"text": {
			"format": {
				"type": "json_schema",
				"strict": false,
				"name": "codex_output_schema",
				"schema": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"risk_level": {"type": "string", "enum": ["low", "medium", "high", "critical"]},
						"user_authorization": {"type": "string", "enum": ["unknown", "low", "medium", "high"]},
						"outcome": {"type": "string", "enum": ["allow", "deny"]},
						"rationale": {"type": "string"}
					},
					"required": ["outcome"]
				}
			}
		}
	}`)
	_, shapedGuard, guardInfo := shapeTestHTTP(
		t, 70, 1, "", macAgent, auth,
		map[string]string{"x-openai-subagent": "guardian"},
		guardianBody, nowMs,
	)
	if !guardInfo.IsGuardian {
		t.Fatalf("expected IsGuardian=true")
	}
	gGuard := gjson.ParseBytes(shapedGuard)
	if gGuard.Get("text.format.type").Str != "json_schema" ||
		gGuard.Get("text.format.name").Str != "codex_output_schema" ||
		gGuard.Get("text.format.strict").Type != gjson.False ||
		gGuard.Get("text.format.schema.required").Raw != `["outcome"]` ||
		!gGuard.Get("text.format.schema.properties.risk_level").IsObject() {
		t.Fatalf("Guardian non-strict codex_output_schema corrupted: %s", gGuard.Get("text").Raw)
	}

	// 2. Official codex-rs Guardian SCORED_SCHEMA + untyped string/integer enums + rich JSON Schema keywords.
	scoredBody := []byte(`{
		"model": "codex-auto-review",
		"input": "review scored",
		"text": {
			"format": {
				"type": "json_schema",
				"strict": false,
				"name": "codex_output_schema",
				"schema": {
					"$schema": "https://json-schema.org/draft/2020-12/schema",
					"type": "object",
					"additionalProperties": false,
					"unevaluatedProperties": false,
					"properties": {
						"risk_level": {"enum": ["low", "medium", "high", "critical"]},
						"severity_code": {"enum": [1, 2]},
						"user_authorization": {"enum": ["unknown", "low", "medium", "high"]},
						"p_deny": {"type": "integer", "minimum": 0, "maximum": 100},
						"rationale": {"type": "string", "pattern": "\\S", "minLength": 1, "maxLength": 500, "format": "uri-reference"},
						"nested_untyped_obj": {"properties": {"flag": {"type": "boolean"}}},
						"bare_obj": {"type": "object"},
						"union_field": {"anyOf": [{"$ref": "#/$defs/item"}, {"type": "null"}], "oneOf": [{"type": "string"}], "allOf": [{"minLength": 1}]}
					},
					"$defs": {
						"item": {"$schema": "http://json-schema.org/draft-07/schema#", "properties": {"id": {"type": "string"}}}
					},
					"required": ["p_deny"],
					"dependentRequired": {
						"risk_level": ["user_authorization"],
						"user_authorization": ["risk_level"]
					}
				}
			}
		}
	}`)
	_, shapedScored, _ := shapeTestHTTP(
		t, 70, 1, "", macAgent, auth,
		map[string]string{"x-openai-subagent": "guardian"},
		scoredBody, nowMs,
	)
	gScored := gjson.ParseBytes(shapedScored)
	sc := gScored.Get("text.format.schema")
	if gScored.Get("text.format.strict").Type != gjson.False ||
		sc.Get("$schema").Exists() ||
		sc.Get("$defs.item.$schema").Exists() ||
		sc.Get("$defs.item.type").Str != "object" ||
		sc.Get("properties.nested_untyped_obj.type").Str != "object" ||
		!sc.Get("properties.bare_obj.properties").IsObject() ||
		sc.Get("unevaluatedProperties").Type != gjson.False ||
		!sc.Get("properties.p_deny.minimum").Exists() ||
		sc.Get("properties.p_deny.minimum").Int() != 0 ||
		sc.Get("properties.p_deny.maximum").Int() != 100 ||
		sc.Get("properties.rationale.pattern").Str != `\S` ||
		sc.Get("properties.rationale.minLength").Int() != 1 ||
		sc.Get("properties.rationale.maxLength").Int() != 500 ||
		sc.Get("properties.rationale.format").Str != "uri-reference" ||
		sc.Get("dependentRequired.risk_level.0").Str != "user_authorization" ||
		sc.Get("properties.risk_level.type").Exists() ||
		sc.Get("properties.severity_code.type").Exists() ||
		sc.Get("properties.severity_code.enum.0").Int() != 1 ||
		sc.Get("properties.severity_code.enum.1").Int() != 2 ||
		sc.Get("properties.union_field.anyOf.0.$ref").Str != "#/$defs/item" ||
		sc.Get("properties.union_field.oneOf.0.type").Str != "string" ||
		sc.Get("properties.union_field.allOf.0.minLength").Int() != 1 {
		t.Fatalf("output schema keywords stripped or mutated: %s", gScored.Get("text").Raw)
	}

	// 3. Explicit strict: true -> true; omitted strict -> false (both text.format and response_format).
	strictTrueReq := []byte(`{
		"model": "gpt-6.3-astra",
		"input": "generate title",
		"text": {
			"format": {
				"type": "json_schema",
				"strict": true,
				"name": "custom_name",
				"schema": {"type": "object", "properties": {"title": {"type": "string"}}, "required": ["title"], "additionalProperties": false}
			}
		}
	}`)
	_, shTrue, _ := shapeTestHTTP(t, 70, 1, "", macAgent, auth, nil, strictTrueReq, nowMs)
	if gjson.GetBytes(shTrue, "text.format.strict").Type != gjson.True {
		t.Fatalf("explicit strict: true must remain true, got %s", gjson.GetBytes(shTrue, "text").Raw)
	}

	for _, omittedReq := range [][]byte{
		[]byte(`{"model":"gpt-6.3-astra","input":"hi","text":{"format":{"type":"json_schema","name":"opt","schema":{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"]}}}}`),
		[]byte(`{"model":"gpt-6.3-astra","input":"hi","response_format":{"type":"json_schema","json_schema":{"name":"opt","schema":{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"required":["a"]}}}}`),
	} {
		_, shOmit, _ := shapeTestHTTP(t, 70, 1, "", macAgent, auth, nil, omittedReq, nowMs)
		if gjson.GetBytes(shOmit, "text.format.strict").Type != gjson.False {
			t.Fatalf("omitted strict must default to false, got %s", gjson.GetBytes(shOmit, "text").Raw)
		}
	}
}

func TestB6ExplicitHostedWebSearchSkipsAutoRLite(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "tok", ChatGPTAccountID: "acct-ws"}

	for _, tc := range []struct {
		name      string
		toolsJSON string
		wantCount int64
	}{
		{
			name:      "bare_web_search",
			toolsJSON: `[{"type":"web_search","external_web_access":true}]`,
			wantCount: 1,
		},
		{
			name:      "web_search_preview",
			toolsJSON: `[{"type":"web_search_preview","search_context_size":"high"}]`,
			wantCount: 1,
		},
		{
			name:      "function_plus_web_search",
			toolsJSON: `[{"type":"function","name":"get_time","parameters":{"type":"object","properties":{}}},{"type":"web_search_preview"}]`,
			wantCount: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := []byte(`{"model":"gpt-6.3-astra","tools":` + tc.toolsJSON + `,"input":"latest news"}`)
			env, err := InspectInbound(req, nil, InspectOptions{ApiKeyID: 3, EmulateClient: true, NowMs: nowMs})
			if err != nil {
				t.Fatalf("InspectInbound: %v", err)
			}
			if env.ResponsesLiteCandidate {
				t.Fatalf("ResponsesLiteCandidate must be false when top-level web_search is present without additional_tools")
			}
			hdr, body, info := shapeTestHTTP(t, 12, 3, "", agent, auth, nil, req, nowMs)
			if info.ResponsesLite || hdr["x-openai-internal-codex-responses-lite"] != "" {
				t.Fatalf("auto-RLite must not activate when hosted web_search is present: info=%+v hdr=%v", info, hdr)
			}
			g := gjson.ParseBytes(body)
			if g.Get("tools.#").Int() != tc.wantCount {
				t.Fatalf("top-level tools count = %d, want %d: %s", g.Get("tools.#").Int(), tc.wantCount, body)
			}
			lastTool := g.Get(fmt.Sprintf("tools.%d", tc.wantCount-1))
			if lastTool.Get("type").Str != "web_search" {
				t.Fatalf("expected normalized top-level web_search tool, got %s", lastTool.Raw)
			}
			if g.Get("input.0.type").Str == "additional_tools" {
				t.Fatalf("must not synthesize additional_tools when skipping auto-RLite: %s", g.Get("input").Raw)
			}

			// Explicit hosted web_search without additional_tools must ALSO force isRLite=false
			// even when inbound carries x-openai-internal-codex-responses-lite: true or reasoning.context: "all_turns".
			forcedReq := []byte(`{
				"model":"gpt-6.3-astra",
				"reasoning":{"effort":"high","context":"all_turns"},
				"tools":` + tc.toolsJSON + `,
				"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true"},
				"input":"latest news"
			}`)
			forcedHdrs := map[string]string{"x-openai-internal-codex-responses-lite": "true"}
			for _, ws := range []bool{false, true} {
				envF, err := InspectInbound(forcedReq, forcedHdrs, InspectOptions{ApiKeyID: 3, WebSocket: ws, EmulateClient: true, NowMs: nowMs})
				if err != nil {
					t.Fatalf("InspectInbound forced(ws=%v): %v", ws, err)
				}
				if envF.InferredResponsesLite || envF.ResponsesLiteCandidate {
					t.Fatalf("ws=%v hosted web_search without additional_tools left RLite flags true: %+v", ws, envF.InboundModelSpec)
				}
				idsF := DeriveBaseIdentity(12, 3, "", "seatbelt", true, envF, nowMs)
				shF, err := ShapeRequest(forcedReq, envF, idsF, agent, ShapeOptions{InboundHeaders: forcedHdrs, Auth: auth, NowMs: nowMs})
				if err != nil {
					t.Fatalf("ShapeRequest forced(ws=%v): %v", ws, err)
				}
				gf := gjson.ParseBytes(shF.Body)
				if shF.BodyInfo.ResponsesLite ||
					shF.Headers["x-openai-internal-codex-responses-lite"] != "" ||
					gf.Get("client_metadata.ws_request_header_x_openai_internal_codex_responses_lite").Exists() ||
					gf.Get("reasoning.context").Exists() ||
					gf.Get("tools.#").Int() != tc.wantCount {
					t.Fatalf("ws=%v mixed RLite + top-level tools leaked: info=%+v hdr=%v body=%s", ws, shF.BodyInfo, shF.Headers, shF.Body)
				}
			}
		})
	}

	// Native Codex request ALREADY carrying additional_tools in input[] still uses RLite and drops stray top-level tools.
	nativeAT := []byte(`{
		"model": "gpt-6.3-astra",
		"tools": [{"type": "web_search"}],
		"input": [
			{"type": "additional_tools", "tools": [{"type": "function", "name": "exec_command", "parameters": {"type": "object", "properties": {}}}]},
			{"type": "message", "role": "user", "content": "hi"}
		]
	}`)
	hdrAT, bodyAT, infoAT := shapeTestHTTP(t, 12, 3, "", agent, auth, nil, nativeAT, nowMs)
	if !infoAT.ResponsesLite || hdrAT["x-openai-internal-codex-responses-lite"] != "true" || gjson.GetBytes(bodyAT, "tools").Exists() {
		t.Fatalf("native additional_tools request must remain RLite: info=%+v hdr=%v body=%s", infoAT, hdrAT, bodyAT)
	}
}

func TestB3SuppressInboundTurnState(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "tok", ChatGPTAccountID: "acct-ts"}

	staleHdr := map[string]string{"x-codex-turn-state": "stale-inbound-header-ts"}
	reqBody := []byte(`{
		"model": "gpt-6.3-astra",
		"input": "new user turn",
		"client_metadata": {"x-codex-turn-state": "stale-inbound-body-ts"}
	}`)

	for _, ws := range []bool{false, true} {
		env, err := InspectInbound(reqBody, staleHdr, InspectOptions{ApiKeyID: 5, WebSocket: ws, EmulateClient: true, NowMs: nowMs})
		if err != nil {
			t.Fatalf("InspectInbound(ws=%v): %v", ws, err)
		}

		// 1. SuppressInboundTurnState=true on new user turn (ReplayTurnState=="") drops stale inbound header & body turn-state.
		idsNew := DeriveBaseIdentity(15, 5, "", "seatbelt", true, env, nowMs)
		idsNew.SuppressInboundTurnState = true
		shNew, err := ShapeRequest(reqBody, env, idsNew, agent, ShapeOptions{InboundHeaders: staleHdr, Auth: auth, NowMs: nowMs})
		if err != nil {
			t.Fatalf("ShapeRequest new(ws=%v): %v", ws, err)
		}
		if shNew.BodyInfo.TurnState != "" || shNew.Headers["x-codex-turn-state"] != "" ||
			gjson.GetBytes(shNew.Body, "client_metadata.x-codex-turn-state").Exists() {
			t.Fatalf("ws=%v stale inbound turn-state leaked when SuppressInboundTurnState=true: info=%q hdr=%q body=%s",
				ws, shNew.BodyInfo.TurnState, shNew.Headers["x-codex-turn-state"], shNew.Body)
		}

		// 2. SuppressInboundTurnState=true on continuation uses ONLY ReplayTurnState, ignoring stale inbound header.
		idsCont := ApplyResolvedLineage(idsNew, LineageOverride{ReplayTurnState: "trusted-simstate-ts"})
		shCont, err := ShapeRequest(reqBody, env, idsCont, agent, ShapeOptions{InboundHeaders: staleHdr, Auth: auth, NowMs: nowMs})
		if err != nil {
			t.Fatalf("ShapeRequest cont(ws=%v): %v", ws, err)
		}
		if shCont.BodyInfo.TurnState != "trusted-simstate-ts" {
			t.Fatalf("ws=%v BodyInfo.TurnState = %q, want trusted-simstate-ts", ws, shCont.BodyInfo.TurnState)
		}
		if ws {
			if shCont.Headers["x-codex-turn-state"] != "" ||
				gjson.GetBytes(shCont.Body, "client_metadata.x-codex-turn-state").Str != "trusted-simstate-ts" {
				t.Fatalf("ws=true continuation turn-state mismatch: hdr=%v cm=%s",
					shCont.Headers, gjson.GetBytes(shCont.Body, "client_metadata").Raw)
			}
		} else if shCont.Headers["x-codex-turn-state"] != "trusted-simstate-ts" {
			t.Fatalf("ws=false HTTP continuation x-codex-turn-state = %q, want trusted-simstate-ts", shCont.Headers["x-codex-turn-state"])
		}

		// 3. Default SuppressInboundTurnState=false preserves stateless unit test behavior when ReplayTurnState=="",
		//    while authoritative ReplayTurnState!="" wins over untrusted inbound x-codex-turn-state header.
		idsDefault := DeriveBaseIdentity(15, 5, "", "seatbelt", true, env, nowMs)
		shDef, err := ShapeRequest(reqBody, env, idsDefault, agent, ShapeOptions{InboundHeaders: staleHdr, Auth: auth, NowMs: nowMs})
		if err != nil {
			t.Fatalf("ShapeRequest default(ws=%v): %v", ws, err)
		}
		if shDef.BodyInfo.TurnState != "stale-inbound-header-ts" {
			t.Fatalf("ws=%v default SuppressInboundTurnState=false changed stateless header behavior: got %q", ws, shDef.BodyInfo.TurnState)
		}
		idsReplayUnsuppressed := ApplyResolvedLineage(idsDefault, LineageOverride{ReplayTurnState: "authoritative-replay-ts"})
		shReplay, err := ShapeRequest(reqBody, env, idsReplayUnsuppressed, agent, ShapeOptions{InboundHeaders: staleHdr, Auth: auth, NowMs: nowMs})
		if err != nil {
			t.Fatalf("ShapeRequest replay unsuppressed(ws=%v): %v", ws, err)
		}
		if shReplay.BodyInfo.TurnState != "authoritative-replay-ts" {
			t.Fatalf("ws=%v expected authoritative ReplayTurnState to beat inbound header, got %q", ws, shReplay.BodyInfo.TurnState)
		}
		if !ws && shReplay.Headers["x-codex-turn-state"] != "authoritative-replay-ts" {
			t.Fatalf("HTTP x-codex-turn-state = %q, want authoritative-replay-ts", shReplay.Headers["x-codex-turn-state"])
		}
		if ws && gjson.GetBytes(shReplay.Body, "client_metadata.x-codex-turn-state").Str != "authoritative-replay-ts" {
			t.Fatalf("WS client_metadata.x-codex-turn-state = %q, want authoritative-replay-ts",
				gjson.GetBytes(shReplay.Body, "client_metadata.x-codex-turn-state").Str)
		}
	}
}

func TestA3PerCallerUserAndAPIKeyLogicalThreadAndUUIDv7Salting(t *testing.T) {
	nowMs := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "tok", ChatGPTAccountID: "acct-shared"}
	const sharedAcctID int64 = 88
	const installID = "11111111-1111-4111-8111-111111111111"

	sharedThrV7 := makeUUIDv7At(nowMs-45_000, 0x701)
	sharedParentV7 := makeUUIDv7At(nowMs-90_000, 0x702)
	sharedForkV7 := makeUUIDv7At(nowMs-120_000, 0x703)
	sharedTurnV7 := makeUUIDv7At(nowMs-2_000, 0x704)
	ccSessUUID := "550e8400-e29b-41d4-a716-446655440000"

	type callerSpec struct {
		label    string
		userID   int64
		apiKeyID int64
	}
	callerPairs := [][2]callerSpec{
		{{label: "u1_k10", userID: 1, apiKeyID: 10}, {label: "u2_k20", userID: 2, apiKeyID: 20}},
		{{label: "u1_shared_k10", userID: 1, apiKeyID: 10}, {label: "u2_shared_k10", userID: 2, apiKeyID: 10}},
		{{label: "u1_k0", userID: 1, apiKeyID: 0}, {label: "u2_k0", userID: 2, apiKeyID: 0}},
		{{label: "u0_k10", userID: 0, apiKeyID: 10}, {label: "u0_k20", userID: 0, apiKeyID: 20}},
	}

	deriveAndShape := func(c callerSpec, body []byte, hdrs map[string]string, ts int64) (InboundEnvelope, TurnIdentity, ShapedRequest) {
		t.Helper()
		env, err := InspectInbound(body, hdrs, InspectOptions{
			UserID:        c.userID,
			ApiKeyID:      c.apiKeyID,
			EmulateClient: true,
			NowMs:         ts,
		})
		if err != nil {
			t.Fatalf("InspectInbound(%s): %v", c.label, err)
		}
		ids := DeriveBaseIdentity(sharedAcctID, c.apiKeyID, installID, "seatbelt", true, env, ts)
		sh, err := ShapeRequest(body, env, ids, agent, ShapeOptions{InboundHeaders: hdrs, Auth: auth, NowMs: ts})
		if err != nil {
			t.Fatalf("ShapeRequest(%s): %v", c.label, err)
		}
		return env, ids, sh
	}

	// 1. Identical client-supplied UUIDv7s across thread-id, session-id, window-id, prompt_cache_key, turn_id, parent/fork.
	v7BodyTurn1 := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"prompt_cache_key": %q,
		"input": [{"id": %q, "type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn 1"}]}],
		"client_metadata": {
			"turn_id": %q,
			"x-codex-turn-metadata": %q
		}
	}`, sharedThrV7, "msg_input_"+sharedTurnV7, sharedTurnV7,
		fmt.Sprintf(`{"request_kind":"turn","history_initialization":"warm_fork","forked_from_thread_id":%q,"forked_from_ordinal_exclusive":2}`, sharedForkV7)))
	v7Hdrs := map[string]string{
		"session-id":        sharedThrV7,
		"thread-id":         sharedThrV7,
		"x-codex-window-id": sharedThrV7 + ":0",
	}
	v7BodyTurn2 := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"prompt_cache_key": %q,
		"input": [
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn 1"}]},
			{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "ok"}]},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn 2"}]}
		]
	}`, sharedThrV7))

	for _, pair := range callerPairs {
		cA, cB := pair[0], pair[1]
		envA1, idsA1, shA1 := deriveAndShape(cA, v7BodyTurn1, v7Hdrs, nowMs)
		envB1, idsB1, shB1 := deriveAndShape(cB, v7BodyTurn1, v7Hdrs, nowMs)
		envA2, idsA2, _ := deriveAndShape(cA, v7BodyTurn2, v7Hdrs, nowMs+5_000)

		for _, idCheck := range []string{idsA1.LogicalThreadID, idsA1.ThreadID, idsA1.SessionID, idsB1.LogicalThreadID, idsB1.ThreadID, idsB1.SessionID} {
			if _, ok := CanonicalUUIDv7At(idCheck, nowMs); !ok {
				t.Fatalf("pair %s/%s produced non-UUIDv7 entity ID %q", cA.label, cB.label, idCheck)
			}
			if idCheck == sharedThrV7 {
				t.Fatalf("pair %s/%s leaked raw unsalted client UUIDv7 %q under active caller scope", cA.label, cB.label, idCheck)
			}
		}
		if idsA1.LogicalThreadID == idsB1.LogicalThreadID ||
			idsA1.ThreadID == idsB1.ThreadID ||
			idsA1.SessionID == idsB1.SessionID ||
			idsA1.PromptCacheKey == idsB1.PromptCacheKey ||
			idsA1.RawClientThreadID == idsB1.RawClientThreadID ||
			idsA1.TurnID == idsB1.TurnID ||
			shA1.BodyInfo.ForkedFromThreadID == shB1.BodyInfo.ForkedFromThreadID ||
			envA1.ClientOwnerKey == envB1.ClientOwnerKey {
			t.Fatalf("pair %s vs %s collided on UUIDv7 lineage:\nA=%+v (owner=%s fork=%s)\nB=%+v (owner=%s fork=%s)",
				cA.label, cB.label, idsA1, envA1.ClientOwnerKey, shA1.BodyInfo.ForkedFromThreadID,
				idsB1, envB1.ClientOwnerKey, shB1.BodyInfo.ForkedFromThreadID)
		}
		if gjson.GetBytes(shA1.Body, "input.0.id").Str == gjson.GetBytes(shB1.Body, "input.0.id").Str {
			t.Fatalf("pair %s vs %s collided on msg_input_<uuidv7> item ID", cA.label, cB.label)
		}
		// Multi-turn determinism for the same caller + ScopeOwnerKey idempotency + preserved UUIDv7 timestamp.
		if idsA1.LogicalThreadID != idsA2.LogicalThreadID ||
			idsA1.ThreadID != idsA2.ThreadID ||
			idsA1.SessionID != idsA2.SessionID ||
			idsA1.PromptCacheKey != idsA2.PromptCacheKey ||
			envA1.ClientOwnerKey != envA2.ClientOwnerKey ||
			ScopeOwnerKey(envA1.ClientOwnerKey, cA.userID, cA.apiKeyID) != envA1.ClientOwnerKey ||
			len(envA1.ClientOwnerKey) != 35 || !strings.HasPrefix(envA1.ClientOwnerKey, "ck_") {
			t.Fatalf("caller %s multi-turn UUIDv7 determinism or ScopeOwnerKey failed: t1=%s t2=%s owner=%s",
				cA.label, idsA1.ThreadID, idsA2.ThreadID, envA1.ClientOwnerKey)
		}
		if uuidV7TimestampMs(idsA1.ThreadID) != nowMs-45_000 {
			t.Fatalf("caller %s salted UUIDv7 did not preserve origin timestamp: got %d, want %d",
				cA.label, uuidV7TimestampMs(idsA1.ThreadID), nowMs-45_000)
		}

		// Subagent parent-thread-id UUIDv7 also isolates per caller and matches caller's main thread.
		subV7Req := []byte(`{"model":"gpt-6.3-astra","input":"sub"}`)
		subV7Hdr := map[string]string{"x-openai-subagent": "review", "x-codex-parent-thread-id": sharedParentV7}
		_, idsSubA, _ := deriveAndShape(cA, subV7Req, subV7Hdr, nowMs)
		_, idsSubB, _ := deriveAndShape(cB, subV7Req, subV7Hdr, nowMs)
		if idsSubA.SaltedParentThread == sharedParentV7 || idsSubA.SaltedParentThread == idsSubB.SaltedParentThread {
			t.Fatalf("pair %s vs %s parent-thread-id UUIDv7 not isolated: %s vs %s",
				cA.label, cB.label, idsSubA.SaltedParentThread, idsSubB.SaltedParentThread)
		}

		// 2. Identical non-UUID string "my-thread" in session-id / thread-id.
		strHdr := map[string]string{"session-id": "my-thread", "thread-id": "my-thread"}
		envStrA, idsStrA, _ := deriveAndShape(cA, []byte(`{"model":"gpt-6.3-astra","input":"hello"}`), strHdr, nowMs)
		envStrB, idsStrB, _ := deriveAndShape(cB, []byte(`{"model":"gpt-6.3-astra","input":"hello"}`), strHdr, nowMs)
		if idsStrA.LogicalThreadID == idsStrB.LogicalThreadID ||
			idsStrA.ThreadID == idsStrB.ThreadID ||
			idsStrA.SessionID == idsStrB.SessionID ||
			envStrA.ClientOwnerKey == envStrB.ClientOwnerKey {
			t.Fatalf("pair %s vs %s collided on string session/thread 'my-thread'", cA.label, cB.label)
		}

		// 3. Identical Claude Code x-claude-code-session-id (cc_sess: main + cc_sub: Task subagent).
		ccHdr := map[string]string{"x-claude-code-session-id": ccSessUUID}
		ccMain := []byte(`{"model":"gpt-6-sol","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Task"}],"input":[{"role":"user","content":"main"}]}`)
		ccSub := []byte(`{"model":"gpt-6-sol","instructions":"You are a file search specialist for Claude Code.","tools":[{"type":"function","name":"Grep"}],"input":[{"role":"user","content":"sub"}]}`)
		envCCA, idsCCA, _ := deriveAndShape(cA, ccMain, ccHdr, nowMs)
		envCCB, idsCCB, _ := deriveAndShape(cB, ccMain, ccHdr, nowMs)
		_, idsCCSubA, _ := deriveAndShape(cA, ccSub, ccHdr, nowMs)
		_, idsCCSubB, _ := deriveAndShape(cB, ccSub, ccHdr, nowMs)
		if idsCCA.LogicalThreadID == idsCCB.LogicalThreadID ||
			idsCCA.ThreadID == idsCCB.ThreadID ||
			idsCCA.SessionID == idsCCB.SessionID ||
			envCCA.ClientOwnerKey == envCCB.ClientOwnerKey ||
			idsCCSubA.ThreadID == idsCCSubB.ThreadID {
			t.Fatalf("pair %s vs %s collided on cc_sess/cc_sub: mainA=%s mainB=%s subA=%s subB=%s",
				cA.label, cB.label, idsCCA.ThreadID, idsCCB.ThreadID, idsCCSubA.ThreadID, idsCCSubB.ThreadID)
		}
		if idsCCSubA.SaltedParentThread != "" || idsCCSubA.Subagent != "" ||
			idsCCSubB.SaltedParentThread != "" || idsCCSubB.Subagent != "" ||
			idsCCSubA.ThreadID == idsCCA.ThreadID || idsCCSubB.ThreadID == idsCCB.ThreadID ||
			idsCCSubA.SessionID != idsCCSubA.ThreadID || idsCCSubB.SessionID != idsCCSubB.ThreadID {
			t.Fatalf("Claude subagent root isolation broke: subA=(thr=%s,sess=%s,parent=%s) mainA=%s subB=(thr=%s,sess=%s,parent=%s) mainB=%s",
				idsCCSubA.ThreadID, idsCCSubA.SessionID, idsCCSubA.SaltedParentThread, idsCCA.ThreadID,
				idsCCSubB.ThreadID, idsCCSubB.SessionID, idsCCSubB.SaltedParentThread, idsCCB.ThreadID)
		}
	}

	// 4. Unscoped (userID == 0 && apiKeyID == 0 && !forceSalted) still preserves raw canonical UUIDv7 passthrough.
	envZero, idsZero, _ := deriveAndShape(callerSpec{label: "unscoped", userID: 0, apiKeyID: 0}, v7BodyTurn1, v7Hdrs, nowMs)
	if idsZero.ThreadID != sharedThrV7 || idsZero.SessionID != sharedThrV7 || idsZero.PromptCacheKey != sharedThrV7 || envZero.ClientOwnerKey != sharedThrV7 {
		t.Fatalf("unscoped passthrough broken: thr=%s sess=%s pck=%s owner=%s want=%s",
			idsZero.ThreadID, idsZero.SessionID, idsZero.PromptCacheKey, envZero.ClientOwnerKey, sharedThrV7)
	}
}
