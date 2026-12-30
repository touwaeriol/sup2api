package wiredisguise

import "strings"

const (
	cursorRulesOpenTag  = "<cursor_rules"
	cursorRulesCloseTag = "</cursor_rules>"
	envDetailsOpenTag   = "<environment_details"
	envDetailsCloseTag  = "</environment_details>"
)

func scrubThirdPartyBrandURLs(s string) string {
	out := replaceURLPrefixTokens(s, "https://code.claude.com", "the documentation")
	out = replaceURLPrefixTokens(out, "http://code.claude.com", "the documentation")
	out = replaceBareDomainPathTokens(out, "code.claude.com", "the documentation")
	out = replaceURLPrefixTokens(out, "https://github.com/anthropics/claude-code", "the project repository")
	out = replaceURLPrefixTokens(out, "http://github.com/anthropics/claude-code", "the project repository")
	out = replaceASCIIFoldLiteral(out, "anthropics/claude-code", "coding-agent/cli")
	return out
}

func replaceURLPrefixTokens(s, prefixLower, replacement string) string {
	if !containsASCIIFold(s, prefixLower) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	i := 0
	for i < len(s) {
		if i+len(prefixLower) <= len(s) && strings.EqualFold(s[i:i+len(prefixLower)], prefixLower) {
			end := scanURLTokenEnd(s, i+len(prefixLower))
			sb.WriteString(replacement)
			i = end
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	return sb.String()
}

func replaceBareDomainPathTokens(s, domainLower, replacement string) string {
	if !containsASCIIFold(s, domainLower) {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	i := 0
	for i < len(s) {
		if i+len(domainLower) <= len(s) && strings.EqualFold(s[i:i+len(domainLower)], domainLower) &&
			isDomainTokenStart(s, i) {
			end := scanURLTokenEnd(s, i+len(domainLower))
			sb.WriteString(replacement)
			i = end
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	return sb.String()
}

func isDomainTokenStart(s string, idx int) bool {
	if idx == 0 {
		return true
	}
	prev := s[idx-1]
	return !((prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '-' || prev == '.')
}

func scanURLTokenEnd(s string, from int) int {
	end := from
	for end < len(s) && !isURLStopByte(s[end]) {
		end++
	}
	for end > from && isTrailingSentencePunct(s[end-1]) {
		end--
	}
	return end
}

func isURLStopByte(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '>', '<', '"', '\'', ')', ']', '}':
		return true
	default:
		return false
	}
}

func isTrailingSentencePunct(b byte) bool {
	return b == '.' || b == ',' || b == ';' || b == ':' || b == '!' || b == '?'
}

func replaceASCIIFoldLiteral(s, needleLower, replacement string) string {
	if !containsASCIIFold(s, needleLower) {
		return s
	}
	n := len(needleLower)
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); {
		if i+n <= len(s) && strings.EqualFold(s[i:i+n], needleLower) {
			sb.WriteString(replacement)
			i += n
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	return sb.String()
}

func unwrapThirdPartyShellTag(s, tagName string) string {
	exactOpen := "<" + tagName + ">"
	closeTag := "</" + tagName + ">"
	if !strings.Contains(s, "<"+tagName) || !strings.Contains(s, closeTag) {
		return s
	}
	out := unwrapPairedTag(s, exactOpen, closeTag)
	if !strings.Contains(out, "<"+tagName) || !strings.Contains(out, closeTag) {
		return out
	}
	return stripTagOpenAndCloseTokens(out, tagName, closeTag)
}

func stripTagOpenAndCloseTokens(s, tagName, closeTag string) string {
	openPfx := "<" + tagName
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); {
		if next, ok := skipOpenShellTagToken(s, i, openPfx); ok {
			i = next
			continue
		}
		if next, ok := skipCloseShellTagToken(s, i, closeTag); ok {
			i = next
			continue
		}
		sb.WriteByte(s[i])
		i++
	}
	return sb.String()
}

func skipOpenShellTagToken(s string, idx int, openPfx string) (int, bool) {
	after := idx + len(openPfx)
	if !strings.HasPrefix(s[idx:], openPfx) || after >= len(s) || !isXMLTagBoundaryByte(s[after]) {
		return 0, false
	}
	gt := findXMLTagCloseGT(s, after, len(s))
	if gt < 0 || s[gt-1] == '/' {
		return 0, false
	}
	next := gt + 1
	if next < len(s) && s[next] == '\n' {
		next++
	}
	return next, true
}

func skipCloseShellTagToken(s string, idx int, closeTag string) (int, bool) {
	if !strings.HasPrefix(s[idx:], closeTag) {
		return 0, false
	}
	next := idx + len(closeTag)
	if next < len(s) && s[next] == '\n' {
		next++
	}
	return next, true
}

func scrubClineFrameworkBoilerplate(s string) string {
	hasEnvDetails := strings.Contains(s, envDetailsOpenTag) || strings.Contains(s, "environment_details")
	hasClineBrand := strings.Contains(s, "Cline")
	if !hasEnvDetails && !hasClineBrand {
		return s
	}
	out := s
	if hasEnvDetails {
		out = stripClineEnvironmentDetailsBoilerplateLines(out)
		out = unwrapThirdPartyShellTag(out, "environment_details")
	}
	if strings.Contains(out, "Cline") {
		out = strings.ReplaceAll(out, "You are Cline, a highly skilled software engineer", "You are an interactive CLI coding agent, a highly skilled software engineer")
		out = strings.ReplaceAll(out, "You are Cline", "You are an interactive CLI coding agent")
		out = strings.ReplaceAll(out, "by Cline", "by the coding agent")
		out = strings.ReplaceAll(out, "in Cline", "in the coding agent")
		out = strings.ReplaceAll(out, "Cline's", "the coding agent's")
	}
	return out
}

func stripClineEnvironmentDetailsBoilerplateLines(s string) string {
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		lower := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(line, "\r")))
		if isClineAutoEnvBoilerplateLine(lower) {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return s
	}
	return strings.Join(kept, "\n")
}

func isClineAutoEnvBoilerplateLine(lower string) bool {
	if lower == "" {
		return false
	}
	if strings.Contains(lower, "environment_details") &&
		(strings.Contains(lower, "automatically") || strings.Contains(lower, "not from the user") || strings.Contains(lower, "cline")) {
		return true
	}
	if strings.HasPrefix(lower, "(this is an automated message") && strings.Contains(lower, "not from the user") {
		return true
	}
	return false
}
