package persona

import (
	"crypto/sha256"
	"encoding/binary"
	"strings"
)

// linuxPresetOSLabels are os_info 3.14.0 labels of the distributions spread across 30 official Linux CLI identities.
// The first distribution + first terminal matches the "Linux · CLI" preset of the console.
var linuxPresetOSLabels = []string{
	"Ubuntu 24.4.0",
	"Ubuntu 22.4.0",
	"Debian 12.0.0",
	"Debian 13.0.0",
	"Fedora 41.0.0",
	"Arch Linux Unknown",
}

// linuxPresetTerminals are official terminal-detection tokens paired with linuxPresetOSLabels (6 x 5 = 30 presets).
var linuxPresetTerminals = []string{
	"xterm-256color",
	"tmux-256color",
	"vscode/1.105.1",
	"Alacritty",
	"WezTerm/20240203-110809-5046fc22",
}

// DefaultLinuxClientIdentity returns the official Linux CLI identity an account gets when nobody chose an explicit one.
// The same installationID always gets the same identity; an empty installationID returns index 0 (Ubuntu 24.4.0 + xterm-256color).
func DefaultLinuxClientIdentity(installationID string) (originator, userAgent string) {
	total := len(linuxPresetOSLabels) * len(linuxPresetTerminals)
	idx := 0
	if id := strings.TrimSpace(installationID); id != "" {
		sum := sha256.Sum256([]byte(id))
		idx = int(binary.BigEndian.Uint64(sum[:8]) % uint64(total))
	}
	osLabel := linuxPresetOSLabels[idx/len(linuxPresetTerminals)]
	term := linuxPresetTerminals[idx%len(linuxPresetTerminals)]
	return TUIOriginator, FormatCodexUserAgent(TUIOriginator, osLabel, "x86_64", term)
}
