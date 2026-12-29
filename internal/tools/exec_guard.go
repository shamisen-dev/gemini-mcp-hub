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

// shellInjectionChars blocks chaining, piping, redirection, and subshell expansion
// when evaluating whether a command qualifies for the safe command whitelist.
var shellMetaBlockRe = regexp.MustCompile("[\r\n;|&><`]|\\$\\(|\\$\\{|@\\(")

// dangerousFlagInSafeCmd blocks flags that turn otherwise safe tools (like go test or git)
// into arbitrary code executors or file writers.
var dangerousFlagInSafeCmd = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\s-exec\b`),
	regexp.MustCompile(`(?i)\s--exec-path\b`),
	regexp.MustCompile(`(?i)^git\s+-c\s`),
	regexp.MustCompile(`(?i)\s--upload-pack\b`),
	regexp.MustCompile(`(?i)\s--output(=|\s)`),
	regexp.MustCompile(`(?i)^go\s+test\b[^\n]*\s-o(\s|=)`),
}

// IsSafeWhitelistedCommand checks if a single command strictly matches an approved
// safe prefix (e.g. "git status", "go test") with zero shell chaining or dangerous flags.
func IsSafeWhitelistedCommand(command string, whitelist []string) (bool, string) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" || len(whitelist) == 0 {
		return false, ""
	}
	if shellMetaBlockRe.MatchString(trimmed) {
		return false, ""
	}
	if len(matchDangerousCommand(trimmed)) > 0 {
		return false, ""
	}
	for _, re := range dangerousFlagInSafeCmd {
		if re.MatchString(trimmed) {
			return false, ""
		}
	}
	normCmd := strings.Join(strings.Fields(trimmed), " ")
	lowCmd := strings.ToLower(normCmd)

	for _, rawRule := range whitelist {
		rule := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(rawRule)), " "))
		if rule == "" {
			continue
		}
		if lowCmd == rule || strings.HasPrefix(lowCmd, rule+" ") {
			return true, rule
		}
	}
	return false, ""
}

// IsReadOnlySafeCommand returns true when the matched whitelist rule is strictly
// observational (cannot mutate workspace files even during test execution).
func IsReadOnlySafeCommand(matchedRule string) bool {
	switch strings.ToLower(strings.TrimSpace(matchedRule)) {
	case "git status", "git diff", "git log", "git show", "git branch", "git rev-parse", "go version", "go list":
		return true
	}
	return false
}
