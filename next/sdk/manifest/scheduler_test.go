package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSchedulerRankIncludeQuotaJSON(t *testing.T) {
	var zero SchedulerRank
	if !zero.IncludesQuota() {
		t.Fatal("default SchedulerRank must include quota for ProtocolVersion=4 compatibility")
	}
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "includeQuota") {
		t.Fatalf("default SchedulerRank should omit includeQuota: %s", raw)
	}

	var omitted SchedulerRank
	if err := json.Unmarshal([]byte(`{"order":10,"timeoutMs":100}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.IncludeQuota != nil || !omitted.IncludesQuota() {
		t.Fatalf("omitted includeQuota should default to true: %+v", omitted)
	}

	var disabled SchedulerRank
	if err := json.Unmarshal([]byte(`{"order":10,"timeoutMs":50,"includeQuota":false}`), &disabled); err != nil {
		t.Fatal(err)
	}
	if disabled.IncludeQuota == nil || *disabled.IncludeQuota || disabled.IncludesQuota() || disabled.Order != 10 || disabled.TimeoutMs != 50 {
		t.Fatalf("disabled %+v", disabled)
	}
	rawDisabled, err := json.Marshal(disabled)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawDisabled), `"includeQuota":false`) {
		t.Fatalf("expected includeQuota:false in %s", rawDisabled)
	}

	var enabled SchedulerRank
	if err := json.Unmarshal([]byte(`{"order":10,"timeoutMs":100,"includeQuota":true}`), &enabled); err != nil {
		t.Fatal(err)
	}
	if enabled.IncludeQuota == nil || !*enabled.IncludeQuota || !enabled.IncludesQuota() {
		t.Fatalf("enabled %+v", enabled)
	}
}
