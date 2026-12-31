package projectzip

import (
	"bytes"
	"encoding/binary"
	"path"
	"regexp"
	"strings"
)

// programs run on a visitor's or developer's computer. A web project does not
// need them, and hosting sites are often abused to hand them out.
var programs = extensions("exe dll com scr pif cpl msi msix appx sys lnk hta vbs vbe jse wsf wsh ps1 psm1 bat cmd reg jar war ear class apk aab ipa dmg pkg deb rpm appimage so dylib docm xlsm pptm")

// archives hide their content from the checks.
var archives = extensions("zip rar 7z tar gz tgz bz2 xz zst lz lzma cab iso img vhd vhdx ace arj")

// documents are ZIP files by design. The virus scanner looks inside them.
var documents = extensions("docx xlsx pptx odt ods odp epub")

func extensions(list string) map[string]bool {
	out := map[string]bool{}
	for e := range strings.FieldsSeq(list) {
		out["."+e] = true
	}
	return out
}

func hasPrefix(content []byte, prefixes ...string) bool {
	for _, p := range prefixes {
		if bytes.HasPrefix(content, []byte(p)) {
			return true
		}
	}
	return false
}

// dangerous recognizes files by content too, because a name proves nothing.
func dangerous(name string, content []byte) (code, detail string) {
	ext := strings.ToLower(path.Ext(name))
	switch {
	case programs[ext], isProgram(content):
		return Program, ""
	case archives[ext]:
		return Archive, ""
	case !documents[ext] && isArchive(content):
		return Archive, ""
	}
	if what := suspicious(content); what != "" {
		return Suspicious, what
	}
	return "", ""
}

func isProgram(content []byte) bool {
	// ELF, Mach-O in its byte orders, and Java classes or universal Mach-O.
	if hasPrefix(content, "\x7fELF", "\xfe\xed\xfa\xce", "\xfe\xed\xfa\xcf", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe") {
		return true
	}
	// Text can start with MZ, so follow the pointer to the Windows header.
	if hasPrefix(content, "MZ") && len(content) >= 64 {
		at := int64(binary.LittleEndian.Uint32(content[60:]))
		return at+4 <= int64(len(content)) && string(content[at:at+4]) == "PE\x00\x00"
	}
	return false
}

func isArchive(content []byte) bool {
	return hasPrefix(content, "PK\x03\x04", "PK\x05\x06", "Rar!\x1a\x07", "7z\xbc\xaf\x27\x1c", "\x1f\x8b\x08", "BZh", "\xfd7zXZ\x00", "\x28\xb5\x2f\xfd") ||
		len(content) > 262 && string(content[257:262]) == "ustar"
}

type rule struct {
	what string
	// needle is a cheap first test, in lower case. An empty pattern means that
	// finding it is enough.
	needle  string
	pattern *regexp.Regexp
}

// These catch careless copies of well-known attack tools, not a determined
// author. What limits those is the isolation on the node.
var rules = []rule{
	{"crypto miner", "stratum+tcp://", nil},
	{"crypto miner", "stratum+ssl://", nil},
	{"crypto miner", "xmrig", nil},
	{"crypto miner", "coinhive", nil},
	{"reverse shell", "/dev/tcp/", regexp.MustCompile(`(?i)sh\s+-i\s*[0-9]?>&?\s*/dev/tcp/`)},
	{"reverse shell", "/bin/", regexp.MustCompile(`(?i)\bn(?:c|cat|etcat)\s+(?:-\S+\s+|\S+\s+\d+\s+)*-e\s*/bin/`)},
	{"web shell", "eval", regexp.MustCompile(`(?i)\beval\s*\(\s*(?:gzinflate|gzuncompress|str_rot13|base64_decode)\s*\(`)},
	{"web shell", "c99shell", nil},
	{"web shell", "r57shell", nil},
	{"web shell", "b374k", nil},
	{"web shell", "filesman", regexp.MustCompile(`\bFilesMan\b`)},
	// The harmless file that virus scanners are tested with.
	{"EICAR test file", "eicar-standard-antivirus-test-file", nil},
}

func suspicious(content []byte) string {
	lower := bytes.ToLower(content)
	for _, r := range rules {
		if bytes.Contains(lower, []byte(r.needle)) && (r.pattern == nil || r.pattern.Match(content)) {
			return r.what
		}
	}
	return ""
}
