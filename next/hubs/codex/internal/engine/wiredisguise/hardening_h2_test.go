package wiredisguise

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func deriveLogicalThreadForTest(t *testing.T, acctID, apiKeyID int64, body []byte, hdrs map[string]string, opts InspectOptions) (InboundEnvelope, TurnIdentity) {
	t.Helper()
	opts.ApiKeyID = apiKeyID
	opts.EmulateClient = true
	env, err := InspectInbound(body, hdrs, opts)
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	ids := DeriveBaseIdentity(acctID, apiKeyID, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env, opts.NowMs)
	return env, ids
}

func TestH2ConcurrentLogicalThreadIDAntiCollision(t *testing.T) {
	nowMs := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC).UnixMilli()

	// 1. Collision A: shared non-Claude `user` / `metadata.user_id` appends anchorSeed.
	uChatA1 := []byte(`{"model":"gpt-6.3-astra","user":"tenant-alice","input":[{"role":"user","content":"Explain Raft consensus"}]}`)
	uChatA2 := []byte(`{"model":"gpt-6.3-astra","user":"tenant-alice","input":[{"role":"user","content":"Explain Raft consensus"},{"role":"assistant","content":"Raft is..."},{"role":"user","content":"What about leader election?"}]}`)
	uChatB1 := []byte(`{"model":"gpt-6.3-astra","user":"tenant-alice","input":[{"role":"user","content":"Write a SQL query for orders"}]}`)

	envUA1, idsUA1 := deriveLogicalThreadForTest(t, 10, 5, uChatA1, nil, InspectOptions{NowMs: nowMs})
	_, idsUA2 := deriveLogicalThreadForTest(t, 10, 5, uChatA2, nil, InspectOptions{NowMs: nowMs + 1000})
	envUB1, idsUB1 := deriveLogicalThreadForTest(t, 10, 5, uChatB1, nil, InspectOptions{NowMs: nowMs})
	if !strings.HasPrefix(envUA1.ExternalSessKey, "ext_user:tenant-alice:anchor:") ||
		envUA1.ExternalSessKey == envUB1.ExternalSessKey ||
		idsUA1.LogicalThreadID == idsUB1.LogicalThreadID {
		t.Fatalf("Collision A: concurrent distinct chats with same user collided: A=%q (%s) B=%q (%s)",
			envUA1.ExternalSessKey, idsUA1.LogicalThreadID, envUB1.ExternalSessKey, idsUB1.LogicalThreadID)
	}
	if idsUA1.LogicalThreadID != idsUA2.LogicalThreadID {
		t.Fatalf("Collision A: multi-turn affinity broken for same conversation: turn1=%s turn2=%s",
			idsUA1.LogicalThreadID, idsUA2.LogicalThreadID)
	}

	// 2. Collision B: shared SessionFingerprint under ProtocolResponses and ProtocolResponsesWS ALWAYS appends anchorSeed.
	for _, proto := range []string{ProtocolResponses, ProtocolResponsesWS, ProtocolChat} {
		sChatA1 := []byte(`{"model":"gpt-6.3-astra","instructions":"System A","input":[{"role":"user","content":"Debug memory leak"}]}`)
		sChatA2 := []byte(`{"model":"gpt-6.3-astra","instructions":"System A","input":[{"role":"user","content":"Debug memory leak"},{"role":"assistant","content":"Check pprof"},{"role":"user","content":"Show command"}]}`)
		sChatB1 := []byte(`{"model":"gpt-6.3-astra","instructions":"System A","input":[{"role":"user","content":"Refactor router"}]}`)

		envSA1, idsSA1 := deriveLogicalThreadForTest(t, 10, 5, sChatA1, nil, InspectOptions{
			ClientProtocol: proto, SessionFingerprint: "shared-fp-99", WebSocket: proto == ProtocolResponsesWS, NowMs: nowMs,
		})
		_, idsSA2 := deriveLogicalThreadForTest(t, 10, 5, sChatA2, nil, InspectOptions{
			ClientProtocol: proto, SessionFingerprint: "shared-fp-99", WebSocket: proto == ProtocolResponsesWS, NowMs: nowMs + 500,
		})
		_, idsSB1 := deriveLogicalThreadForTest(t, 10, 5, sChatB1, nil, InspectOptions{
			ClientProtocol: proto, SessionFingerprint: "shared-fp-99", WebSocket: proto == ProtocolResponsesWS, NowMs: nowMs,
		})
		if !strings.HasPrefix(envSA1.ExternalSessKey, "sfp:shared-fp-99:anchor:") {
			t.Fatalf("proto=%s expected sfp+anchor ExternalSessKey, got %q", proto, envSA1.ExternalSessKey)
		}
		if idsSA1.LogicalThreadID == idsSB1.LogicalThreadID {
			t.Fatalf("proto=%s concurrent distinct chats under same SessionFingerprint collided on %s", proto, idsSA1.LogicalThreadID)
		}
		if idsSA1.LogicalThreadID != idsSA2.LogicalThreadID {
			t.Fatalf("proto=%s multi-turn affinity broken: turn1=%s turn2=%s", proto, idsSA1.LogicalThreadID, idsSA2.LogicalThreadID)
		}
	}

	// 3. Collision B2: static non-UUIDv7 non-prefixed tenant prompt_cache_key appends anchorSeed.
	pckChatA1 := []byte(`{"model":"gpt-6.3-astra","prompt_cache_key":"my-app-v1","input":[{"role":"user","content":"Summarize doc A"}]}`)
	pckChatA2 := []byte(`{"model":"gpt-6.3-astra","prompt_cache_key":"my-app-v1","input":[{"role":"user","content":"Summarize doc A"},{"role":"assistant","content":"Summary"},{"role":"user","content":"Bullet points"}]}`)
	pckChatB1 := []byte(`{"model":"gpt-6.3-astra","prompt_cache_key":"my-app-v1","input":[{"role":"user","content":"Translate doc B"}]}`)

	_, idsPA1 := deriveLogicalThreadForTest(t, 10, 5, pckChatA1, nil, InspectOptions{NowMs: nowMs})
	_, idsPA2 := deriveLogicalThreadForTest(t, 10, 5, pckChatA2, nil, InspectOptions{NowMs: nowMs + 500})
	_, idsPB1 := deriveLogicalThreadForTest(t, 10, 5, pckChatB1, nil, InspectOptions{NowMs: nowMs})
	if idsPA1.LogicalThreadID == idsPB1.LogicalThreadID {
		t.Fatalf("Collision B2: static prompt_cache_key collapsed distinct chats onto %s", idsPA1.LogicalThreadID)
	}
	if idsPA1.LogicalThreadID != idsPA2.LogicalThreadID {
		t.Fatalf("Collision B2: static prompt_cache_key broke multi-turn affinity: %s vs %s", idsPA1.LogicalThreadID, idsPA2.LogicalThreadID)
	}

	// 4. Collision C1: InspectOptions.UserID > 0 isolates identical prompts when ApiKeyID == 0 or shared,
	// while keeping Claude Code explicit session parent/subagent correlation intact.
	samePrompt := []byte(`{"model":"gpt-6.3-astra","input":"Hello"}`)
	_, idsU1001 := deriveLogicalThreadForTest(t, 10, 0, samePrompt, nil, InspectOptions{UserID: 1001, NowMs: nowMs})
	_, idsU1002 := deriveLogicalThreadForTest(t, 10, 0, samePrompt, nil, InspectOptions{UserID: 1002, NowMs: nowMs})
	if idsU1001.LogicalThreadID == idsU1002.LogicalThreadID {
		t.Fatalf("Collision C1: distinct UserIDs with ApiKeyID=0 collided on %s", idsU1001.LogicalThreadID)
	}
	ccUUID := "550e8400-e29b-41d4-a716-446655440000"
	ccMain := []byte(`{"model":"gpt-6-sol","tools":[{"type":"function","name":"Bash"},{"type":"function","name":"Task"}],"input":[{"role":"user","content":"main"}]}`)
	ccSub := []byte(`{"model":"gpt-6-sol","instructions":"You are a file search specialist for Claude Code.","tools":[{"type":"function","name":"Grep"}],"input":[{"role":"user","content":"sub"}]}`)
	_, idsCCMain := deriveLogicalThreadForTest(t, 10, 0, ccMain, map[string]string{"x-claude-code-session-id": ccUUID}, InspectOptions{UserID: 1001, NowMs: nowMs})
	_, idsCCSub := deriveLogicalThreadForTest(t, 10, 0, ccSub, map[string]string{"x-claude-code-session-id": ccUUID}, InspectOptions{UserID: 1001, NowMs: nowMs})
	_, idsCCSubOtherUser := deriveLogicalThreadForTest(t, 10, 0, ccSub, map[string]string{"x-claude-code-session-id": ccUUID}, InspectOptions{UserID: 1002, NowMs: nowMs})
	if idsCCSub.SaltedParentThread != "" || idsCCSub.Subagent != "" ||
		idsCCSub.ThreadID == idsCCMain.ThreadID || idsCCSub.ThreadID == idsCCSubOtherUser.ThreadID {
		t.Fatalf("Claude subagent root isolation broke with UserID>0: sub=%+v mainThr=%s otherSubThr=%s",
			idsCCSub, idsCCMain.ThreadID, idsCCSubOtherUser.ThreadID)
	}
}

func TestH2EncryptedContentAndFunctionArgsSanitizationAcrossAllItems(t *testing.T) {
	nowMs := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	trustedCmpFernet := "gAAAAABnTRUSTED_CMP_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	trustedArgFernet := "gAAAAABnTRUSTED_ARG_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	trustedRsNoID := "gAAAAABnTRUSTED_RS1_1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	leakedCmpFernet := "gAAAAABnLEAKED_CMP__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	leakedSumFernet := "gAAAAABnLEAKED_SUM__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	leakedMsgFernet := "gAAAAABnLEAKED_MSG__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	leakedArgFernet := "gAAAAABnLEAKED_ARG__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"
	leakedDirectEFA := "gAAAAABnLEAKED_EFA__1234567890abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMN"

	req := []byte(fmt.Sprintf(`{
		"model": "gpt-6.3-astra",
		"input": [
			{"type": "reasoning", "id": "rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4", "encrypted_content": %q, "summary": []},
			{"type": "compaction", "id": "cmp_trusted_1", "encrypted_content": %q},
			{"type": "compaction", "id": "cmp_leaked_drop", "encrypted_content": %q},
			{"type": "compaction_summary", "id": "cmp_leaked_keep_text", "encrypted_content": %q, "summary": "Retained compaction summary"},
			{"type": "message", "id": "msg_leaked_asst", "role": "assistant", "encrypted_content": %q, "content": [{"type": "output_text", "text": "Plain assistant reply"}]},
			{"type": "function_call", "id": "fc_trusted_1", "call_id": "call_Trusted01", "name": "exec_command", "arguments": %q, "encrypted_function_args": ["secret"]},
			{"type": "function_call", "id": "fc_leaked_1", "call_id": "call_Leaked02", "name": "exec_command", "arguments": %q, "encrypted_function_args": ["secret"]},
			{"type": "function_call", "id": "fc_leaked_2", "call_id": "call_Leaked03", "name": "exec_command", "arguments": "{}", "encrypted_function_args": %q},
			{"type": "message", "role": "user", "content": "Next step"}
		]
	}`,
		trustedRsNoID,
		trustedCmpFernet,
		leakedCmpFernet,
		leakedSumFernet,
		leakedMsgFernet,
		fmt.Sprintf(`{"secret":%q,"cmd":"ls"}`, trustedArgFernet),
		fmt.Sprintf(`{"secret":%q,"cmd":"pwd"}`, leakedArgFernet),
		leakedDirectEFA,
	))

	env, err := InspectInbound(req, nil, InspectOptions{ApiKeyID: 3, EmulateClient: true, NowMs: nowMs})
	if err != nil {
		t.Fatalf("InspectInbound: %v", err)
	}
	// Verify all encrypted hashes (including non-reasoning compaction & encrypted_function_args) were pre-scanned.
	for _, f := range []string{trustedRsNoID, trustedCmpFernet, leakedCmpFernet, trustedArgFernet, leakedArgFernet, leakedDirectEFA} {
		h := codexprim.ShortSHA256Hex(f, 16)
		if !strings.Contains(strings.Join(env.PresentReasoningEncHashes, ","), h) {
			t.Fatalf("PresentReasoningEncHashes missing %s: %v", h, env.PresentReasoningEncHashes)
		}
	}

	// Runtime path: ForceSalted == false, ReasoningCacheChecked == true!
	ids := DeriveBaseIdentity(11, 3, "11111111-1111-4111-8111-111111111111", "seatbelt", true, env, nowMs)
	ids.ReasoningCacheChecked = true
	ids.ReasoningIDsByEncHash = map[string]string{
		codexprim.ShortSHA256Hex(trustedRsNoID, 16):    "1", // non-rs_ marker must keep ciphertext but omit reasoning.id!
		codexprim.ShortSHA256Hex(trustedCmpFernet, 16): "",
		codexprim.ShortSHA256Hex(trustedArgFernet, 16): "",
	}
	sh, err := ShapeRequest(req, env, ids, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
	if err != nil {
		t.Fatalf("ShapeRequest: %v", err)
	}
	outStr := string(sh.Body)

	for _, forbidden := range []string{
		leakedCmpFernet, leakedSumFernet, leakedMsgFernet, leakedArgFernet, leakedDirectEFA,
		"cmp_leaked_drop", "cmp_leaked_keep_text", "msg_leaked_asst", "fc_leaked_1", "fc_leaked_2",
		"rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4",
	} {
		if strings.Contains(outStr, forbidden) {
			t.Fatalf("shaped body leaked unverified token %q:\n%s", forbidden, outStr)
		}
	}
	for _, preserved := range []string{
		trustedRsNoID, trustedCmpFernet, trustedArgFernet, "cmp_trusted_1", "fc_trusted_1",
		"Retained compaction summary", "Plain assistant reply", `\"cmd\":\"pwd\"`,
	} {
		if !strings.Contains(outStr, preserved) {
			t.Fatalf("shaped body lost trusted/plaintext content %q:\n%s", preserved, outStr)
		}
	}

	g := gjson.ParseBytes(sh.Body)
	// input[0] is reasoning with value "1" in ReasoningIDsByEncHash -> ciphertext kept, id omitted (NEVER "1")!
	if g.Get("input.0.type").Str != "reasoning" || g.Get("input.0.id").Exists() || g.Get("input.0.encrypted_content").Str != trustedRsNoID {
		t.Fatalf("reasoning item with non-rs_ marker mismatch: %s", g.Get("input.0").Raw)
	}
	// cmp_leaked_drop was completely dropped, so input[2] is compaction_summary with plaintext summary and NO encrypted_content/id.
	if g.Get("input.2.type").Str != "compaction_summary" || g.Get("input.2.encrypted_content").Exists() ||
		g.Get("input.2.id").Exists() || g.Get("input.2.summary").Str != "Retained compaction summary" {
		t.Fatalf("plaintext compaction_summary sanitization mismatch: %s", g.Get("input.2").Raw)
	}
	// input[5] is fc_leaked_1: encrypted_function_args & id deleted, secret cleared to "", cmd preserved.
	fcLeaked := g.Get("input.5")
	if fcLeaked.Get("encrypted_function_args").Exists() || fcLeaked.Get("id").Exists() ||
		gjson.Get(fcLeaked.Get("arguments").Str, "secret").Str != "" ||
		gjson.Get(fcLeaked.Get("arguments").Str, "cmd").Str != "pwd" {
		t.Fatalf("function_call encrypted_function_args sanitization mismatch: %s", fcLeaked.Raw)
	}
}
