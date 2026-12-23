package tools

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"gemini-mcp-hub/internal/mcp"
)

func (b *Bundle) registerGitTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "git_inspect",
		Description: "Read-only Git inspection: status, diff, diff_stat, log, branch, show.",
		InputSchema: schemaObj(map[string]any{
			"action": schemaStr("One of: status, diff, diff_stat, log, branch, show"),
			"cwd":    schemaStr("Repository directory (defaults to workspace)"),
			"ref":    schemaStr("Optional ref/commit/file for diff/show/log"),
			"limit":  schemaInt("Log entries limit (default 15)"),
		}, []string{"action"}),
		Annotations: readOnlyAnnot("检查 Git 仓库"),
		Handler:     b.handleGitInspect,
	})

	s.Register(&mcp.ToolDef{
		Name:        "git_action",
		Description: "Safe non-interactive Git write operations: init (supports target as initial branch e.g. 'main'), add, commit, checkout (supports create=true for -b), branch (supports rename=true for -M), stash, pull, push. Automatically handles missing local Git author identity on fresh repos if needed.",
		InputSchema: schemaObj(map[string]any{
			"action":       schemaStr("One of: init, add, commit, checkout, branch, stash, pull, push"),
			"cwd":          schemaStr("Repository directory (defaults to workspace)"),
			"message":      schemaStr("Commit message (for commit)"),
			"target":       schemaStr("File/path/branch/remote target (for init: optional initial branch name like 'main')"),
			"create":       schemaBool("For checkout: create and switch to new branch (git checkout -b <target>)"),
			"rename":       schemaBool("For branch: force-rename current branch (git branch -M <target>)"),
			"author_name":  schemaStr("Optional git user.name override for commit"),
			"author_email": schemaStr("Optional git user.email override for commit"),
		}, []string{"action"}),
		Annotations: writeAnnot("执行 Git 操作"),
		Handler:     b.handleGitAction,
	})
}

func (b *Bundle) runGit(ctx context.Context, cwd string, gitArgs ...string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, "git", gitArgs...)
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C.UTF-8")
	hideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("git %s failed: %w\n%s", strings.Join(gitArgs, " "), err, out.String())
	}
	return out.String(), nil
}

func (b *Bundle) handleGitInspect(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	cwd, err := b.guard.ResolvePath(strArg(args, "cwd", b.cfgMgr.Get().DefaultWorkspaceDir), false)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strArg(args, "action", "status"))
	ref := strings.TrimSpace(strArg(args, "ref", ""))
	limit := intArg(args, "limit", 15)

	var gitArgs []string
	switch action {
	case "status":
		gitArgs = []string{"status", "--short", "--branch"}
	case "diff":
		gitArgs = []string{"diff"}
		if ref != "" {
			gitArgs = append(gitArgs, ref)
		}
	case "diff_stat":
		gitArgs = []string{"diff", "--stat"}
		if ref != "" {
			gitArgs = append(gitArgs, ref)
		}
	case "log":
		gitArgs = []string{"log", fmt.Sprintf("-n%d", limit), "--oneline", "--decorate"}
		if ref != "" {
			gitArgs = append(gitArgs, ref)
		}
	case "branch":
		gitArgs = []string{"branch", "-a", "-vv"}
	case "show":
		if ref == "" {
			ref = "HEAD"
		}
		gitArgs = []string{"show", "--stat", ref}
	default:
		return nil, fmt.Errorf("unsupported git_inspect action: %s", action)
	}

	out, err := b.runGit(ctx, cwd, gitArgs...)
	if err != nil {
		return nil, err
	}
	return mcp.TextResult(out), nil
}

func (b *Bundle) handleGitAction(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	cwd, err := b.guard.ResolvePath(strArg(args, "cwd", b.cfgMgr.Get().DefaultWorkspaceDir), true)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strArg(args, "action", ""))
	target := strings.TrimSpace(strArg(args, "target", ""))
	message := strings.TrimSpace(strArg(args, "message", ""))

	var gitArgs []string
	switch action {
	case "init":
		gitArgs = []string{"init"}
		if target != "" {
			gitArgs = append(gitArgs, "-b", target)
		}
	case "add":
		if target == "" {
			target = "."
		}
		gitArgs = []string{"add", "--", target}
	case "commit":
		if message == "" {
			return nil, fmt.Errorf("commit message is required")
		}
		authorName := strings.TrimSpace(strArg(args, "author_name", ""))
		authorEmail := strings.TrimSpace(strArg(args, "author_email", ""))
		if authorName == "" {
			if curName, err := b.runGit(ctx, cwd, "config", "user.name"); err != nil || strings.TrimSpace(curName) == "" {
				authorName = "Local Developer"
			}
		}
		if authorEmail == "" {
			if curEmail, err := b.runGit(ctx, cwd, "config", "user.email"); err != nil || strings.TrimSpace(curEmail) == "" {
				authorEmail = "dev@localhost"
			}
		}
		if authorName != "" {
			gitArgs = append(gitArgs, "-c", "user.name="+authorName)
		}
		if authorEmail != "" {
			gitArgs = append(gitArgs, "-c", "user.email="+authorEmail)
		}
		gitArgs = append(gitArgs, "commit", "-m", message)
	case "checkout":
		if target == "" {
			return nil, fmt.Errorf("target branch is required")
		}
		if boolArg(args, "create", false) {
			gitArgs = []string{"checkout", "-b", target}
		} else {
			gitArgs = []string{"checkout", target}
		}
	case "branch":
		if target == "" {
			return nil, fmt.Errorf("branch name is required")
		}
		if boolArg(args, "rename", false) {
			gitArgs = []string{"branch", "-M", target}
		} else {
			gitArgs = []string{"branch", target}
		}
	case "stash":
		if target == "pop" {
			gitArgs = []string{"stash", "pop"}
		} else {
			gitArgs = []string{"stash", "push"}
		}
	case "pull":
		gitArgs = []string{"pull", "--ff-only"}
	case "push":
		gitArgs = []string{"push"}
		if target != "" {
			gitArgs = append(gitArgs, "origin", target)
		}
	default:
		return nil, fmt.Errorf("unsupported git_action: %s", action)
	}

	out, err := b.runGit(ctx, cwd, gitArgs...)
	if err != nil {
		return nil, err
	}
	return mcp.TextResult(out), nil
}
