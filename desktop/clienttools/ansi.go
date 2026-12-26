package clienttools

import (
	"regexp"
	"strings"
)

const (
	// ShellStderrLinePrefix tags stderr lines inside live/preview shell output so the UI
	// can render standard error lines in soft danger red without altering the wire schema.
	ShellStderrLinePrefix = "[stderr] "
)

var (
	// CSI: ESC [ params intermediates final
	reANSICSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	// OSC: ESC ] ... (BEL or ST)
	reANSIOSC = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	// DCS / SOS / PM / APC strings terminated by ST
	reANSIDCS = regexp.MustCompile(`\x1b[PX^_][^\x1b]*\x1b\\`)
	// Charset selection (ESC ( B, ESC ) 0, etc.)
	reANSICharset = regexp.MustCompile(`\x1b[()*+\-./][0-9A-Za-z]`)
	// Remaining 2-byte ESC sequences
	reANSITwoByte = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// StripANSI removes ANSI CSI/OSC/DCS/charset escape sequences and collapses standalone
// carriage-return ('\r') progress-bar overwrites while preserving UTF-8 text and newlines.
func StripANSI(s string) string {
	if s == "" {
		return ""
	}
	if strings.IndexByte(s, 0x1b) >= 0 {
		s = reANSIOSC.ReplaceAllString(s, "")
		s = reANSIDCS.ReplaceAllString(s, "")
		s = reANSICSI.ReplaceAllString(s, "")
		s = reANSICharset.ReplaceAllString(s, "")
		s = reANSITwoByte.ReplaceAllString(s, "")
	}

	// Normalize CRLF -> LF, then resolve standalone '\r' overwrites per line.
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", "\n")
		if strings.IndexByte(s, '\r') >= 0 {
			lines := strings.Split(s, "\n")
			for i, line := range lines {
				if idx := strings.LastIndexByte(line, '\r'); idx >= 0 {
					// If the line ends with a trailing '\r' (e.g. "progress 50%\r"),
					// keep the last non-empty segment before trailing '\r's.
					segs := strings.Split(line, "\r")
					chosen := ""
					for j := len(segs) - 1; j >= 0; j-- {
						if segs[j] != "" {
							chosen = segs[j]
							break
						}
					}
					lines[i] = chosen
				}
			}
			s = strings.Join(lines, "\n")
		}
	}

	// Strip stray C0 control characters (except \n and \t).
	hasCtrl := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\n' && c != '\t') || c == 0x7f {
			hasCtrl = true
			break
		}
	}
	if !hasCtrl {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 0x20 && c != '\n' && c != '\t') || c == 0x7f {
			continue
		}
		sb.WriteByte(c)
	}
	return sb.String()
}
