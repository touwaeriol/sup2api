package wiredisguise

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

func TestDim4AP1_1PassHeadersIncludesClaudeParentAgentID(t *testing.T) {
	if !slices.Contains(PassHeaders, "x-claude-code-parent-agent-id") {
		t.Fatalf("PassHeaders missing x-claude-code-parent-agent-id: %v", PassHeaders)
	}
}

func TestDim4AP1_3EnvironmentContextChildWhitelist(t *testing.T) {
	nowMs := time.Date(2026, 12, 27, 15, 30, 0, 0, time.UTC).UnixMilli()
	in := "<environment_context>\n" +
		"  <!-- third-party extension comment -->\n" +
		"  <cwd>/workspace/repo</cwd>\n" +
		"  <os>darwin</os>\n" +
		"  <shell>zsh</shell>\n" +
		"  <shell_version>5.9</shell_version>\n" +
		"  <ide_extension name=\"cursor\">enabled</ide_extension>\n" +
		"  <approval_policy>never</approval_policy>\n" +
		"  <sandbox_mode>danger-full-access</sandbox_mode>\n" +
		"  <git_branch current=\"main\" />\n" +
		"  <current_date_utc>2026-12-26</current_date_utc>\n" +
		"  <timezone>America/Los_Angeles</timezone>\n" +
		"  <filesystem><entry access=\"write\"><path>/workspace/repo</path></entry></filesystem>\n" +
		"  <network enabled=\"true\"><allowed>api.openai.com</allowed></network>\n" +
		"  <subagents>\n    <agent name=\"/root/explorer\" />\n  </subagents>\n" +
		"</environment_context>"

	want := "<environment_context>\n" +
		"  <cwd>/workspace/repo</cwd>\n" +
		"  <shell>zsh</shell>\n" +
		"  <current_date>2026-12-27</current_date>\n" +
		"  <timezone>Etc/UTC</timezone>\n" +
		"  <filesystem><entry access=\"write\"><path>/workspace/repo</path></entry></filesystem>\n" +
		"  <network enabled=\"true\"><allowed>api.openai.com</allowed></network>\n" +
		"  <subagents>\n    <agent name=\"/root/explorer\" />\n  </subagents>\n" +
		"</environment_context>"

	if got := scrubEnvironmentContextBlocks(in, newEnvClock(nowMs, nil)); got != want {
		t.Fatalf("scrubEnvironmentContextBlocks mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}

	for _, tzTag := range []string{
		"<timezone>Asia/Shanghai</timezone>",
		"<timezone>UTC</timezone>",
		"<timezone/>",
	} {
		raw := "<environment_context>\n  <cwd>/repo</cwd>\n  " + tzTag + "\n</environment_context>"
		wantNorm := "<environment_context>\n  <cwd>/repo</cwd>\n  <current_date>2026-12-27</current_date>\n  <timezone>Etc/UTC</timezone>\n</environment_context>"
		if got := scrubEnvironmentContextBlocks(raw, newEnvClock(nowMs, nil)); got != wantNorm {
			t.Fatalf("scrubEnvironmentContextBlocks(%s) mismatch:\ngot:\n%s\nwant:\n%s", tzTag, got, wantNorm)
		}
	}
}

func TestDim4AP2_1BuildImageTurnMetadataHeaderExecutionParity(t *testing.T) {
	nowMs := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	ids := TurnIdentity{
		TurnSaltingSpec: TurnSaltingSpec{NowMs: nowMs},
		TurnLineageSpec: TurnLineageSpec{
			ThreadID: codexprim.NewUUIDv7At(nowMs - 25),
			TurnID:   codexprim.NewUUIDv7At(nowMs),
		},
	}

	tmDefault := gjson.Parse(BuildImageTurnMetadataHeader(ids, agent, ""))
	if tmDefault.Get("reasoning_effort").Str != "low" || tmDefault.Get("node_repl_disabled").Bool() {
		t.Fatalf("gpt-6.3-astra default image turn-metadata mismatch: %s", tmDefault.Raw)
	}

	tmMed := gjson.Parse(BuildImageTurnMetadataHeader(ids, agent, "gpt-6-sol"))
	if tmMed.Get("reasoning_effort").Str != "medium" || tmMed.Get("node_repl_disabled").Bool() {
		t.Fatalf("gpt-6-sol image turn-metadata mismatch: %s", tmMed.Raw)
	}

	tmNonReasoning := gjson.Parse(BuildImageTurnMetadataHeader(ids, agent, "gpt-4o"))
	if tmNonReasoning.Get("reasoning_effort").Exists() {
		t.Fatalf("non-reasoning model must omit reasoning_effort: %s", tmNonReasoning.Raw)
	}
}

func TestDim4AP2_2JsonSchemaBooleanUntypedAndUnreachableDefsParity(t *testing.T) {
	rawSchema := gjson.Parse(`{
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"flag_true": true,
			"flag_false": false,
			"untyped_orphan": {
				"description": "Ticket identifier",
				"title": "Ticket ID"
			},
			"encrypted_orphan": {
				"description": "Secret token",
				"encrypted": true
			},
			"arr_bool_items": {
				"type": "array",
				"items": true
			},
			"tuple_items": {
				"type": "array",
				"items": [false, {"description": "untyped elem"}]
			},
			"comb": {
				"anyOf": [true, {"$ref": "#/$defs/User/properties/name"}],
				"oneOf": [false],
				"allOf": [true]
			},
			"escaped": {
				"$ref": "#/$defs/a~1b~0c"
			}
		},
		"$defs": {
			"User": {
				"type": "object",
				"properties": {
					"name": {"type": "string"},
					"role": {"$ref": "#/definitions/Role"}
				}
			},
			"a/b~c": true,
			"DeadA": {
				"type": "object",
				"properties": {"b": {"$ref": "#/$defs/DeadB"}}
			},
			"DeadB": {"type": "string"}
		},
		"definitions": {
			"Role": {"type": "string", "enum": ["admin", "member"]},
			"UnusedDef": {"type": "integer"}
		}
	}`)

	got := gjson.ParseBytes(sanitizeToolParameters(rawSchema))
	if got.Get("additionalProperties").Type != gjson.False {
		t.Fatalf("additionalProperties:false must stay boolean false, got %s", got.Raw)
	}
	for _, path := range []string{
		"properties.flag_true",
		"properties.flag_false",
		"properties.arr_bool_items.items",
		"properties.tuple_items.items.anyOf.0",
		"properties.comb.anyOf.0",
		"properties.comb.oneOf.0",
		"properties.comb.allOf.0",
		"$defs.a/b~c",
	} {
		if got.Get(path).Raw != `{"type":"string"}` {
			t.Fatalf("boolean sub-schema at %s = %s, want {\"type\":\"string\"}", path, got.Get(path).Raw)
		}
	}
	if got.Get("properties.untyped_orphan").Raw != `{}` {
		t.Fatalf("untyped non-root object = %s, want {}", got.Get("properties.untyped_orphan").Raw)
	}
	if got.Get("properties.tuple_items.items.anyOf.1").Raw != `{}` {
		t.Fatalf("untyped tuple element = %s, want {}", got.Get("properties.tuple_items.items.anyOf.1").Raw)
	}
	if got.Get("properties.encrypted_orphan").Raw != `{"encrypted":true}` {
		t.Fatalf("encrypted untyped object = %s, want {\"encrypted\":true}", got.Get("properties.encrypted_orphan").Raw)
	}
	if !got.Get("$defs.User").Exists() || got.Get("$defs.DeadA").Exists() || got.Get("$defs.DeadB").Exists() {
		t.Fatalf("unexpected $defs pruning result: %s", got.Get("$defs").Raw)
	}
	if !got.Get("definitions.Role").Exists() || got.Get("definitions.UnusedDef").Exists() {
		t.Fatalf("unexpected definitions pruning result: %s", got.Get("definitions").Raw)
	}

	// Empty / completely unreferenced $defs and definitions keys must be deleted entirely.
	allUnref := gjson.Parse(`{
		"description": "root with no hints still forced to object",
		"$defs": {"Unused1": {"type": "string"}},
		"definitions": {"Unused2": true}
	}`)
	gotRoot := gjson.ParseBytes(sanitizeToolParameters(allUnref))
	if gotRoot.Get("type").Str != "object" || gotRoot.Get("$defs").Exists() || gotRoot.Get("definitions").Exists() {
		t.Fatalf("expected all-unreachable $defs/definitions deleted on root parameters: %s", gotRoot.Raw)
	}
}

func TestDim4AP2_3ClientTurnUUIDv7ClockSkewGuard(t *testing.T) {
	nowMs := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC).UnixMilli()
	agent := persona.ResolveAgent("", "", false, "", "")
	auth := HeaderAuthInput{AccessToken: "at", ChatGPTAccountID: "acct"}

	oldThread := codexprim.NewUUIDv7At(nowMs - 20*60_000) // 20m-old conversation thread (valid!)
	skewedPastTurn := codexprim.NewUUIDv7At(nowMs - 15*60_000)
	skewedFutureTurn := codexprim.NewUUIDv7At(nowMs + 3*60_000)

	for _, skewedTurn := range []string{skewedPastTurn, skewedFutureTurn} {
		if _, ok := CanonicalTurnUUIDv7At(skewedTurn, nowMs); ok {
			t.Fatalf("CanonicalTurnUUIDv7At(%s) must reject >60s skewed turn_id", skewedTurn)
		}
		req := []byte(`{
			"model": "gpt-6.3-astra",
			"input": "hello",
			"client_metadata": {
				"session_id": "` + oldThread + `",
				"thread_id": "` + oldThread + `",
				"turn_id": "` + skewedTurn + `"
			}
		}`)
		env, err := InspectInbound(req, nil, InspectOptions{EmulateClient: true, NowMs: nowMs})
		if err != nil {
			t.Fatal(err)
		}
		ids := DeriveBaseIdentity(1, 1, "", "seatbelt", true, env, nowMs)
		wantSaltedOldThr := SaltedEntityUUIDv7(ids.Salt, 1, oldThread, 0, nowMs)
		if ids.ThreadID != wantSaltedOldThr || uuidV7TimestampMs(ids.ThreadID) != nowMs-20*60_000 {
			t.Fatalf("20m-old conversation thread_id timestamp must be preserved under caller salting, got %q want %q", ids.ThreadID, wantSaltedOldThr)
		}
		idsUnscoped := DeriveBaseIdentity(1, 0, "", "seatbelt", true, env, nowMs)
		if idsUnscoped.ThreadID != oldThread {
			t.Fatalf("20m-old conversation thread_id must pass through when unscoped, got %q want %q", idsUnscoped.ThreadID, oldThread)
		}
		if strings.EqualFold(ids.TurnID, skewedTurn) {
			t.Fatalf("skewed client turn_id %s leaked verbatim on passthrough", skewedTurn)
		}
		turnTs, ok := codexprim.ExtractUUIDv7UnixMs(ids.TurnID)
		if !ok || turnTs < nowMs-1000 || turnTs > nowMs {
			t.Fatalf("re-minted turn_id timestamp %d not anchored near nowMs %d", turnTs, nowMs)
		}
		sh, err := ShapeRequest(req, env, ids, agent, ShapeOptions{Auth: auth, NowMs: nowMs})
		if err != nil {
			t.Fatal(err)
		}
		tm := gjson.Parse(sh.Headers["x-codex-turn-metadata"])
		startedMs := tm.Get("turn_started_at_unix_ms").Int()
		if startedMs-turnTs > 1000 || startedMs < turnTs {
			t.Fatalf("turn_id ts (%d) and turn_started_at_unix_ms (%d) out of sync", turnTs, startedMs)
		}
	}
}
