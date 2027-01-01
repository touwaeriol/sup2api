package wiredisguise

import (
	"strings"
	"time"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

const (
	canonicalEnvTZ     = "Etc/UTC"
	isoDateValueLength = len("2006-01-02")
)

// envClock is the date and time zone that the <environment_context> blocks of one request show.
type envClock struct {
	nowMs int64
	loc   *time.Location
}

func newEnvClock(nowMs int64, loc *time.Location) envClock {
	if loc == nil {
		loc, _ = codexprim.LoadTimezone(canonicalEnvTZ)
	}
	return envClock{nowMs: nowMs, loc: loc}
}

// date is today in the zone of c. Without a clock it is fallbackInner, when that is a date.
func (c envClock) date(fallbackInner string) string {
	if c.nowMs > 0 {
		return time.UnixMilli(c.nowMs).In(c.loc).Format("2006-01-02")
	}
	trimmed := strings.TrimSpace(fallbackInner)
	if isISODateString(trimmed) {
		return trimmed
	}
	return time.Now().In(c.loc).Format("2006-01-02")
}

func isISODateString(s string) bool {
	if len(s) != isoDateValueLength || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
