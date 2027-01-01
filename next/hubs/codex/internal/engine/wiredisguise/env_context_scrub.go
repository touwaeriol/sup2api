package wiredisguise

import "strings"

const envContextClose = "</environment_context>"

func scrubEnvironmentContextBlocks(text string, clock envClock) string {
	if !strings.Contains(text, envContextMarker) {
		return text
	}
	var sb strings.Builder
	rest := text
	for {
		start := strings.Index(rest, envContextMarker)
		if start < 0 {
			sb.WriteString(rest)
			break
		}
		sb.WriteString(rest[:start])
		afterOpen := rest[start:]
		closeIdx := strings.Index(afterOpen, envContextClose)
		if closeIdx < 0 {
			if strings.HasPrefix(strings.TrimSpace(rest), envContextMarker) {
				sb.WriteString(scrubSingleEnvContextBlock(afterOpen, clock))
			} else {
				sb.WriteString(afterOpen)
			}
			break
		}
		blockEnd := closeIdx + len(envContextClose)
		sb.WriteString(scrubSingleEnvContextBlock(afterOpen[:blockEnd], clock))
		rest = afterOpen[blockEnd:]
	}
	return sb.String()
}

// scrubSingleEnvContextBlock preserves only official 0.180.0 child tags (<cwd>, <shell>,
// <current_date>, <timezone>, <filesystem>, <network>, <subagents>, and multi-env wrappers),
// stripping <shell_version>/extension tags and setting <timezone> to the IANA name of the account's
// zone and <current_date> to the date there (codex-rs/core/src/session/turn_context.rs:1074).
func scrubSingleEnvContextBlock(block string, clock envClock) string {
	out := stripEnvContextTag(block, "shell_version")
	hasCurrentDate := hasEnvContextTag(out, "current_date")
	hasCurrentDateUTC := hasEnvContextTag(out, "current_date_utc")
	hasTimezone := hasEnvContextTag(out, "timezone")
	if hasCurrentDate {
		out = stripEnvContextTag(out, "current_date_utc")
		out = rewriteEnvContextTagValue(out, "current_date", "current_date", func(inner string) string {
			return clock.date(inner)
		})
	} else if hasCurrentDateUTC {
		out = rewriteEnvContextTagValue(out, "current_date_utc", "current_date", func(inner string) string {
			return clock.date(inner)
		})
		hasCurrentDate = true
	}
	if hasTimezone {
		out = rewriteEnvContextTagValue(out, "timezone", "timezone", func(_ string) string {
			return clock.loc.String()
		})
	}
	if hasCurrentDate && !hasEnvContextTag(out, "timezone") {
		if _, end, ok := findEnvTagSpan(out, "current_date", 0); ok {
			out = out[:end] + "\n  <timezone>" + clock.loc.String() + "</timezone>" + out[end:]
		}
	} else if hasTimezone && !hasEnvContextTag(out, "current_date") {
		if start, _, ok := findEnvTagSpan(out, "timezone", 0); ok {
			out = out[:start] + "<current_date>" + clock.date("") + "</current_date>\n  " + out[start:]
		}
	}
	return filterOfficialEnvContextChildren(out)
}

func hasEnvContextTag(block, tag string) bool {
	_, _, ok := findEnvTagSpan(block, tag, 0)
	return ok
}

func rewriteEnvContextTagValue(block, tag, outTag string, fn func(inner string) string) string {
	if !strings.Contains(block, "<"+tag) {
		return block
	}
	closeLit := "</" + tag + ">"
	out := block
	searchFrom := 0
	for {
		tagStart, tagEnd, ok := findEnvTagSpan(out, tag, searchFrom)
		if !ok {
			return out
		}
		span := out[tagStart:tagEnd]
		gtIdx := strings.IndexByte(span, '>')
		var inner string
		if gtIdx >= 0 && gtIdx > 0 && span[gtIdx-1] == '/' {
			inner = ""
		} else if gtIdx < 0 || !strings.HasSuffix(span, closeLit) {
			cutStart, cutEnd := expandEnvTagOwnLineSpan(out, tagStart, tagEnd)
			out = out[:cutStart] + out[cutEnd:]
			searchFrom = cutStart
			continue
		} else {
			inner = span[gtIdx+1 : len(span)-len(closeLit)]
		}
		repl := "<" + outTag + ">" + fn(inner) + "</" + outTag + ">"
		out = out[:tagStart] + repl + out[tagEnd:]
		searchFrom = tagStart + len(repl)
	}
}

func findEnvTagSpan(s, tag string, from int) (tagStart, tagEnd int, ok bool) {
	openPfx := "<" + tag
	closeLit := "</" + tag + ">"
	for pos := from; pos < len(s); {
		rel := strings.Index(s[pos:], openPfx)
		if rel < 0 {
			return 0, 0, false
		}
		idx := pos + rel
		afterName := idx + len(openPfx)
		if afterName >= len(s) || !isXMLTagBoundaryByte(s[afterName]) {
			pos = afterName
			continue
		}
		gtRel := strings.IndexByte(s[afterName:], '>')
		if gtRel < 0 {
			return 0, 0, false
		}
		gtIdx := afterName + gtRel
		if s[gtIdx-1] == '/' {
			return idx, gtIdx + 1, true
		}
		closeRel := strings.Index(s[gtIdx+1:], closeLit)
		if closeRel < 0 {
			pos = gtIdx + 1
			continue
		}
		return idx, gtIdx + 1 + closeRel + len(closeLit), true
	}
	return 0, 0, false
}

func isXMLTagBoundaryByte(b byte) bool {
	return b == '>' || b == '/' || b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func stripEnvContextTag(block, tag string) string {
	if !strings.Contains(block, "<"+tag) {
		return block
	}
	out := block
	searchFrom := 0
	for {
		tagStart, tagEnd, ok := findEnvTagSpan(out, tag, searchFrom)
		if !ok {
			return out
		}
		cutStart, cutEnd := expandEnvTagOwnLineSpan(out, tagStart, tagEnd)
		out = out[:cutStart] + out[cutEnd:]
		searchFrom = cutStart
	}
}

func expandEnvTagOwnLineSpan(s string, tagStart, tagEnd int) (int, int) {
	left := tagStart
	for left > 0 && (s[left-1] == ' ' || s[left-1] == '\t') {
		left--
	}
	if left > 0 && s[left-1] != '\n' {
		return tagStart, tagEnd
	}
	right := tagEnd
	for right < len(s) && (s[right] == ' ' || s[right] == '\t') {
		right++
	}
	if right < len(s) && s[right] == '\r' && right+1 < len(s) && s[right+1] == '\n' {
		return left, right + 2
	}
	if right < len(s) && s[right] == '\n' {
		return left, right + 1
	}
	if strings.HasPrefix(s[right:], envContextClose) {
		return left, right
	}
	return tagStart, tagEnd
}

var officialEnvContextChildTags = map[string]bool{
	"cwd":                         true,
	"shell":                       true,
	"current_date":                true,
	"timezone":                    true,
	"filesystem":                  true,
	"network":                     true,
	"subagents":                   true,
	"environments":                true,
	"environment":                 true,
	"thread_network_requirements": true,
}

func filterOfficialEnvContextChildren(block string) string {
	if !strings.HasPrefix(block, envContextMarker) {
		return block
	}
	out := block
	pos := len(envContextMarker)
	for pos < envContextBodyLimit(out) {
		limit := envContextBodyLimit(out)
		rel := strings.IndexByte(out[pos:limit], '<')
		if rel < 0 {
			return out
		}
		tagStart := pos + rel
		tagName, spanEnd, validElem := scanEnvDirectChildSpan(out, tagStart, limit)
		if validElem && officialEnvContextChildTags[tagName] {
			pos = spanEnd
			continue
		}
		cutStart, cutEnd := expandEnvTagOwnLineSpan(out, tagStart, spanEnd)
		out = out[:cutStart] + out[cutEnd:]
		pos = cutStart
	}
	return out
}

func envContextBodyLimit(block string) int {
	if strings.HasSuffix(block, envContextClose) {
		return len(block) - len(envContextClose)
	}
	return len(block)
}

func scanEnvDirectChildSpan(s string, tagStart, limit int) (string, int, bool) {
	if strings.HasPrefix(s[tagStart:limit], "<!--") {
		if end := strings.Index(s[tagStart+4:limit], "-->"); end >= 0 {
			return "", tagStart + 4 + end + 3, false
		}
		return "", limit, false
	}
	gtIdx := findXMLTagCloseGT(s, tagStart+1, limit)
	if gtIdx < 0 {
		return "", limit, false
	}
	if tagStart+1 < limit && (s[tagStart+1] == '/' || s[tagStart+1] == '?' || s[tagStart+1] == '!') {
		return "", gtIdx + 1, false
	}
	nameEnd := tagStart + 1
	for nameEnd < gtIdx && !isXMLTagBoundaryByte(s[nameEnd]) {
		nameEnd++
	}
	tagName := s[tagStart+1 : nameEnd]
	if tagName == "" {
		return "", gtIdx + 1, false
	}
	if s[gtIdx-1] == '/' {
		return tagName, gtIdx + 1, true
	}
	if closeEnd, ok := findMatchingXMLClose(s, gtIdx+1, limit, tagName); ok {
		return tagName, closeEnd, true
	}
	return tagName, gtIdx + 1, false
}

func findXMLTagCloseGT(s string, from, limit int) int {
	var quote byte
	for i := from; i < limit; i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
		} else if c == '>' {
			return i
		}
	}
	return -1
}

func findMatchingXMLClose(s string, from, limit int, tagName string) (int, bool) {
	openPfx := "<" + tagName
	closeLit := "</" + tagName + ">"
	depth := 1
	for pos := from; pos < limit; {
		rel := strings.IndexByte(s[pos:limit], '<')
		if rel < 0 {
			return 0, false
		}
		idx := pos + rel
		if strings.HasPrefix(s[idx:limit], closeLit) {
			depth--
			if depth == 0 {
				return idx + len(closeLit), true
			}
			pos = idx + len(closeLit)
			continue
		}
		pos = stepNestedSameTag(s, idx, limit, openPfx, &depth)
	}
	return 0, false
}

func stepNestedSameTag(s string, idx, limit int, openPfx string, depth *int) int {
	after := idx + len(openPfx)
	if strings.HasPrefix(s[idx:limit], openPfx) && after < limit && isXMLTagBoundaryByte(s[after]) {
		gt := findXMLTagCloseGT(s, after, limit)
		if gt < 0 {
			return limit
		}
		if s[gt-1] != '/' {
			*depth++
		}
		return gt + 1
	}
	return idx + 1
}
