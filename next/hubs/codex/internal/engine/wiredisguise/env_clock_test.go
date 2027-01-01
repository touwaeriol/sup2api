package wiredisguise

import (
	"testing"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func TestEnvClockDates(t *testing.T) {
	for _, tc := range []struct{ zone, now, want string }{
		{"Etc/UTC", "2026-03-01T00:00:00Z", "2026-03-01"},
		{"Asia/Shanghai", "2026-12-31T15:59:59Z", "2026-12-31"},
		{"Asia/Shanghai", "2026-12-31T16:00:00Z", "2027-01-01"},       // UTC is a day behind
		{"America/Los_Angeles", "2026-03-01T07:59:59Z", "2026-02-28"}, // UTC is a day ahead
		// Midnight in New York is 05:00 UTC in winter and 04:00 UTC in summer.
		{"America/New_York", "2026-01-15T04:30:00Z", "2026-01-14"},
		{"America/New_York", "2026-07-15T04:30:00Z", "2026-07-15"},
		// The clock goes forward on 2026-03-08 at 07:00 UTC.
		{"America/New_York", "2026-03-08T04:30:00Z", "2026-03-07"},
		{"America/New_York", "2026-03-09T04:30:00Z", "2026-03-09"},
	} {
		now, err := time.Parse(time.RFC3339, tc.now)
		loc, ok := codexprim.LoadTimezone(tc.zone)
		if err != nil || !ok {
			t.Fatal(tc, err)
		}
		got := scrubEnvironmentContextBlocks("<environment_context>\n  <current_date>2020-02-03</current_date>\n  <timezone>Europe/Berlin</timezone>\n</environment_context>", newEnvClock(now.UnixMilli(), loc))
		if want := "<environment_context>\n  <current_date>" + tc.want + "</current_date>\n  <timezone>" + tc.zone + "</timezone>\n</environment_context>"; got != want {
			t.Errorf("%s at %s: %s", tc.zone, tc.now, got)
		}
	}
}

// Whatever tags the client sends, both end up in the zone of the account, in the same places as in Etc/UTC.
func TestEnvClockTags(t *testing.T) {
	const date, zone = "  <current_date>2026-12-31</current_date>\n", "  <timezone>Etc/UTC</timezone>\n"
	now := time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC).UnixMilli()
	shanghai, _ := codexprim.LoadTimezone("Asia/Shanghai")
	utc, _ := codexprim.LoadTimezone("UTC")
	for name, tc := range map[string]struct{ in, utc, shanghai string }{
		"both":             {"  <current_date>2020-02-03</current_date>\n  <timezone>Europe/Berlin</timezone>\n", date + zone, "  <current_date>2027-01-01</current_date>\n  <timezone>Asia/Shanghai</timezone>\n"},
		"date only":        {"  <current_date>2020-02-03</current_date>\n", date + zone, "  <current_date>2027-01-01</current_date>\n  <timezone>Asia/Shanghai</timezone>\n"},
		"zone only":        {"  <timezone>Europe/Berlin</timezone>\n", date + zone, "  <current_date>2027-01-01</current_date>\n  <timezone>Asia/Shanghai</timezone>\n"},
		"UTC date only":    {"  <current_date_utc>2020-02-03</current_date_utc>\n", date + zone, "  <current_date>2027-01-01</current_date>\n  <timezone>Asia/Shanghai</timezone>\n"},
		"UTC date as well": {"  <current_date>2020-02-04</current_date>\n  <current_date_utc>2020-02-03</current_date_utc>\n", date + zone, "  <current_date>2027-01-01</current_date>\n  <timezone>Asia/Shanghai</timezone>\n"},
		"zone first":       {"  <timezone>Europe/Berlin</timezone>\n  <current_date>2020-02-03</current_date>\n", zone + date, "  <timezone>Asia/Shanghai</timezone>\n  <current_date>2027-01-01</current_date>\n"},
		"neither":          {"", "", ""},
	} {
		block := func(tags string) string {
			return "Hi <environment_context>\n  <cwd>/repo</cwd>\n" + tags + "</environment_context> <timezone>Europe/Berlin</timezone>"
		}
		for _, c := range []struct {
			clock envClock
			want  string
		}{{newEnvClock(now, nil), tc.utc}, {newEnvClock(now, utc), tc.utc}, {newEnvClock(now, shanghai), tc.shanghai}} {
			if got := scrubEnvironmentContextBlocks(block(tc.in), c.clock); got != block(c.want) {
				t.Errorf("%s in %s: %s", name, c.clock.loc, got)
			}
		}
	}
}
