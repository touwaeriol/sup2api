package persona

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"strings"
)

// LinuxOnlyUserAgentMessage is the bilingual fieldcheck validation message
// enforcing Linux-only User-Agent headers aligned with the bundled Linux OpenSSL TLS 1.3 fingerprint.
const LinuxOnlyUserAgentMessage = "the system in the User-Agent's parentheses must be Linux or a Linux distribution, e.g. (Ubuntu 24.4.0; x86_64): the plugin's TLS fingerprint is the official Linux build's, a macOS/Windows (or unrecognized) system would contradict it / User-Agent 括号里的系统必须是 Linux 或 Linux 发行版，例如 (Ubuntu 24.4.0; x86_64)：插件的 TLS 指纹固定为官方 Linux 版，macOS/Windows（或无法识别的）系统会与之矛盾"

const linuxPresetHMACKey = "sup2api:codex:linux-tui-preset:v1"

var (
	newAccountLinuxDistros = [...]string{
		"Ubuntu 24.4.0",
		"Ubuntu 22.4.0",
		"Debian 12.0.0",
		"Debian 13.0.0",
		"Fedora 41.0.0",
		"Arch Linux Unknown",
	}
	newAccountLinuxTerminals = [...]string{
		"xterm-256color",
		"tmux-256color",
		"Alacritty",
		"kitty",
		"WezTerm/20240203-110809-5046fc22",
	}
)

// NewAccountLinuxUserAgents returns a copy of all official Linux codex-tui
// User-Agent combinations eligible for deterministic new-account diversification.
func NewAccountLinuxUserAgents() []string {
	out := make([]string, 0, len(newAccountLinuxDistros)*len(newAccountLinuxTerminals))
	for _, distro := range newAccountLinuxDistros {
		for _, term := range newAccountLinuxTerminals {
			out = append(out, FormatCodexUserAgent(DefaultOriginator, distro, "x86_64", term))
		}
	}
	return out
}

// DeterministicLinuxUserAgent deterministically selects an official Linux
// codex-tui User-Agent from installationID via HMAC-SHA256, falling back to
// DefaultUserAgent when installationID is empty.
func DeterministicLinuxUserAgent(installationID string) string {
	norm := strings.ToLower(strings.TrimSpace(installationID))
	if norm == "" {
		return DefaultUserAgent
	}
	mac := hmac.New(sha256.New, []byte(linuxPresetHMACKey))
	_, _ = mac.Write([]byte(norm))
	sum := mac.Sum(nil)
	total := uint64(len(newAccountLinuxDistros) * len(newAccountLinuxTerminals))
	idx := binary.BigEndian.Uint64(sum[:8]) % total
	distroIdx := idx / uint64(len(newAccountLinuxTerminals))
	termIdx := idx % uint64(len(newAccountLinuxTerminals))
	return FormatCodexUserAgent(
		DefaultOriginator,
		newAccountLinuxDistros[distroIdx],
		"x86_64",
		newAccountLinuxTerminals[termIdx],
	)
}
