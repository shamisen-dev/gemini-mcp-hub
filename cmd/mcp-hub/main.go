package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gemini-mcp-hub/internal/admin"
	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
	"gemini-mcp-hub/internal/sandbox"
	"gemini-mcp-hub/internal/security"
	"gemini-mcp-hub/internal/tools"
	"gemini-mcp-hub/internal/tray"
	"gemini-mcp-hub/internal/tunnel"
)

func main() {
	exePath, _ := os.Executable()
	baseDir := filepath.Dir(exePath)
	cfgPath := filepath.Join(baseDir, "config.json")
	if envCfg := os.Getenv("GEMINI_MCP_CONFIG"); envCfg != "" {
		cfgPath = envCfg
	}

	if len(os.Args) > 1 {
		attachParentConsole()
		switch strings.ToLower(os.Args[1]) {
		case "version", "--version", "-v":
			fmt.Printf("%s %s (Go Native Single-Binary)\n", mcp.ServerName, mcp.ServerVersion)
			return
		case "status", "doctor":
			runDoctor(cfgPath)
			return
		case "logs":
			runPrintLogs(cfgPath)
			return
		}
	}

	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load config %s: %v\n", cfgPath, err)
		os.Exit(1)
	}
	cfg := cfgMgr.Get()

	log, err := logger.New(cfg.LogDir, cfg.LogLevel, cfg.LogMaxSizeMB, cfg.LogMaxBackups, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to initialize logger in %s: %v\n", cfg.LogDir, err)
		os.Exit(1)
	}
	defer log.Close()

	log.Info("boot", "Starting Gemini MCP Hub", map[string]any{
		"version":  mcp.ServerVersion,
		"pid":      os.Getpid(),
		"config":   cfgMgr.Path(),
		"logDir":   cfg.LogDir,
		"endpoint": cfg.MaskedEndpointURL(),
	})

	if cfg.PreventSleep {
		tools.SetPreventSleep(true)
		defer tools.SetPreventSleep(false)
		log.Info("boot", "System sleep prevention enabled")
	}

	if u := cfg.PermanentEndpointURL(); u != "" {
		_ = os.WriteFile(filepath.Join(cfgMgr.DataDir(), "permanent-public-url.txt"), []byte(u), 0o600)
	}

	guard := security.NewGuard(cfgMgr)
	mediaStore := media.NewStore(cfgMgr, log, guard)
	sandboxMgr := sandbox.New(log)
	defer sandboxMgr.Close()
	mcpSrv := mcp.NewServer(cfgMgr, log, guard)
	defer mcpSrv.Close()
	mcpSrv.SetMediaHandler(mediaStore)
	bundle := tools.NewBundle(cfgMgr, log, guard)
	bundle.SetMediaStore(mediaStore)
	bundle.SetSandboxManager(sandboxMgr)
	bundle.RegisterAll(mcpSrv)
	defer bundle.Shutdown()

	tun := tunnel.New(cfgMgr, log)
	mcpSrv.SetHealthExtras(func() map[string]any {
		return map[string]any{"tunnel": tun.Status()}
	})

	mcpAddr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	mcpLn, err := net.Listen("tcp", mcpAddr)
	if err != nil {
		// If already running (e.g. user double-clicked exe again), open the existing dashboard gracefully.
		existingAdmin := fmt.Sprintf("http://127.0.0.1:%d", cfg.AdminPort)
		client := &http.Client{Timeout: 800 * time.Millisecond}
		if resp, herr := client.Get(existingAdmin + "/api/status"); herr == nil {
			resp.Body.Close()
			admin.OpenBrowser(existingAdmin)
			return
		}
		log.Error("boot", "Failed to bind MCP HTTP port", map[string]any{"addr": mcpAddr, "error": err.Error()})
		fmt.Fprintf(os.Stderr, "Failed to bind %s: %v\n", mcpAddr, err)
		os.Exit(1)
	}
	mcpHTTP := &http.Server{
		Handler:           mcpSrv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	adminAddr := fmt.Sprintf("127.0.0.1:%d", cfg.AdminPort)
	adminSrv := admin.New(cfgMgr, log, guard, mcpSrv, tun, mediaStore, sandboxMgr)
	adminSrv.SetTaskProvider(bundle)
	adminSrv.SetWorkflowUIProvider(bundle)
	adminLn, err := net.Listen("tcp", adminAddr)
	if err != nil {
		log.Warn("boot", "Failed to bind Admin UI port (continuing without Admin UI)", map[string]any{"addr": adminAddr, "error": err.Error()})
	}
	var adminHTTP *http.Server
	if adminLn != nil {
		adminHTTP = &http.Server{
			Handler:           adminSrv.Handler(),
			ReadHeaderTimeout: 15 * time.Second,
		}
		go func() {
			log.Info("admin", "Local Admin & Log Viewer listening", map[string]any{"url": "http://" + adminAddr})
			if err := adminHTTP.Serve(adminLn); err != nil && err != http.ErrServerClosed {
				log.Error("admin", "Admin HTTP server error", map[string]any{"error": err.Error()})
			}
		}()
		// On first run (relay not yet configured), auto-open the Setup Wizard in the user's browser.
		if cfg.RelayBaseURL == "" || cfg.RelayAdminToken == "" {
			go func() {
				time.Sleep(350 * time.Millisecond)
				admin.OpenBrowser("http://" + adminAddr)
			}()
		}
	}

	go func() {
		log.Info("mcp", "MCP Streamable HTTP server listening", map[string]any{
			"addr":      mcpAddr,
			"toolCount": mcpSrv.ToolCount(),
		})
		if err := mcpHTTP.Serve(mcpLn); err != nil && err != http.ErrServerClosed {
			log.Error("mcp", "MCP HTTP server error", map[string]any{"error": err.Error()})
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tun.Run(ctx)

	quitCh := make(chan struct{}, 1)
	textLogPath, _ := log.LogFiles()
	trayIcon := tray.Start(tray.Callbacks{
		DataDir:     cfgMgr.DataDir(),
		AdminURL:    "http://" + adminAddr,
		LogFilePath: textLogPath,
		IsReadOnly:  func() bool { return cfgMgr.Get().ReadOnlyMode },
		ToggleReadOnly: func() {
			_ = cfgMgr.Update(func(c *config.Config) {
				c.ReadOnlyMode = !c.ReadOnlyMode
			})
			log.Warn("tray", "Toggled readOnlyMode from system tray", map[string]any{"readOnlyMode": cfgMgr.Get().ReadOnlyMode})
		},
		OnQuit: func() {
			select {
			case quitCh <- struct{}{}:
			default:
			}
		},
	})
	defer trayIcon.Stop()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		log.Info("boot", "Shutting down gracefully", map[string]any{"signal": sig.String()})
	case <-quitCh:
		log.Info("boot", "Shutting down via System Tray quit")
	}
	cancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	_ = mcpHTTP.Shutdown(shutCtx)
	if adminHTTP != nil {
		_ = adminHTTP.Shutdown(shutCtx)
	}
}

func runDoctor(cfgPath string) {
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		fmt.Printf("[FAIL] Config: %v\n", err)
		os.Exit(1)
	}
	cfg := cfgMgr.Get()
	client := &http.Client{Timeout: 5 * time.Second}

	localURL := fmt.Sprintf("http://%s:%d/health", cfg.Host, cfg.Port)
	if resp, err := client.Get(localURL); err == nil {
		defer resp.Body.Close()
		var data map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&data)
		fmt.Printf("[OK]   Local MCP (%s): HTTP %d | version=%v | tools=%v\n", localURL, resp.StatusCode, data["version"], data["toolCount"])
	} else {
		fmt.Printf("[FAIL] Local MCP (%s): %v\n", localURL, err)
	}

	if cfg.RelayBaseURL != "" {
		remURL := cfg.RelayBaseURL + "/health"
		if resp, err := client.Get(remURL); err == nil {
			defer resp.Body.Close()
			fmt.Printf("[OK]   Remote Cloudflare Relay (%s): HTTP %d\n", remURL, resp.StatusCode)
		} else {
			fmt.Printf("[FAIL] Remote Cloudflare Relay (%s): %v\n", remURL, err)
		}
	}
	fmt.Printf("[INFO] Admin & Logs UI: http://127.0.0.1:%d\n", cfg.AdminPort)
	fmt.Printf("[INFO] Log File: %s\n", filepath.Join(cfg.LogDir, "mcp-hub.log"))
}

func runPrintLogs(cfgPath string) {
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Config error: %v\n", err)
		os.Exit(1)
	}
	logFile := filepath.Join(cfgMgr.Get().LogDir, "mcp-hub.log")
	b, err := os.ReadFile(logFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Cannot read %s: %v\n", logFile, err)
		os.Exit(1)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	start := 0
	if len(lines) > 50 {
		start = len(lines) - 50
	}
	for _, l := range lines[start:] {
		fmt.Println(l)
	}
}
