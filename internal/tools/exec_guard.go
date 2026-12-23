package tools

import (
	"fmt"
	"regexp"
	"strings"
)

type dangerPattern struct {
	Name string
	Re   *regexp.Regexp
}

// shellDangerPatterns are destructive command/code signatures that require an
// explicit confirm=true retry after user approval. Patterns are intentionally
// broad: false positives only cost one extra confirmation round.
var shellDangerPatterns = []dangerPattern{
	{"rm -rf", regexp.MustCompile(`(?i)\brm\s+(-[a-z]*r[a-z]*f[a-z]*|-[a-z]*f[a-z]*r[a-z]*)\b`)},
	{"rm -r -f", regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*\s+-[a-z]*f[a-z]*\b|\brm\s+-[a-z]*f[a-z]*\s+-[a-z]*r[a-z]*\b`)},
	{"Remove-Item -Recurse", regexp.MustCompile(`(?i)\bremove-item\b[^\n]*\s-recurse\b`)},
	{"cmd recursive delete", regexp.MustCompile(`(?i)\b(rd|rmdir)\s+/s\b|\bdel\s+/[sq]`)},
	{"disk format", regexp.MustCompile(`(?i)\bformat\s+[a-z]:`)},
	{"diskpart", regexp.MustCompile(`(?i)\bdiskpart\b`)},
	{"reg delete", regexp.MustCompile(`(?i)\breg\s+delete\b`)},
	{"netsh", regexp.MustCompile(`(?i)\bnetsh\b`)},
	{"Set-ExecutionPolicy", regexp.MustCompile(`(?i)\bset-executionpolicy\b`)},
	{"download piped to interpreter", regexp.MustCompile(`(?i)\b(curl|wget|irm|invoke-webrequest|iwr)\b[^\n|]*\|\s*(iex|invoke-expression|bash|sh|powershell)\b`)},
	{"Invoke-Expression", regexp.MustCompile(`(?i)\b(invoke-expression|iex)\b`)},
	{"shutdown/restart", regexp.MustCompile(`(?i)\b(shutdown|restart-computer|stop-computer)\b`)},
	{"taskkill /f", regexp.MustCompile(`(?i)\btaskkill\b[^\n]*/f\b`)},
	{"user/group change", regexp.MustCompile(`(?i)\b(net\s+user|net\s+localgroup|new-localuser|add-localgroupmember)\b`)},
	{"bcdedit", regexp.MustCompile(`(?i)\bbcdedit\b`)},
	{"vssadmin", regexp.MustCompile(`(?i)\bvssadmin\b`)},
	{"schtasks delete", regexp.MustCompile(`(?i)\bschtasks\b[^\n]*\s/delete\b`)},
	{"Defender change", regexp.MustCompile(`(?i)\bset-mppreference\b`)},
	{"ACL change", regexp.MustCompile(`(?i)\bicacls\b[^\n]*\s/grant\b`)},
	{"takeown", regexp.MustCompile(`(?i)\btakeown\b`)},
	{"cipher wipe", regexp.MustCompile(`(?i)\bcipher\b[^\n]*/w\b`)},
	{"mkfs", regexp.MustCompile(`(?i)\bmkfs\b`)},
	{"dd", regexp.MustCompile(`(?i)\bdd\s+if=`)},
	{"registry Run persistence", regexp.MustCompile(`(?i)\breg\s+add\b[^\n]*\\run\b`)},
	{"shutil.rmtree", regexp.MustCompile(`(?i)\bshutil\.rmtree\b`)},
	{"fs.rmSync recursive", regexp.MustCompile(`(?i)\brmSync\s*\([^\n]*recursive`)},
}

// matchDangerousCommand returns the names of all destructive patterns matched
// in text, without duplicates, in declaration order.
func matchDangerousCommand(text string) []string {
	var hits []string
	seen := map[string]bool{}
	for _, p := range shellDangerPatterns {
		if p.Re.MatchString(text) && !seen[p.Name] {
			seen[p.Name] = true
			hits = append(hits, p.Name)
		}
	}
	return hits
}

// confirmDangerousCommand enforces a server-side second step for destructive
// command patterns: the first call is refused with needs_confirmation, and the
// caller must retry with confirm=true after the user approves.
func (b *Bundle) confirmDangerousCommand(tool, text string, args map[string]any) error {
	hits := matchDangerousCommand(text)
	if len(hits) == 0 {
		return nil
	}
	if boolArg(args, "confirm", false) {
		return nil
	}
	return fmt.Errorf("[needs_confirmation] %s matched dangerous pattern(s): %s. The command was NOT executed. Ask the user to approve it explicitly, then call %s again with confirm=true.", tool, strings.Join(hits, ", "), tool)
}
