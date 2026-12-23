package security

import (
	"path/filepath"
	"testing"

	"gemini-mcp-hub/internal/config"
)

func TestIsSensitivePath(t *testing.T) {
	cases := map[string]bool{
		"c:/users/x/.ssh":                                                      true,
		"c:/users/x/.ssh/id_rsa":                                               true,
		"c:/users/x/project/.sshnotes":                                         false,
		"c:/users/x/.aws/credentials":                                          true,
		"c:/users/x/.docker/config.json":                                       true,
		"c:/users/x/app/.gemini/oauth_creds.json":                              true,
		"c:/users/x/appdata/local/google/chrome/user data/default/login data":  true,
		"c:/users/x/appdata/local/google/chrome/user data/profile 1/cookies":   true,
		"c:/users/x/appdata/local/google/chrome/user data/default/preferences": false,
		"c:/users/x/.config/google-chrome/default/login data":                  true,
		"c:/users/x/.config/microsoft-edge/default/cookies":                    true,
		"c:/users/x/project/login data":                                        false,
		"c:/users/x/appdata/local/mozilla/firefox/profiles.ini":                false,
		"c:/users/x/appdata/local/mozilla/firefox/abc/logins.json":             true,
	}
	for p, want := range cases {
		if got := isSensitivePath(p); got != want {
			t.Fatalf("isSensitivePath(%q)=%v want %v", p, got, want)
		}
	}
}

func TestResolvePathBlocksSensitiveAndAllowsWorkspace(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	g := NewGuard(cfgMgr)
	workspace := filepath.Join(dir, "workspace")
	if _, err := g.ResolvePath(filepath.Join(workspace, ".ssh", "id_rsa"), false); err == nil {
		t.Fatal("expected .ssh path to be blocked")
	}
	if _, err := g.ResolvePath(filepath.Join(workspace, "note.txt"), true); err != nil {
		t.Fatalf("expected workspace file to be allowed: %v", err)
	}
}
