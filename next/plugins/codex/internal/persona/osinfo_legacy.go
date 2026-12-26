package persona

import (
	"os"
	"runtime"
	"slices"
	"strings"
)

var osReleaseTypes = map[string]string{
	"almalinux": "AlmaLinux", "alpaquita": "Alpaquita Linux", "alpine": "Alpine Linux",
	"altlinux": "ALT Linux", "amzn": "Amazon Linux AMI", "aosc": "AOSC OS",
	"arch": "Arch Linux", "archarm": "Arch Linux", "artix": "Artix Linux",
	"bluefin": "Bluefin", "cachyos": "CachyOS Linux", "centos": "CentOS",
	"elementary": "Elementary OS", "fedora": "Fedora", "instantos": "instantOS",
	"kali": "Kali Linux", "manjaro-arm": "Manjaro", "linuxmint": "Linux Mint",
	"mariner": "Mariner", "nixos": "NixOS", "nobara": "Nobara Linux", "Uos": "UOS",
	"opencloudos": "OpenCloudOS", "openEuler": "EulerOS", "ol": "Oracle Linux",
	"opensuse": "openSUSE", "opensuse-leap": "openSUSE", "opensuse-microos": "openSUSE",
	"opensuse-tumbleweed": "openSUSE", "pika": "PikaOS", "rhel": "Red Hat Enterprise Linux",
	"rocky": "Rocky Linux", "sled": "SUSE Linux Enterprise Server",
	"sles": "SUSE Linux Enterprise Server", "sles_sap": "SUSE Linux Enterprise Server",
	"ubuntu": "Ubuntu", "ultramarine": "Ultramarine Linux", "void": "Void Linux", "zorin": "Zorin OS",
}

var lsbReleaseTypes = map[string]string{
	"Alpaquita": "Alpaquita Linux", "ALT": "ALT Linux", "Amazon": "Amazon Linux AMI",
	"AmazonAMI": "Amazon Linux AMI", "AOSC": "AOSC OS", "Arch": "Arch Linux",
	"Artix": "Artix Linux", "Bluefin": "Bluefin", "cachyos": "CachyOS Linux",
	"CentOS": "CentOS", "Elementary": "Elementary OS", "EndeavourOS": "EndeavourOS",
	"Fedora": "Fedora", "Garuda": "Garuda Linux", "Gentoo": "Gentoo Linux",
	"Kali": "Kali Linux", "Linuxmint": "Linux Mint", "MaboxLinux": "Mabox",
	"ManjaroLinux": "Manjaro", "Manjaro-ARM": "Manjaro", "Mariner": "Mariner",
	"NixOS": "NixOS", "NobaraLinux": "Nobara Linux", "Uos": "UOS",
	"OpenCloudOS": "OpenCloudOS", "openEuler": "EulerOS", "openSUSE": "openSUSE",
	"OracleServer": "Oracle Linux", "Pika": "PikaOS", "Pop": "Pop!_OS",
	"Raspbian": "Raspberry Pi OS", "RedHatEnterprise": "Red Hat Enterprise Linux",
	"RedHatEnterpriseServer": "Red Hat Enterprise Linux", "Solus": "Solus",
	"SUSE": "SUSE Linux Enterprise Server", "Ubuntu": "Ubuntu",
	"UltramarineLinux": "Ultramarine Linux", "VoidLinux": "Void Linux", "Zorin": "Zorin OS",
}

func debianOrRaspbian(rpi bool) string {
	if rpi {
		return "Raspberry Pi OS"
	}
	return "Debian"
}

// OSInfoFromLSBReleaseFile parses /etc/lsb-release purely from file content.
func OSInfoFromLSBReleaseFile(content string, rpi bool) (string, bool) {
	dist, ok := osInfoKeyValue(content, "DISTRIB_ID")
	if !ok || dist == "" || dist == "ALT" {
		return "", false
	}
	var typ string
	switch dist {
	case "Debian":
		typ = debianOrRaspbian(rpi)
	case "Fedora":
		typ = "Fedora"
	default:
		knownType, known := lsbReleaseTypes[dist]
		if !known {
			return "", false
		}
		typ = knownType
	}
	ver := "Unknown"
	if v, vok := osInfoKeyValue(content, "DISTRIB_RELEASE"); vok && v != "" && !strings.HasPrefix(v, ".") && !strings.HasSuffix(v, ".") {
		if v == "rolling" {
			ver = "Rolling Release"
		} else {
			ver = OSInfoVersion(v)
		}
	}
	return typ + " " + ver, true
}

// OSInfoFromReleaseFiles reproduces os_info linux/file_release.rs plus pure-file
// /etc/lsb-release parsing so zero subprocesses are ever spawned.
func OSInfoFromReleaseFiles(read func(path string) (string, bool), rpi bool) (string, bool) {
	if lsb, ok := read("/etc/lsb-release"); ok {
		if lbl, matched := OSInfoFromLSBReleaseFile(lsb, rpi); matched {
			return lbl, true
		}
	}
	formatLabel := func(typ, ver string, ok bool) string {
		if !ok {
			return typ + " Unknown"
		}
		return typ + " " + OSInfoVersion(ver)
	}
	if c, ok := read("/etc/os-release"); ok {
		if id, ok := osInfoKeyValue(c, "ID"); ok {
			typ, known := osReleaseTypes[id]
			if id == "debian" {
				typ, known = debianOrRaspbian(rpi), true
			}
			if known {
				v, vok := osInfoKeyValue(c, "VERSION_ID")
				return formatLabel(typ, v, vok), true
			}
		}
	}
	for _, f := range []struct{ path, typ, prefix string }{
		{"/etc/mariner-release", "Mariner", "CBL-Mariner"},
		{"/etc/centos-release", "CentOS", "release"},
		{"/etc/fedora-release", "Fedora", "release"},
		{"/etc/alpine-release", "Alpine Linux", ""},
		{"/etc/redhat-release", "Red Hat Enterprise Linux", "release"},
	} {
		c, ok := read(f.path)
		if !ok {
			continue
		}
		if f.prefix == "" {
			return formatLabel(f.typ, strings.TrimSpace(c), true), true
		}
		v, vok := osInfoPrefixedVersion(c, f.prefix)
		return formatLabel(f.typ, v, vok), true
	}
	return "", false
}

var (
	legacyDefaultVersions    = []string{"0.172.0", "0.173.0", "0.174.0"}
	legacyTUIDefaultVersions = []string{"0.174.0", "0.175.0", "0.177.3"}
)

var legacyDefaultUserAgents = func() map[string]bool {
	term := DetectTerminalFrom(os.LookupEnv)
	if term == "unknown" {
		term = DefaultPresetTerminalForGOOS(runtime.GOOS)
	}
	arch := OfficialArch()
	legacyOS := legacyHostOSLabel()
	hostOS := DetectHostOSLabel()
	m := make(map[string]bool, len(legacyDefaultVersions)+len(legacyTUIDefaultVersions))
	for _, v := range legacyDefaultVersions {
		m[SanitizeUserAgentASCII(LegacyOriginator+"/"+v+" ("+legacyOS+"; "+arch+") "+term)] = true
	}
	for _, v := range legacyTUIDefaultVersions {
		m[SanitizeUserAgentASCII(TUIOriginator+"/"+v+" ("+hostOS+"; "+arch+") "+term+" ("+TUIOriginator+"; "+v+")")] = true
	}
	return m
}()

// IsLegacyDefaultUserAgent reports whether ua equals one of the plugin's former
// host-generated default User-Agent strings (CONTRACTS §36.4).
func IsLegacyDefaultUserAgent(ua string) bool {
	return legacyDefaultUserAgents[strings.TrimSpace(ua)]
}

// LegacyDefaultUserAgents returns a sorted snapshot of recognized legacy default User-Agents.
func LegacyDefaultUserAgents() []string {
	out := make([]string, 0, len(legacyDefaultUserAgents))
	for ua := range legacyDefaultUserAgents {
		out = append(out, ua)
	}
	slices.Sort(out)
	return out
}

func legacyLinuxOSRelease(content string) string {
	var id, name, versionID string
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val := strings.TrimSpace(strings.Trim(strings.TrimSpace(v), `"'`))
		switch strings.TrimSpace(k) {
		case "ID":
			id = strings.ToLower(val)
		case "NAME":
			name = val
		case "VERSION_ID":
			versionID = val
		}
	}
	distro := legacyDistroLabels[id]
	if distro == "" && strings.HasPrefix(id, "opensuse") {
		distro = "openSUSE"
	}
	if distro == "" && name != "" {
		distro = strings.TrimSpace(strings.TrimSuffix(name, " GNU/Linux"))
	}
	if distro == "" {
		return ""
	}
	if versionID == "" {
		versionID = "rolling"
	}
	return distro + " " + versionID
}

var legacyDistroLabels = map[string]string{
	"ubuntu": "Ubuntu", "debian": "Debian", "alpine": "Alpine Linux",
	"arch": "Arch Linux", "fedora": "Fedora", "centos": "CentOS",
	"rhel": "Red Hat Enterprise Linux", "rocky": "Rocky Linux",
	"almalinux": "AlmaLinux", "nixos": "NixOS",
}
