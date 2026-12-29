package tools

import (
	"testing"

	"gemini-mcp-hub/internal/config"
)

func TestValidateBrowserURLBlocksPrivate(t *testing.T) {
	bundle, _ := newTestBundle(t)
	blocked := []string{
		"http://127.0.0.1:28791/",
		"http://localhost:11434/",
		"http://192.168.1.1/",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/",
		"file:///C:/Windows/win.ini",
		"javascript:alert(1)",
		"chrome://settings",
		"",
	}
	for _, u := range blocked {
		if err := bundle.validateBrowserURL(u); err == nil {
			t.Errorf("expected %q to be blocked", u)
		}
	}
	allowed := []string{
		"http://93.184.216.34/",
		"http://8.8.8.8/",
		"about:blank",
	}
	for _, u := range allowed {
		if err := bundle.validateBrowserURL(u); err != nil {
			t.Errorf("expected %q to be allowed, got %v", u, err)
		}
	}
}

func TestValidateBrowserURLWhitelist(t *testing.T) {
	bundle, _ := newTestBundle(t)
	if err := bundle.validateBrowserURL("http://127.0.0.1:3000/"); err == nil {
		t.Fatal("expected loopback blocked by default")
	}
	if err := bundle.cfgMgr.Update(func(c *config.Config) {
		c.BrowserAllowedHosts = []string{"127.0.0.1:3000"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := bundle.validateBrowserURL("http://127.0.0.1:3000/"); err != nil {
		t.Fatalf("expected whitelisted loopback allowed: %v", err)
	}
	if err := bundle.validateBrowserURL("http://127.0.0.1:3001/"); err == nil {
		t.Fatal("expected non-whitelisted port still blocked")
	}
}
