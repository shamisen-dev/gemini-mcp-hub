package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/tray"
)

type shellJob struct {
	id         string
	label      string
	cwd        string
	pid        int
	status     string // running, done, failed, timed_out, killed
	exitCode   int
	startedAt  time.Time
	finishedAt time.Time
	cleanupFn  func()

	mu     sync.Mutex
	stdout bytes.Buffer
	stderr bytes.Buffer
	doneCh chan struct{}
}

func (j *shellJob) kill() {
	j.mu.Lock()
	st := j.status
	pid := j.pid
	if st == "running" {
		j.status = "killed"
		j.exitCode = -1
		j.finishedAt = time.Now()
	}
	j.mu.Unlock()
	if st == "running" && pid > 0 {
		killTree(pid)
	}
}

func (j *shellJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := truncateTailRunes(j.stdout.String(), 16000, "...(truncated)\n")
	errStr := truncateTailRunes(j.stderr.String(), 8000, "...(truncated)\n")
	dur := time.Since(j.startedAt).Milliseconds()
	if !j.finishedAt.IsZero() {
		dur = j.finishedAt.Sub(j.startedAt).Milliseconds()
	}
	m := map[string]any{
		"ok":         j.status == "done" || j.status == "running",
		"job_id":     j.id,
		"label":      j.label,
		"status":     j.status,
		"exitCode":   j.exitCode,
		"durationMs": dur,
		"cwd":        j.cwd,
		"stdout":     out,
		"stderr":     errStr,
	}
	if j.status == "running" {
		m["hint"] = "Job is running silently in background (never blocks or times out). Call job_status(job_id, wait_sec=20) to wait for completion."
	}
	return m
}

type termSession struct {
	id       string
	shell    string
	cwd      string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	mu       sync.Mutex
	lines    chan string
	closed   bool
	busy     bool
	created  time.Time
	lastUsed time.Time
}

func (ts *termSession) close() {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.closed {
		return
	}
	ts.closed = true
	if ts.stdin != nil {
		_ = ts.stdin.Close()
	}
	if ts.cmd != nil && ts.cmd.Process != nil {
		killTree(ts.cmd.Process.Pid)
	}
}

func (b *Bundle) registerExecTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "run_shell",
		Description: "Run a silent background-capable PowerShell or cmd command with UTF-8 output. Finishes synchronously if completed within wait_sec (default 25s); if longer, automatically switches to silent background and returns job_id (never hits 60s cloud timeout — check via job_status).",
		InputSchema: schemaObj(map[string]any{
			"command":     schemaStr("Command or script to execute"),
			"shell":       schemaStr("Shell: 'powershell' (default) or 'cmd'"),
			"cwd":         schemaStr("Working directory (defaults to workspace)"),
			"wait_sec":    schemaInt("Seconds to wait synchronously before auto-backgrounding (default 25, max 45; set 0 for immediate background)"),
			"timeout_sec": schemaInt("Hard total timeout in seconds (default 300, max 1800)"),
			"confirm":     schemaBool("Set true ONLY after the user explicitly approves a command that matched a dangerous pattern (otherwise the call is refused with needs_confirmation)"),
		}, []string{"command"}),
		Annotations: writeAnnot("运行 Shell 命令（自动后台）"),
		Handler:     b.handleRunShell,
	})

	s.Register(&mcp.ToolDef{
		Name:        "job_status",
		Description: "Check, wait for, list, or kill silent background jobs started by run_shell / run_script. Actions: status (default, with optional wait_sec up to 35s), list, kill.",
		InputSchema: schemaObj(map[string]any{
			"action":   schemaStr("One of: status, list, kill (default 'status')"),
			"job_id":   schemaStr("Job ID returned by run_shell / run_script"),
			"wait_sec": schemaInt("Seconds to wait for job completion before returning (default 20, max 35)"),
		}, nil),
		Annotations: readOnlyAnnot("查看或等待后台 Shell/脚本任务"),
		Handler:     b.handleJobStatus,
	})

	s.Register(&mcp.ToolDef{
		Name:        "terminal_session",
		Description: "Manage persistent stateful UTF-8 PowerShell sessions that preserve directory and variables across turns. Actions: start, exec, list, close.",
		InputSchema: schemaObj(map[string]any{
			"action":      schemaStr("One of: start, exec, list, close"),
			"session_id":  schemaStr("Session ID (for exec/close)"),
			"command":     schemaStr("Command to run inside session (for exec)"),
			"cwd":         schemaStr("Initial working directory (for start)"),
			"timeout_sec": schemaInt("Timeout in seconds for exec (default 60)"),
			"confirm":     schemaBool("Set true ONLY after the user explicitly approves a command that matched a dangerous pattern (otherwise the call is refused with needs_confirmation)"),
		}, []string{"action"}),
		Annotations: writeAnnot("持久终端会话"),
		Handler:     b.handleTerminalSession,
	})

	s.Register(&mcp.ToolDef{
		Name:        "run_script",
		Description: "Execute an inline Python or Node.js script silently without shell quoting issues. Auto-backgrounds after wait_sec (default 25s) returning job_id so long scripts never time out.",
		InputSchema: schemaObj(map[string]any{
			"runtime":     schemaStr("'python' or 'node'"),
			"code":        schemaStr("Script source code to execute"),
			"cwd":         schemaStr("Working directory (defaults to workspace)"),
			"wait_sec":    schemaInt("Seconds to wait synchronously before auto-backgrounding (default 25, max 45; 0 = immediate background)"),
			"timeout_sec": schemaInt("Hard total timeout in seconds (default 300, max 1800)"),
			"confirm":     schemaBool("Set true ONLY after the user explicitly approves a script that matched a dangerous pattern (otherwise the call is refused with needs_confirmation)"),
		}, []string{"runtime", "code"}),
		Annotations: writeAnnot("运行 Python/Node.js 脚本（自动后台）"),
		Handler:     b.handleRunScript,
	})

	s.Register(&mcp.ToolDef{
		Name:        "system_inspect",
		Description: "Fast local system inspection: OS, CPU, RAM, disks, toolchains (node/python/git/go/agy), and listening TCP ports.",
		InputSchema: schemaObj(map[string]any{
			"include_ports": schemaBool("Include listening TCP ports (default true)"),
		}, nil),
		Annotations: readOnlyAnnot("检查本机系统与工具链"),
		Handler:     b.handleSystemInspect,
	})

	s.Register(&mcp.ToolDef{
		Name:        "manage_process",
		Description: "List processes/ports (with optional port/filter), start a detached background or visible GUI process (with optional show_window, log_file capture, and wait_port readiness/crash check), or kill a process tree by PID.",
		InputSchema: schemaObj(map[string]any{
			"action":      schemaStr("One of: list, ports, start, kill"),
			"filter":      schemaStr("Substring filter for process name (list) or address/port/pid (ports)"),
			"port":        schemaInt("Exact TCP port number filter (for ports)"),
			"pid":         schemaInt("Process ID to kill (for kill)"),
			"command":     schemaStr("Executable path or command (for start)"),
			"args": map[string]any{
				"type":        "array",
				"description": "Arguments array (for start)",
				"items":       map[string]any{"type": "string"},
			},
			"cwd":         schemaStr("Working directory (for start)"),
			"show_window": schemaBool("For start: show visible GUI window instead of hiding it (default false; set true for GUI apps like notepad.exe)"),
			"log_file":    schemaStr("For start: optional file path to capture combined stdout/stderr logs"),
			"wait_port":   schemaInt("For start: optional local TCP port to wait for readiness (detects immediate startup crashes too)"),
			"wait_ms":     schemaInt("For start: max milliseconds to wait for wait_port or early crash check (default 5000 when wait_port > 0, max 15000)"),
			"confirm":     schemaBool("Set true ONLY after the user explicitly approves a command that matched a dangerous pattern (otherwise the call is refused with needs_confirmation)"),
		}, []string{"action"}),
		Annotations: writeAnnot("管理本地进程"),
		Handler:     b.handleManageProcess,
	})
}

func encodePSUTF16LE(script string) string {
	wrapped := "[Console]::InputEncoding=[System.Text.UTF8Encoding]::new($false);[Console]::OutputEncoding=[System.Text.UTF8Encoding]::new($false);$OutputEncoding=[System.Text.UTF8Encoding]::new($false);chcp 65001 >$null;\n" + script
	u16 := utf16.Encode([]rune(wrapped))
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func killTree(pid int) {
	if pid <= 0 || pid == os.Getpid() {
		return
	}
	k := exec.Command("taskkill.exe", "/PID", strconv.Itoa(pid), "/T", "/F")
	hideWindow(k)
	_ = k.Run()
}

func (b *Bundle) startManagedJob(ctx context.Context, cmd *exec.Cmd, label, cwd string, waitSec, timeoutSec int, cleanupFn func()) (*mcp.ToolResult, error) {
	if waitSec < 0 {
		waitSec = 0
	}
	if waitSec > 45 {
		waitSec = 45
	}
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	if timeoutSec > 1800 {
		timeoutSec = 1800
	}

	id := fmt.Sprintf("job-%s-%04d", time.Now().Format("150405"), nextUniqueSeq()%10000)
	job := &shellJob{
		id:        id,
		label:     label,
		cwd:       cwd,
		status:    "running",
		startedAt: time.Now(),
		cleanupFn: cleanupFn,
		doneCh:    make(chan struct{}),
	}
	cmd.Stdout = &lockedWriter{mu: &job.mu, buf: &job.stdout}
	cmd.Stderr = &lockedWriter{mu: &job.mu, buf: &job.stderr}

	if err := cmd.Start(); err != nil {
		if cleanupFn != nil {
			cleanupFn()
		}
		return nil, err
	}
	job.pid = cmd.Process.Pid

	b.jobMu.Lock()
	b.jobs[id] = job
	b.pruneOldJobsLocked()
	b.jobMu.Unlock()

	go func() {
		defer close(job.doneCh)
		defer func() {
			if job.cleanupFn != nil {
				job.cleanupFn()
			}
		}()

		waitDone := make(chan error, 1)
		go func() { waitDone <- cmd.Wait() }()

		timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
		defer timer.Stop()

		var runErr error
		timedOut := false
		select {
		case runErr = <-waitDone:
		case <-timer.C:
			timedOut = true
			killTree(job.pid)
			runErr = <-waitDone
		}

		job.mu.Lock()
		defer job.mu.Unlock()
		if job.status == "killed" {
			return
		}
		job.finishedAt = time.Now()
		notify := !b.cfgMgr.Get().DisableNotifications
		if timedOut {
			job.status = "timed_out"
			job.exitCode = -1
			if notify {
				tray.ShowBalloon("后台任务超时", fmt.Sprintf("%s (%s) 已超时终止", job.label, job.id), 0x00000002)
			}
			return
		}
		if runErr != nil {
			if ee, ok := runErr.(*exec.ExitError); ok {
				job.exitCode = ee.ExitCode()
			} else {
				job.exitCode = -1
			}
			job.status = "failed"
			if notify {
				tray.ShowBalloon("后台任务失败", fmt.Sprintf("%s (%s) 退出码 %d", job.label, job.id, job.exitCode), 0x00000003)
			}
		} else {
			job.exitCode = 0
			job.status = "done"
			if notify && time.Since(job.startedAt) >= 15*time.Second {
				tray.ShowBalloon("后台任务完成", fmt.Sprintf("%s (%s) 已成功完成", job.label, job.id), 0x00000001)
			}
		}
	}()

	if waitSec > 0 {
		select {
		case <-job.doneCh:
		case <-time.After(time.Duration(waitSec) * time.Second):
		case <-ctx.Done():
		}
	}

	snap := job.snapshot()
	if snap["status"] == "running" {
		b.log.Info("job", "Command auto-backgrounded to avoid cloud timeout", map[string]any{"job_id": id, "label": label})
	}
	return mcp.JSONResult(snap), nil
}

func (b *Bundle) pruneOldJobsLocked() {
	if len(b.jobs) <= 30 {
		return
	}
	type pair struct {
		id string
		ts time.Time
	}
	var finished []pair
	for id, j := range b.jobs {
		j.mu.Lock()
		st, fin := j.status, j.finishedAt
		j.mu.Unlock()
		if st != "running" {
			finished = append(finished, pair{id: id, ts: fin})
		}
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].ts.Before(finished[j].ts) })
	for len(b.jobs) > 30 && len(finished) > 0 {
		delete(b.jobs, finished[0].id)
		finished = finished[1:]
	}
}

func (b *Bundle) handleJobStatus(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strArg(args, "action", "status"))
	switch action {
	case "list":
		b.jobMu.Lock()
		var list []map[string]any
		for _, j := range b.jobs {
			list = append(list, j.snapshot())
		}
		b.jobMu.Unlock()
		return mcp.JSONResult(map[string]any{"count": len(list), "jobs": list}), nil

	case "kill":
		id := strArg(args, "job_id", "")
		b.jobMu.Lock()
		job, ok := b.jobs[id]
		b.jobMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("job not found: %s", id)
		}
		cfg := b.cfgMgr.Get()
		if cfg.EffectiveReadOnly(job.cwd) || (cfg.EffectiveDisableShell(job.cwd) && !cfg.AllowWhitelistedShell) {
			return nil, errors.New("job kill disabled by security policy")
		}
		job.kill()
		return mcp.JSONResult(job.snapshot()), nil

	case "status":
		id := strArg(args, "job_id", "")
		b.jobMu.Lock()
		job, ok := b.jobs[id]
		b.jobMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("job not found: %s", id)
		}
		waitSec := intArg(args, "wait_sec", 20)
		if waitSec < 0 {
			waitSec = 0
		}
		if waitSec > 35 {
			waitSec = 35
		}
		if waitSec > 0 {
			select {
			case <-job.doneCh:
			case <-time.After(time.Duration(waitSec) * time.Second):
			case <-ctx.Done():
			}
		}
		return mcp.JSONResult(job.snapshot()), nil

	default:
		return nil, fmt.Errorf("unknown job_status action: %s", action)
	}
}

func (b *Bundle) handleRunShell(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	cfg := b.cfgMgr.Get()
	command := strArg(args, "command", "")
	if strings.TrimSpace(command) == "" {
		return nil, errors.New("command is required")
	}
	cwd, err := b.guard.ResolvePath(strArg(args, "cwd", cfg.DefaultWorkspaceDir), false)
	if err != nil {
		return nil, err
	}
	ro := cfg.EffectiveReadOnly(cwd)
	disShell := cfg.EffectiveDisableShell(cwd)
	safeMatch, matchedRule := IsSafeWhitelistedCommand(command, cfg.EffectiveSafeCommands(cwd))
	if ro {
		if !(cfg.AllowWhitelistedShell && safeMatch && IsReadOnlySafeCommand(matchedRule)) {
			return nil, errors.New("shell execution is disabled: project or server is in readOnlyMode (only observational safe commands like 'git status' / 'git diff' are allowed)")
		}
	} else if disShell {
		if !(cfg.AllowWhitelistedShell && safeMatch) {
			return nil, errors.New("shell execution is disabled by security policy (command did not match safeCommandWhitelist; enable shell for this project or add a safe command prefix)")
		}
	}
	if !safeMatch {
		if err := b.confirmDangerousCommand("run_shell", command, args); err != nil {
			return nil, err
		}
	}
	waitSec := intArg(args, "wait_sec", 25)
	timeoutSec := intArg(args, "timeout_sec", 300)
	shell := strings.ToLower(strArg(args, "shell", "powershell"))

	var cmd *exec.Cmd
	if shell == "cmd" {
		cmd = exec.Command("cmd.exe", "/C", "chcp 65001 >nul && "+command)
	} else {
		enc := encodePSUTF16LE(command)
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", enc)
	}
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8", "LC_ALL=C.UTF-8")
	hideWindow(cmd)

	label := truncateHeadRunes(command, 60, "...")
	return b.startManagedJob(ctx, cmd, label, cwd, waitSec, timeoutSec, nil)
}

func (b *Bundle) handleTerminalSession(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	cfg := b.cfgMgr.Get()
	targetDir := strArg(args, "cwd", cfg.DefaultWorkspaceDir)
	if cfg.EffectiveReadOnly(targetDir) || cfg.EffectiveDisableShell(targetDir) {
		return nil, errors.New("terminal_session is disabled by project or server security policy")
	}
	action := strings.ToLower(strArg(args, "action", ""))
	switch action {
	case "list":
		b.termMu.Lock()
		var list []map[string]any
		for _, s := range b.sessions {
			list = append(list, map[string]any{
				"id":       s.id,
				"shell":    s.shell,
				"cwd":      s.cwd,
				"created":  s.created.Format(time.RFC3339),
				"lastUsed": s.lastUsed.Format(time.RFC3339),
			})
		}
		b.termMu.Unlock()
		return mcp.JSONResult(map[string]any{"sessions": list}), nil

	case "close":
		id := strArg(args, "session_id", "")
		b.termMu.Lock()
		sess, ok := b.sessions[id]
		if ok {
			delete(b.sessions, id)
		}
		b.termMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("session not found: %s", id)
		}
		sess.close()
		return mcp.JSONResult(map[string]any{"ok": true, "closed": id}), nil

	case "start":
		cwd, err := b.guard.ResolvePath(strArg(args, "cwd", cfg.DefaultWorkspaceDir), false)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-NoExit", "-ExecutionPolicy", "Bypass", "-Command", "-")
		cmd.Dir = cwd
		hideWindow(cmd)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		cmd.Stderr = pw
		if err := cmd.Start(); err != nil {
			return nil, err
		}

		id := fmt.Sprintf("term-%s-%04d", time.Now().Format("150405"), nextUniqueSeq()%10000)
		sess := &termSession{
			id:       id,
			shell:    "powershell",
			cwd:      cwd,
			cmd:      cmd,
			stdin:    stdin,
			lines:    make(chan string, 1024),
			created:  time.Now(),
			lastUsed: time.Now(),
		}
		go func() {
			_ = cmd.Wait()
			_ = pw.Close()
		}()
		go func() {
			sc := bufio.NewScanner(pr)
			sc.Buffer(make([]byte, 32*1024), 1024*1024)
			for sc.Scan() {
				select {
				case sess.lines <- sc.Text():
				default:
				}
			}
			close(sess.lines)
		}()

		// Configure UTF-8 inside persistent shell
		_, _ = io.WriteString(stdin, "[Console]::InputEncoding=[System.Text.UTF8Encoding]::new($false);[Console]::OutputEncoding=[System.Text.UTF8Encoding]::new($false);$OutputEncoding=[System.Text.UTF8Encoding]::new($false);chcp 65001 >$null\n")

		b.termMu.Lock()
		b.sessions[id] = sess
		b.termMu.Unlock()
		return mcp.JSONResult(map[string]any{"ok": true, "session_id": id, "cwd": cwd}), nil

	case "exec":
		id := strArg(args, "session_id", "")
		command := strArg(args, "command", "")
		if command == "" {
			return nil, errors.New("command is required")
		}
		if err := b.confirmDangerousCommand("terminal_session", command, args); err != nil {
			return nil, err
		}
		timeout := intArg(args, "timeout_sec", 60)
		if timeout < 1 || timeout > 300 {
			timeout = 60
		}

		b.termMu.Lock()
		sess, ok := b.sessions[id]
		b.termMu.Unlock()
		if !ok {
			return nil, fmt.Errorf("session not found: %s (call action='start' first)", id)
		}

		sess.mu.Lock()
		defer sess.mu.Unlock()
		if sess.closed {
			return nil, errors.New("session is closed")
		}
		if sess.busy {
			return nil, errors.New("session is still running a previous command that timed out; wait for it to finish or close the session")
		}
		sess.lastUsed = time.Now()

		// Drain any leftover lines
	drainLoop:
		for {
			select {
			case <-sess.lines:
			default:
				break drainLoop
			}
		}

		sentinel := fmt.Sprintf("__MCP_END_%d_%d__", time.Now().UnixNano(), nextUniqueSeq())
		payload := fmt.Sprintf("%s\nWrite-Output '%s'\n", command, sentinel)
		if _, err := io.WriteString(sess.stdin, payload); err != nil {
			return nil, err
		}

		timer := time.NewTimer(time.Duration(timeout) * time.Second)
		defer timer.Stop()

		var out []string
		timedOut := false
	readLoop:
		for {
			select {
			case line, open := <-sess.lines:
				if !open {
					break readLoop
				}
				if strings.TrimSpace(line) == sentinel {
					break readLoop
				}
				out = append(out, line)
			case <-timer.C:
				timedOut = true
				break readLoop
			case <-ctx.Done():
				timedOut = true
				break readLoop
			}
		}
		if timedOut {
			sess.busy = true
			go func() {
				for line := range sess.lines {
					if strings.TrimSpace(line) == sentinel {
						break
					}
				}
				sess.mu.Lock()
				sess.busy = false
				sess.mu.Unlock()
			}()
		}
		res := map[string]any{
			"ok":       !timedOut,
			"timedOut": timedOut,
			"output":   strings.Join(out, "\n"),
		}
		if timedOut {
			res["hint"] = "session is busy waiting for the previous command; call terminal_session with action=close to terminate it, then start a new session"
		}
		return mcp.JSONResult(res), nil

	default:
		return nil, fmt.Errorf("unknown terminal_session action: %s", action)
	}
}

func (b *Bundle) handleRunScript(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	cfg := b.cfgMgr.Get()
	rt := strings.ToLower(strArg(args, "runtime", ""))
	code := strArg(args, "code", "")
	if code == "" {
		return nil, errors.New("code is required")
	}
	cwd, err := b.guard.ResolvePath(strArg(args, "cwd", cfg.DefaultWorkspaceDir), false)
	if err != nil {
		return nil, err
	}
	if cfg.EffectiveReadOnly(cwd) || cfg.EffectiveDisableShell(cwd) {
		return nil, errors.New("script execution is disabled by project or server security policy")
	}
	if err := b.confirmDangerousCommand("run_script", code, args); err != nil {
		return nil, err
	}

	var bin string
	var ext string
	switch rt {
	case "python", "py":
		bin = "python"
		ext = ".py"
	case "node", "js", "javascript":
		bin = "node"
		ext = ".mjs"
	default:
		return nil, fmt.Errorf("unsupported runtime %q (use 'python' or 'node')", rt)
	}

	tmpFile, err := os.CreateTemp("", "mcp-script-*"+ext)
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_, _ = tmpFile.WriteString(code)
	_ = tmpFile.Close()

	waitSec := intArg(args, "wait_sec", 25)
	timeoutSec := intArg(args, "timeout_sec", 300)

	cmd := exec.Command(bin, tmpPath)
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	hideWindow(cmd)

	return b.startManagedJob(ctx, cmd, rt+" script", cwd, waitSec, timeoutSec, func() {
		_ = os.Remove(tmpPath)
	})
}

func (b *Bundle) handleSystemInspect(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	toolchains := map[string]string{}
	for _, name := range []string{"node", "npm", "python", "git", "go", "agy", "dotnet", "gcc"} {
		if p, err := exec.LookPath(name); err == nil {
			toolchains[name] = p
		}
	}
	if agy := b.cfgMgr.Get().AgyPath; agy != "" {
		if _, err := os.Stat(agy); err == nil {
			toolchains["agy"] = agy
		}
	}

	cfg := b.cfgMgr.Get()
	hostname, _ := os.Hostname()
	res := map[string]any{
		"activeWorkspace": cfg.DefaultWorkspaceDir,
		"workspaceLocked": cfg.WorkspaceLock,
		"workspaceRule":   "IMPORTANT: Create and edit all files for the current project inside activeWorkspace (or pass relative paths) unless the user explicitly specifies another directory.",
		"hostname":        hostname,
		"os":              runtime.GOOS,
		"arch":            runtime.GOARCH,
		"numCPU":          runtime.NumCPU(),
		"hubPID":          os.Getpid(),
		"hubMemMB":        fmt.Sprintf("%.1f", float64(mem.Alloc)/(1024*1024)),
		"goroutines":      runtime.NumGoroutine(),
		"toolchains":      toolchains,
		"disks":           listWindowsDisks(),
	}

	if boolArg(args, "include_ports", true) {
		res["listeningPorts"] = listListeningPorts(ctx, 0, "")
	}
	return mcp.JSONResult(res), nil
}

func listListeningPorts(ctx context.Context, portFilter int, textFilter string) []map[string]any {
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, "netstat.exe", "-ano", "-p", "TCP")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	portSuffix := ""
	if portFilter > 0 {
		portSuffix = fmt.Sprintf(":%d", portFilter)
	}
	needle := strings.ToLower(strings.TrimSpace(textFilter))
	seen := map[string]bool{}
	ports := make([]map[string]any, 0)
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[3] != "LISTENING" {
			continue
		}
		addr := fields[1]
		pid := fields[4]
		if portSuffix != "" && !strings.HasSuffix(addr, portSuffix) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(addr), needle) && !strings.Contains(strings.ToLower(pid), needle) {
			continue
		}
		key := addr + "|" + pid
		if seen[key] {
			continue
		}
		seen[key] = true
		ports = append(ports, map[string]any{"address": addr, "pid": pid})
		if len(ports) >= 120 {
			break
		}
	}
	return ports
}

func (b *Bundle) handleManageProcess(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strArg(args, "action", ""))
	switch action {
	case "ports":
		portFilter := intArg(args, "port", 0)
		textFilter := strArg(args, "filter", "")
		ports := listListeningPorts(ctx, portFilter, textFilter)
		return mcp.JSONResult(map[string]any{"count": len(ports), "ports": ports}), nil

	case "list":
		filter := strings.ToLower(strings.TrimSpace(strArg(args, "filter", "")))
		tctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(tctx, "tasklist.exe", "/FO", "CSV", "/NH")
		hideWindow(cmd)
		out, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		var rows []map[string]string
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.Split(strings.Trim(line, `"`), `","`)
			if len(parts) < 5 {
				continue
			}
			if filter != "" && !strings.Contains(strings.ToLower(parts[0]), filter) {
				continue
			}
			rows = append(rows, map[string]string{"name": parts[0], "pid": parts[1], "mem": parts[4]})
			if len(rows) >= 100 {
				break
			}
		}
		return mcp.JSONResult(map[string]any{"count": len(rows), "processes": rows}), nil

	case "kill":
		cfg := b.cfgMgr.Get()
		if cfg.EffectiveReadOnly("") || cfg.EffectiveDisableShell("") {
			return nil, errors.New("process kill disabled by project or server security policy")
		}
		pid := intArg(args, "pid", 0)
		if pid <= 0 {
			return nil, errors.New("valid pid is required")
		}
		if pid == os.Getpid() {
			return nil, errors.New("refusing to kill self (hub process)")
		}
		killTree(pid)
		return mcp.JSONResult(map[string]any{"ok": true, "killedPid": pid}), nil

	case "start":
		cfg := b.cfgMgr.Get()
		bin := strArg(args, "command", "")
		if bin == "" {
			return nil, errors.New("command is required")
		}
		cwd, err := b.guard.ResolvePath(strArg(args, "cwd", cfg.DefaultWorkspaceDir), false)
		if err != nil {
			return nil, err
		}
		if cfg.EffectiveReadOnly(cwd) || cfg.EffectiveDisableShell(cwd) {
			return nil, errors.New("process start disabled by project or server security policy")
		}
		var cargs []string
		if raw, ok := args["args"].([]any); ok {
			for _, a := range raw {
				cargs = append(cargs, fmt.Sprint(a))
			}
		}
		cmdText := bin
		if len(cargs) > 0 {
			cmdText += " " + strings.Join(cargs, " ")
		}
		if err := b.confirmDangerousCommand("manage_process", cmdText, args); err != nil {
			return nil, err
		}
		showWin := boolArg(args, "show_window", false)
		if showWin && !cfg.AllowForegroundInput {
			return nil, errors.New("show_window=true on the user's foreground desktop is blocked by Zero-Interference Protection (allowForegroundInput=false). Use sandbox_desktop(action='launch') to run GUI apps invisibly inside WinSta0\\GeminiSandbox instead!")
		}
		logFileRaw := strings.TrimSpace(strArg(args, "log_file", ""))
		waitPort := intArg(args, "wait_port", 0)
		waitMs := intArg(args, "wait_ms", 0)
		if waitPort > 0 && waitMs <= 0 {
			waitMs = 5000
		}
		if waitMs > 15000 {
			waitMs = 15000
		}

		var resolvedLog string
		var lf *os.File
		if logFileRaw != "" {
			resolvedLog, err = b.guard.ResolvePath(logFileRaw, true)
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(resolvedLog), 0o755); err != nil {
				return nil, err
			}
			lf, err = os.OpenFile(resolvedLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				return nil, err
			}
		}

		cmd := exec.Command(bin, cargs...)
		cmd.Dir = cwd
		cmd.Env = append(cmd.Environ(), "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
		if !showWin {
			hideWindow(cmd)
		}
		if lf != nil {
			cmd.Stdout = lf
			cmd.Stderr = lf
		}

		if err := cmd.Start(); err != nil {
			if lf != nil {
				_ = lf.Close()
			}
			return nil, err
		}
		pid := cmd.Process.Pid
		exitCh := make(chan error, 1)
		go func() {
			werr := cmd.Wait()
			if lf != nil {
				_ = lf.Close()
			}
			exitCh <- werr
		}()

		res := map[string]any{
			"ok":          true,
			"pid":         pid,
			"command":     filepath.Base(bin),
			"show_window": showWin,
		}
		if resolvedLog != "" {
			res["log_file"] = resolvedLog
		}

		if waitPort > 0 || waitMs > 0 {
			deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
			portReady := false
			exitedEarly := false
			exitCode := 0
			for {
				select {
				case werr := <-exitCh:
					exitedEarly = true
					if werr != nil {
						if ee, ok := werr.(*exec.ExitError); ok {
							exitCode = ee.ExitCode()
						} else {
							exitCode = -1
						}
					}
				default:
				}
				if exitedEarly {
					break
				}
				if waitPort > 0 {
					if conn, derr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", waitPort), 150*time.Millisecond); derr == nil {
						_ = conn.Close()
						portReady = true
						break
					}
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(120 * time.Millisecond)
			}
			if waitPort > 0 {
				res["wait_port"] = waitPort
				res["port_ready"] = portReady
				if !portReady {
					res["ok"] = false
				}
			}
			if exitedEarly {
				res["exited_early"] = true
				res["exit_code"] = exitCode
				if exitCode != 0 || (waitPort > 0 && !portReady) {
					res["ok"] = false
				}
			}
			if resolvedLog != "" {
				if data, rerr := os.ReadFile(resolvedLog); rerr == nil && len(data) > 0 {
					res["log_preview"] = truncateTailRunes(string(data), 2000, "...(truncated)\n")
				}
			}
		}
		return mcp.JSONResult(res), nil

	default:
		return nil, fmt.Errorf("unknown manage_process action: %s", action)
	}
}
