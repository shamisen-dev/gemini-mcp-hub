package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/tray"
)

type agentTask struct {
	ID         string `json:"id"`
	Prompt     string `json:"prompt"`
	Cwd        string `json:"cwd"`
	Model      string `json:"model,omitempty"`
	Status     string `json:"status"` // running, done, failed, cancelled
	ExitCode   int    `json:"exitCode"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Output     string `json:"output"`
	Error      string `json:"error,omitempty"`

	mu     sync.Mutex
	buf    bytes.Buffer
	cancel context.CancelFunc
	doneCh chan struct{}
}

func (t *agentTask) snapshot() map[string]any {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := truncateTailRunes(t.buf.String(), 16000, "")
	return map[string]any{
		"id":         t.ID,
		"status":     t.Status,
		"cwd":        t.Cwd,
		"model":      t.Model,
		"exitCode":   t.ExitCode,
		"startedAt":  t.StartedAt,
		"finishedAt": t.FinishedAt,
		"output":     out,
		"error":      t.Error,
	}
}

func (b *Bundle) registerAgentAndLogTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "dispatch_antigravity",
		Description: "Dispatch complex multi-file coding or research tasks to local Antigravity CLI (agy.exe) in the background or synchronously. Actions: start, status, wait, list, cancel.",
		InputSchema: schemaObj(map[string]any{
			"action":   schemaStr("One of: start, status, wait, list, cancel (default 'start')"),
			"prompt":   schemaStr("Task prompt for Antigravity (for start)"),
			"cwd":      schemaStr("Workspace directory (for start)"),
			"model":    schemaStr("Optional Antigravity model ID"),
			"task_id":  schemaStr("Task ID (for status/wait/cancel)"),
			"wait_sec": schemaInt("Seconds to wait for completion (for start/wait, default 0 for async start, 30 for wait)"),
		}, nil),
		Annotations: writeAnnot("派发任务到本地 Antigravity CLI"),
		Handler:     b.handleDispatchAntigravity,
	})

	s.Register(&mcp.ToolDef{
		Name:        "hub_logs",
		Description: "Inspect recent MCP hub logs, error traces, and per-tool performance metrics for troubleshooting.",
		InputSchema: schemaObj(map[string]any{
			"level":    schemaStr("Filter level: ALL, INFO, WARN, ERROR (default ALL)"),
			"contains": schemaStr("Optional substring filter"),
			"limit":    schemaInt("Number of recent log entries (default 50, max 200)"),
		}, nil),
		Annotations: readOnlyAnnot("查看 Hub 日志与指标"),
		Handler:     b.handleHubLogs,
	})
}

func (b *Bundle) handleDispatchAntigravity(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strArg(args, "action", "start"))
	switch action {
	case "list":
		b.taskMu.Lock()
		var list []map[string]any
		for _, t := range b.tasks {
			list = append(list, t.snapshot())
		}
		b.taskMu.Unlock()
		sort.Slice(list, func(i, j int) bool {
			return fmt.Sprint(list[i]["startedAt"]) > fmt.Sprint(list[j]["startedAt"])
		})
		return mcp.JSONResult(map[string]any{"count": len(list), "tasks": list}), nil

	case "status":
		id := strArg(args, "task_id", "")
		b.taskMu.Lock()
		t, ok := b.tasks[id]
		b.taskMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("task not found: %s", id)
		}
		return mcp.JSONResult(t.snapshot()), nil

	case "wait":
		id := strArg(args, "task_id", "")
		waitSec := intArg(args, "wait_sec", 30)
		if waitSec < 1 {
			waitSec = 30
		}
		if waitSec > 180 {
			waitSec = 180
		}
		b.taskMu.Lock()
		t, ok := b.tasks[id]
		b.taskMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("task not found: %s", id)
		}
		select {
		case <-t.doneCh:
		case <-time.After(time.Duration(waitSec) * time.Second):
		case <-ctx.Done():
		}
		return mcp.JSONResult(t.snapshot()), nil

	case "cancel":
		id := strArg(args, "task_id", "")
		b.taskMu.Lock()
		t, ok := b.tasks[id]
		b.taskMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("task not found: %s", id)
		}
		if t.cancel != nil {
			t.cancel()
		}
		t.mu.Lock()
		if t.Status == "running" {
			t.Status = "cancelled"
			t.FinishedAt = time.Now().Format(time.RFC3339)
		}
		t.mu.Unlock()
		return mcp.JSONResult(t.snapshot()), nil

	case "start":
		cfg := b.cfgMgr.Get()
		if cfg.ReadOnlyMode || cfg.DisableShell {
			return nil, errors.New("dispatch_antigravity is disabled by security policy")
		}
		prompt := strings.TrimSpace(strArg(args, "prompt", ""))
		if prompt == "" {
			return nil, errors.New("prompt is required")
		}
		cwd, err := b.guard.ResolvePath(strArg(args, "cwd", cfg.DefaultWorkspaceDir), false)
		if err != nil {
			return nil, err
		}
		agyBin := cfg.AgyPath
		if agyBin == "" {
			agyBin = "agy"
		}
		if _, err := os.Stat(agyBin); err != nil {
			if p, err2 := exec.LookPath("agy"); err2 == nil {
				agyBin = p
			} else {
				return nil, fmt.Errorf("Antigravity CLI (agy.exe) not found at %s", agyBin)
			}
		}

		model := strings.TrimSpace(strArg(args, "model", cfg.AgyDefaultModel))
		cmdArgs := []string{"-p", prompt}
		if model != "" {
			cmdArgs = append(cmdArgs, "--model", model)
		}

		tctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		cmd := exec.CommandContext(tctx, agyBin, cmdArgs...)
		cmd.Dir = cwd
		hideWindow(cmd)

		id := fmt.Sprintf("agy-%s-%04d", time.Now().Format("150405"), nextUniqueSeq()%10000)
		task := &agentTask{
			ID:        id,
			Prompt:    prompt,
			Cwd:       cwd,
			Model:     model,
			Status:    "running",
			StartedAt: time.Now().Format(time.RFC3339),
			cancel:    cancel,
			doneCh:    make(chan struct{}),
		}

		cmd.Stdout = &lockedWriter{mu: &task.mu, buf: &task.buf}
		cmd.Stderr = &lockedWriter{mu: &task.mu, buf: &task.buf}

		if err := cmd.Start(); err != nil {
			cancel()
			return nil, fmt.Errorf("failed to start agy.exe: %w", err)
		}

		b.taskMu.Lock()
		b.tasks[id] = task
		b.pruneOldTasksLocked()
		b.taskMu.Unlock()

		b.log.Info("agent", "Started Antigravity async task", map[string]any{"task_id": id, "cwd": cwd})

		go func() {
			defer close(task.doneCh)
			defer cancel()
			err := cmd.Wait()
			task.mu.Lock()
			defer task.mu.Unlock()
			task.FinishedAt = time.Now().Format(time.RFC3339)
			if task.Status == "cancelled" {
				return
			}
			notify := !b.cfgMgr.Get().DisableNotifications
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					task.ExitCode = ee.ExitCode()
				} else {
					task.ExitCode = -1
				}
				task.Status = "failed"
				task.Error = err.Error()
				b.log.Warn("agent", "Antigravity task failed", map[string]any{"task_id": id, "exit": task.ExitCode})
				if notify {
					tray.ShowBalloon("Antigravity 任务失败", fmt.Sprintf("任务 %s 退出码 %d", id, task.ExitCode), 0x00000003)
				}
			} else {
				task.Status = "done"
				task.ExitCode = 0
				b.log.Info("agent", "Antigravity task completed", map[string]any{"task_id": id})
				if notify {
					tray.ShowBalloon("Antigravity 任务完成", fmt.Sprintf("任务 %s 已执行完毕", id), 0x00000001)
				}
			}
		}()

		waitSec := intArg(args, "wait_sec", 0)
		if waitSec > 0 {
			if waitSec > 120 {
				waitSec = 120
			}
			select {
			case <-task.doneCh:
			case <-time.After(time.Duration(waitSec) * time.Second):
			case <-ctx.Done():
			}
		}
		return mcp.JSONResult(task.snapshot()), nil

	default:
		return nil, fmt.Errorf("unknown dispatch_antigravity action: %s", action)
	}
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (lw *lockedWriter) Write(p []byte) (int, error) {
	lw.mu.Lock()
	defer lw.mu.Unlock()
	return lw.buf.Write(p)
}

func (b *Bundle) pruneOldTasksLocked() {
	if len(b.tasks) <= 30 {
		return
	}
	type pair struct {
		id string
		ts string
	}
	var finished []pair
	for id, t := range b.tasks {
		t.mu.Lock()
		st, fin := t.Status, t.FinishedAt
		t.mu.Unlock()
		if st != "running" {
			finished = append(finished, pair{id: id, ts: fin})
		}
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].ts < finished[j].ts })
	for len(b.tasks) > 30 && len(finished) > 0 {
		delete(b.tasks, finished[0].id)
		finished = finished[1:]
	}
}

func (b *Bundle) handleHubLogs(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	level := strArg(args, "level", "ALL")
	contains := strArg(args, "contains", "")
	limit := intArg(args, "limit", 50)
	if limit > 200 {
		limit = 200
	}
	textPath, jsonlPath := b.log.LogFiles()
	entries := b.log.Recent(level, contains, limit)
	var metrics []mcp.ToolMetric
	if b.server != nil {
		metrics = b.server.MetricsSnapshot()
	}
	return mcp.JSONResult(map[string]any{
		"textLogFile":  textPath,
		"jsonlLogFile": jsonlPath,
		"count":        len(entries),
		"logs":         entries,
		"toolMetrics":  metrics,
	}), nil
}
