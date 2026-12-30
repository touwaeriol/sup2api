package codexprim

import "testing"

func TestUUIDv4Primitives(t *testing.T) {
	u4 := NewUUIDv4()
	if !IsUUIDv4(u4) {
		t.Fatalf("NewUUIDv4() = %q failed version checks", u4)
	}
	if u4 == NewUUIDv4() {
		t.Fatalf("NewUUIDv4() returned duplicate UUID %q", u4)
	}
	b, ver, ok := ParseUUIDBytes("  " + u4 + "  ")
	if !ok || ver != 4 || FormatUUID(b) != u4 {
		t.Fatalf("ParseUUIDBytes/FormatUUID round-trip failed for %q", u4)
	}
	for _, bad := range []string{
		"",
		"not-a-uuid",
		"019c8000-0000-7000-8000-000000000001", // UUIDv7 is not UUIDv4
		"550e8400-e29b-41d4-0716-446655440000", // non-RFC variant
		"550e8400-e29b-41d4-a716-44665544000z", // invalid hex
	} {
		if IsUUIDv4(bad) {
			t.Fatalf("IsUUIDv4(%q) = true, want false", bad)
		}
	}
}

func TestIdentityAndHeaderHelpers(t *testing.T) {
	if DefaultOfficialVersion != "0.180.0" {
		t.Fatalf("DefaultOfficialVersion = %q, want 0.180.0", DefaultOfficialVersion)
	}
	if DefaultOriginator != "codex-tui" {
		t.Fatalf("DefaultOriginator = %q, want codex-tui", DefaultOriginator)
	}
	planCases := map[string]string{
		" HC ":       "enterprise",
		"Education":  "edu",
		" Plus ":     "plus",
		"enterprise": "enterprise",
		"":           "",
	}
	for in, want := range planCases {
		if got := NormalizePlanType(in); got != want {
			t.Fatalf("NormalizePlanType(%q) = %q, want %q", in, got, want)
		}
	}
	if !IsValidHeaderValue("codex-tui/0.180.0\txterm") || IsValidHeaderValue("bad\nval") || IsValidHeaderValue("bad\x7f") {
		t.Fatalf("IsValidHeaderValue failed RFC 9110 control char check")
	}
	hdrs := map[string]string{"X-Codex-Primary-Used-Percent": " 42.5 "}
	if got := LookupHeaderCI(hdrs, "x-codex-primary-used-percent"); got != "42.5" {
		t.Fatalf("LookupHeaderCI = %q, want 42.5", got)
	}
	if got := LookupHeaderCI(nil, "authorization"); got != "" {
		t.Fatalf("LookupHeaderCI(nil) = %q, want empty", got)
	}
}
