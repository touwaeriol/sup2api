package wiredisguise

import "strings"

const envContextClose = "</environment_context>"

var envContextStripTags = [...]string{
	"shell_version",
	"timezone",
	"current_date_utc",
	"current_date",
}

func scrubEnvironmentContextBlocks(text string) string {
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
				sb.WriteString(scrubSingleEnvContextBlock(afterOpen))
			} else {
				sb.WriteString(afterOpen)
			}
			break
		}
		blockEnd := closeIdx + len(envContextClose)
		sb.WriteString(scrubSingleEnvContextBlock(afterOpen[:blockEnd]))
		rest = afterOpen[blockEnd:]
	}
	return sb.String()
}

func scrubSingleEnvContextBlock(block string) string {
	out := block
	for _, tag := range envContextStripTags {
		out = stripEnvContextTag(out, tag)
	}
	return out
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
