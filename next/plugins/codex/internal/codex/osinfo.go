package codex

import (
	"strconv"
	"strings"
)

// The `({os_type} {os_version}; …)` segment of the official User-Agent comes
// from the os_info crate (3.14.0 in the Cargo.lock of codex-rs rust-v0.178.0,
// as in rust-v0.174.0): `os_info::get()` formats `Type` with its Display names and `Version` as
// `major.minor.patch` whenever the release string has at most three numeric
// dot-separated parts (Debian `VERSION_ID="13"` -> `13.0.0`, Ubuntu `24.04`
// -> `24.4.0`, macOS `15.3` -> `15.3.0`), the raw string otherwise, and
// `Unknown` when there is none. The helpers here reproduce that.

// osInfoVersion is os_info's `Version::from_string` followed by Display.
func osInfoVersion(s string) string {
	if s == "" {
		return "Unknown"
	}
	if major, minor, patch, ok := osInfoParseVersion(s); ok {
		return strconv.FormatUint(major, 10) + "." + strconv.FormatUint(minor, 10) + "." + strconv.FormatUint(patch, 10)
	}
	return s
}

// osInfoParseVersion is os_info's `parse_version`: Rust's
// `split_terminator('.')` over the trimmed string, missing parts are zero,
// a fourth part makes it no version.
func osInfoParseVersion(s string) (major, minor, patch uint64, ok bool) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) > 0 && parts[len(parts)-1] == "" { // split_terminator drops one trailing empty piece
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 || len(parts) > 3 {
		return 0, 0, 0, false
	}
	nums := [3]uint64{}
	for i, p := range parts {
		// Rust's u64 parse: ASCII digits with one optional leading '+'.
		digits := strings.TrimPrefix(p, "+")
		n, err := strconv.ParseUint(digits, 10, 64)
		if err != nil || digits == "" || digits[0] < '0' || digits[0] > '9' {
			return 0, 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], nums[2], true
}

// osInfoKeyValue is os_info's `Matcher::KeyValue`: the first line starting
// with `KEY=`, value trimmed of quotes and whitespace.
func osInfoKeyValue(content, key string) (string, bool) {
	prefix := key + "="
	for _, line := range osInfoLines(content) {
		if strings.HasPrefix(line, prefix) {
			return strings.Trim(line[len(prefix):], "\" \t\r\n\v\f"), true
		}
	}
	return "", false
}

func osInfoLines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// osInfoPrefixedWord is os_info's `Matcher::PrefixedWord`.
func osInfoPrefixedWord(s, prefix string) (string, bool) {
	i := strings.Index(s, prefix)
	if i < 0 {
		return "", false
	}
	rest := strings.TrimLeft(s[i+len(prefix):], " \t\r\n\v\f")
	if end := strings.IndexAny(rest, " \t\r\n\v\f"); end >= 0 {
		rest = rest[:end]
	}
	return rest, true
}

// osInfoPrefixedVersion is os_info's `Matcher::PrefixedVersion`.
func osInfoPrefixedVersion(s, prefix string) (string, bool) {
	w, ok := osInfoPrefixedWord(s, prefix)
	if !ok || strings.HasPrefix(w, ".") || strings.HasSuffix(w, ".") {
		return "", false
	}
	return w, true
}

// osReleaseTypes maps os-release `ID` to os_info's Display name
// (linux/file_release.rs + os_type.rs). "debian" is resolved by the caller
// (Raspberry Pi OS when /etc/rpi-issue exists).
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

// lsbReleaseTypes maps `lsb_release -a` "Distributor ID:" to os_info's
// Display name (linux/lsb_release.rs). "Debian" is resolved by the caller.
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

// osInfoFromLSBRelease is os_info's linux/lsb_release.rs over the stdout of
// `lsb_release -a`; ok is false when os_info would fall through to the
// release files. (Its "ALT Linux" key is a two-word id PrefixedWord can never
// produce, so "ALT" above never matches either; kept for the record.)
func osInfoFromLSBRelease(out string, rpi bool) (string, bool) {
	dist, _ := osInfoPrefixedWord(out, "Distributor ID:")
	var typ string
	switch dist {
	case "Debian":
		typ = debianOrRaspbian(rpi)
	case "Fedora": // "Fedora Linux" is unreachable through PrefixedWord as well
		typ = "Fedora"
	case "ALT":
		return "", false
	default:
		t, ok := lsbReleaseTypes[dist]
		if !ok {
			return "", false
		}
		typ = t
	}
	ver := "Unknown"
	if v, ok := osInfoPrefixedVersion(out, "Release:"); ok {
		if v == "rolling" {
			ver = "Rolling Release"
		} else {
			ver = osInfoVersion(v)
		}
	}
	return typ + " " + ver, true
}

// osInfoFromReleaseFiles is os_info's linux/file_release.rs: read(path)
// returns a file's content, ok false when it is missing or unreadable (both
// skip to the next file).
func osInfoFromReleaseFiles(read func(path string) (string, bool), rpi bool) (string, bool) {
	label := func(typ, ver string, ok bool) string {
		if !ok {
			return typ + " Unknown"
		}
		return typ + " " + osInfoVersion(ver)
	}
	if c, ok := read("/etc/os-release"); ok {
		if id, ok := osInfoKeyValue(c, "ID"); ok {
			typ, known := osReleaseTypes[id]
			if id == "debian" {
				typ, known = debianOrRaspbian(rpi), true
			}
			if known {
				v, ok := osInfoKeyValue(c, "VERSION_ID")
				return label(typ, v, ok), true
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
			return label(f.typ, strings.TrimSpace(c), true), true
		}
		v, ok := osInfoPrefixedVersion(c, f.prefix)
		return label(f.typ, v, ok), true
	}
	return "", false
}

// macOSLabel is os_info's macOS result: "Mac OS" and the ProductVersion
// through `Version::from_string`.
func macOSLabel(productVersion string) string {
	return "Mac OS " + osInfoVersion(productVersion)
}
