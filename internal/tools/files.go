package tools

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
)

var skipDirs = map[string]bool{
	".git": true, "node_modules": true, ".next": true, "dist": true,
	"build": true, "target": true, "__pycache__": true, ".venv": true,
	"venv": true, ".idea": true, "checkpoints": true, "trash": true,
}

func (b *Bundle) registerFileTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "list_dir",
		Description: "List files and folders in a directory with size and modified time. Supports optional recursive depth.",
		InputSchema: schemaObj(map[string]any{
			"path":  schemaStr("Directory path (defaults to workspace directory)"),
			"depth": schemaInt("Recursion depth (1 = direct children, max 4)"),
		}, nil),
		Annotations: readOnlyAnnot("列出目录"),
		Handler:     b.handleListDir,
	})

	s.Register(&mcp.ToolDef{
		Name:        "read_file",
		Description: "Read a text file with line numbers (supports start_line and end_line), OR automatically inspect a local image/video visually and return a clickable preview URL.",
		InputSchema: schemaObj(map[string]any{
			"path":       schemaStr("File path to read, or local image/video path to visually inspect"),
			"start_line": schemaInt("1-based start line (optional, text files)"),
			"end_line":   schemaInt("1-based inclusive end line (optional, text files)"),
		}, []string{"path"}),
		Annotations: readOnlyAnnot("读取文件或检查图片/视频"),
		Handler:     b.handleReadFile,
	})

	s.Register(&mcp.ToolDef{
		Name:        "batch_read",
		Description: "Read up to 10 files (or specific line ranges) in ONE single round-trip with fair character budgeting to save latency and context.",
		InputSchema: schemaObj(map[string]any{
			"files": map[string]any{
				"type":        "array",
				"description": "Array of {path, start_line?, end_line?} objects (max 10)",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       schemaStr("File path"),
						"start_line": schemaInt("Optional 1-based start line"),
						"end_line":   schemaInt("Optional 1-based end line"),
					},
					"required": []string{"path"},
				},
			},
		}, []string{"files"}),
		Annotations: readOnlyAnnot("批量读取多个文件"),
		Handler:     b.handleBatchRead,
	})

	s.Register(&mcp.ToolDef{
		Name:        "code_outline",
		Description: "Fast pure-Go code/document structure extractor returning line numbers of classes, functions, methods, structs, interfaces, and Markdown headings (saves 80%+ tokens before reading).",
		InputSchema: schemaObj(map[string]any{
			"path": schemaStr("File path to extract outline from"),
		}, []string{"path"}),
		Annotations: readOnlyAnnot("提取代码/文档大纲"),
		Handler:     b.handleCodeOutline,
	})

	s.Register(&mcp.ToolDef{
		Name:        "write_file",
		Description: "Create, overwrite, or append to a file. Automatically creates a rollback checkpoint before modifying existing files.",
		InputSchema: schemaObj(map[string]any{
			"path":    schemaStr("Target file path"),
			"content": schemaStr("File content to write"),
			"append":  schemaBool("Append instead of overwrite (default false)"),
		}, []string{"path", "content"}),
		Annotations: writeAnnot("写入文件"),
		Handler:     b.handleWriteFile,
	})

	s.Register(&mcp.ToolDef{
		Name:        "edit_file",
		Description: "Apply one or more exact search-and-replace edits to an existing file with automatic rollback checkpoint.",
		InputSchema: schemaObj(map[string]any{
			"path":        schemaStr("File path to edit"),
			"target":      schemaStr("Exact text to replace (for single edit)"),
			"replacement": schemaStr("Replacement text (for single edit)"),
			"edits": map[string]any{
				"type":        "array",
				"description": "Optional list of {target, replacement} pairs for multiple edits",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"target":      schemaStr("Text to replace"),
						"replacement": schemaStr("Replacement text"),
					},
					"required": []string{"target", "replacement"},
				},
			},
			"replace_all": schemaBool("Replace every occurrence of each target instead of requiring a unique match (default false)"),
		}, []string{"path"}),
		Annotations: writeAnnot("编辑文件"),
		Handler:     b.handleEditFile,
	})

	s.Register(&mcp.ToolDef{
		Name:        "find_files",
		Description: "Fast recursive file search by filename glob/substring pattern, automatically skipping .git/node_modules.",
		InputSchema: schemaObj(map[string]any{
			"path":        schemaStr("Root directory to search (defaults to workspace)"),
			"pattern":     schemaStr("Filename glob or substring (e.g. '*.go', 'config', '*.ts')"),
			"max_results": schemaInt("Maximum results (default 100, max 500)"),
		}, nil),
		Annotations: readOnlyAnnot("查找文件"),
		Handler:     b.handleFindFiles,
	})

	s.Register(&mcp.ToolDef{
		Name:        "grep_search",
		Description: "High-speed multi-threaded text or regex search across a directory or file.",
		InputSchema: schemaObj(map[string]any{
			"query":       schemaStr("Literal text or regex pattern to search for"),
			"path":        schemaStr("Directory or file to search (defaults to workspace)"),
			"is_regex":    schemaBool("Treat query as regex (default false)"),
			"ignore_case": schemaBool("Case-insensitive search (default true)"),
			"file_glob":   schemaStr("Optional filename filter like '*.go' or '*.ts'"),
			"max_results": schemaInt("Max matches to return (default 80, max 300)"),
		}, []string{"query"}),
		Annotations: readOnlyAnnot("Grep 搜索"),
		Handler:     b.handleGrepSearch,
	})

	s.Register(&mcp.ToolDef{
		Name:        "fs_manage",
		Description: "File system operations & rollback: mkdir, copy, move, delete (safe move to trash), list_checkpoints, restore_checkpoint.",
		InputSchema: schemaObj(map[string]any{
			"action":        schemaStr("One of: mkdir, copy, move, delete, list_checkpoints, restore_checkpoint"),
			"path":          schemaStr("Source or target path"),
			"dest":          schemaStr("Destination path (for copy/move)"),
			"checkpoint_id": schemaStr("Checkpoint ID (for restore_checkpoint)"),
			"limit":         schemaInt("Max checkpoints to list (default 20)"),
		}, []string{"action"}),
		Annotations: writeAnnot("管理文件系统与检查点"),
		Handler:     b.handleFSManage,
	})
}

func (b *Bundle) handleListDir(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	rawPath := strArg(args, "path", b.cfgMgr.Get().DefaultWorkspaceDir)
	depth := intArg(args, "depth", 1)
	if depth < 1 {
		depth = 1
	}
	if depth > 4 {
		depth = 4
	}
	dir, err := b.guard.ResolvePath(rawPath, false)
	if err != nil {
		return nil, err
	}

	type item struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Size     int64  `json:"size,omitempty"`
		Modified string `json:"modified"`
	}
	var items []item
	var walk func(cur string, relPrefix string, d int)
	walk = func(cur string, relPrefix string, d int) {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return
		}
		for _, e := range entries {
			if len(items) >= 400 {
				return
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			name := e.Name()
			if relPrefix != "" {
				name = relPrefix + "/" + name
			}
			kind := "file"
			if e.IsDir() {
				kind = "dir"
			}
			items = append(items, item{
				Name:     name,
				Type:     kind,
				Size:     info.Size(),
				Modified: info.ModTime().Format("2006-01-02 15:04:05"),
			})
			if e.IsDir() && d < depth && !skipDirs[strings.ToLower(e.Name())] {
				walk(filepath.Join(cur, e.Name()), name, d+1)
			}
		}
	}
	walk(dir, "", 1)

	cfg := b.cfgMgr.Get()
	res := map[string]any{
		"path":            dir,
		"activeWorkspace": cfg.DefaultWorkspaceDir,
		"workspaceLocked": cfg.WorkspaceLock,
		"count":           len(items),
		"items":           items,
	}
	if cfg.DefaultWorkspaceDir != "" && !strings.EqualFold(filepath.Clean(dir), filepath.Clean(cfg.DefaultWorkspaceDir)) && !strings.HasPrefix(strings.ToLower(filepath.Clean(dir)), strings.ToLower(filepath.Clean(cfg.DefaultWorkspaceDir))+string(os.PathSeparator)) {
		res["workspaceHint"] = fmt.Sprintf("Note: current active project workspace is %s. Create/edit new project files inside %s unless the user explicitly specified another folder.", cfg.DefaultWorkspaceDir, cfg.DefaultWorkspaceDir)
	}
	return mcp.JSONResult(res), nil
}

func (b *Bundle) handleReadFile(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	p, err := b.guard.ResolvePath(strArg(args, "path", ""), false)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%q is a directory; use list_dir instead", p)
	}
	if media.IsInspectableMedia(p) {
		return b.inspectAndPublishMedia(ctx, p, "", 1400, 6, nil, false, true, 40)
	}
	if st.Size() > 20<<20 {
		return nil, fmt.Errorf("file too large (%d bytes); specify start_line/end_line or inspect via grep_search", st.Size())
	}

	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Binary check on first 512 bytes
	probe := make([]byte, 512)
	n, _ := f.Read(probe)
	if n > 0 && bytesHasNull(probe[:n]) {
		return mcp.TextResult(fmt.Sprintf("[binary file: %s, %d bytes]", p, st.Size())), nil
	}
	_, _ = f.Seek(0, io.SeekStart)

	startLine := intArg(args, "start_line", 1)
	if startLine < 1 {
		startLine = 1
	}
	endLine := intArg(args, "end_line", startLine+499)
	if endLine < startLine {
		endLine = startLine + 499
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var sb strings.Builder
	lineNo := 0
	shown := 0
	for sc.Scan() {
		lineNo++
		if lineNo < startLine {
			continue
		}
		if lineNo > endLine {
			break
		}
		shown++
		fmt.Fprintf(&sb, "%d: %s\n", lineNo, sc.Text())
	}
	header := fmt.Sprintf("File: %s (showing lines %d-%d of %d total, %d bytes)\n", p, startLine, minInt(endLine, lineNo), lineNo, st.Size())
	return mcp.TextResult(header + sb.String()), nil
}

func (b *Bundle) handleWriteFile(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	p, err := b.guard.ResolvePath(strArg(args, "path", ""), true)
	if err != nil {
		return nil, err
	}
	content := strArg(args, "content", "")
	appendMode := boolArg(args, "append", false)

	cp, _ := b.guard.CreateCheckpointWithContext(ctx, p, "write_file")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	if appendMode {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, err
		}
		_, werr := f.WriteString(content)
		_ = f.Close()
		if werr != nil {
			return nil, werr
		}
	} else {
		payload := []byte(content)
		// Auto-prepend UTF-8 BOM for Windows PowerShell .ps1 files so PS 5.1 never garbles Chinese text
		if strings.EqualFold(filepath.Ext(p), ".ps1") && !strings.HasPrefix(content, "\xef\xbb\xbf") {
			payload = append([]byte{0xEF, 0xBB, 0xBF}, payload...)
		}
		tmp := p + ".mcp.tmp"
		if err := os.WriteFile(tmp, payload, 0o644); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, p); err != nil {
			_ = os.Remove(tmp)
			if err2 := os.WriteFile(p, payload, 0o644); err2 != nil {
				return nil, err2
			}
		}
	}
	res := map[string]any{"ok": true, "path": p, "bytes": len(content), "append": appendMode}
	if cp != nil {
		res["checkpoint_id"] = cp.ID
	}
	return mcp.JSONResult(res), nil
}

func (b *Bundle) handleEditFile(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	p, err := b.guard.ResolvePath(strArg(args, "path", ""), true)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("refusing to edit non-UTF-8 file %q to avoid encoding corruption", p)
	}

	type editPair struct {
		target      string
		replacement string
	}
	var pairs []editPair
	if rawEdits, ok := args["edits"].([]any); ok && len(rawEdits) > 0 {
		for _, item := range rawEdits {
			if m, ok := item.(map[string]any); ok {
				pairs = append(pairs, editPair{
					target:      strArg(m, "target", ""),
					replacement: strArg(m, "replacement", ""),
				})
			}
		}
	} else {
		t := strArg(args, "target", "")
		if t == "" {
			return nil, fmt.Errorf("target or edits is required")
		}
		pairs = append(pairs, editPair{target: t, replacement: strArg(args, "replacement", "")})
	}

	hasCRLF := strings.Contains(string(raw), "\r\n")
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	replaceAll := boolArg(args, "replace_all", false)

	replacedCount := 0
	for i, ep := range pairs {
		tNorm := strings.ReplaceAll(ep.target, "\r\n", "\n")
		rNorm := strings.ReplaceAll(ep.replacement, "\r\n", "\n")
		if tNorm == "" {
			return nil, fmt.Errorf("edit[%d] has empty target", i)
		}
		if !strings.Contains(text, tNorm) {
			return nil, fmt.Errorf("edit[%d] target not found in %s", i, p)
		}
		cnt := strings.Count(text, tNorm)
		if cnt > 1 && !replaceAll {
			return nil, fmt.Errorf("edit[%d] target matched %d times in %s; include more surrounding context to make it unique or set replace_all to true", i, cnt, p)
		}
		if replaceAll {
			text = strings.ReplaceAll(text, tNorm, rNorm)
		} else {
			text = strings.Replace(text, tNorm, rNorm, 1)
		}
		replacedCount += cnt
	}

	if hasCRLF {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}

	cp, _ := b.guard.CreateCheckpointWithContext(ctx, p, "edit_file")
	tmp := p + ".mcp.tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		if err2 := os.WriteFile(p, []byte(text), 0o644); err2 != nil {
			return nil, err2
		}
	}
	res := map[string]any{"ok": true, "path": p, "replacements": replacedCount}
	if cp != nil {
		res["checkpoint_id"] = cp.ID
	}
	return mcp.JSONResult(res), nil
}

func (b *Bundle) handleFindFiles(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	root, err := b.guard.ResolvePath(strArg(args, "path", b.cfgMgr.Get().DefaultWorkspaceDir), false)
	if err != nil {
		return nil, err
	}
	pattern := strings.ToLower(strings.TrimSpace(strArg(args, "pattern", "")))
	maxRes := intArg(args, "max_results", 100)
	if maxRes > 500 {
		maxRes = 500
	}

	var matches []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return filepath.SkipAll
		}
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipDirs[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		name := strings.ToLower(d.Name())
		ok := pattern == ""
		if !ok {
			if strings.ContainsAny(pattern, "*?[") {
				ok, _ = filepath.Match(pattern, name)
			} else {
				ok = strings.Contains(name, pattern)
			}
		}
		if ok {
			matches = append(matches, p)
			if len(matches) >= maxRes {
				return filepath.SkipAll
			}
		}
		return nil
	})

	return mcp.JSONResult(map[string]any{
		"root":    root,
		"pattern": pattern,
		"count":   len(matches),
		"files":   matches,
	}), nil
}

func (b *Bundle) handleGrepSearch(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	query := strArg(args, "query", "")
	if query == "" {
		return nil, fmt.Errorf("query is required")
	}
	root, err := b.guard.ResolvePath(strArg(args, "path", b.cfgMgr.Get().DefaultWorkspaceDir), false)
	if err != nil {
		return nil, err
	}
	isRegex := boolArg(args, "is_regex", false)
	ignoreCase := boolArg(args, "ignore_case", true)
	fileGlob := strings.ToLower(strings.TrimSpace(strArg(args, "file_glob", "")))
	maxRes := intArg(args, "max_results", 80)
	if maxRes > 300 {
		maxRes = 300
	}

	var re *regexp.Regexp
	var needle string
	if isRegex {
		pat := query
		if ignoreCase {
			pat = "(?i)" + pat
		}
		re, err = regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("invalid regex: %w", err)
		}
	} else {
		needle = query
		if ignoreCase {
			needle = strings.ToLower(needle)
		}
	}

	type hit struct {
		File string `json:"file"`
		Line int    `json:"line"`
		Text string `json:"text"`
	}

	jobs := make(chan string, 256)
	var (
		mu      sync.Mutex
		hits    []hit
		scanned int
	)

	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > 8 {
		workers = 8
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for fp := range jobs {
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				full := len(hits) >= maxRes
				mu.Unlock()
				if full {
					continue
				}

				f, err := os.Open(fp)
				if err != nil {
					continue
				}
				probe := make([]byte, 512)
				n, _ := f.Read(probe)
				if n == 0 || bytesHasNull(probe[:n]) {
					_ = f.Close()
					continue
				}
				_, _ = f.Seek(0, io.SeekStart)

				sc := bufio.NewScanner(f)
				sc.Buffer(make([]byte, 32*1024), 1024*1024)
				ln := 0
				var localHits []hit
				for sc.Scan() {
					ln++
					line := sc.Text()
					matched := false
					if re != nil {
						matched = re.MatchString(line)
					} else if ignoreCase {
						matched = strings.Contains(strings.ToLower(line), needle)
					} else {
						matched = strings.Contains(line, needle)
					}
					if matched {
						trimmed := truncateHeadRunes(strings.TrimSpace(line), 260, "...")
						localHits = append(localHits, hit{File: fp, Line: ln, Text: trimmed})
						if len(localHits) >= 20 {
							break
						}
					}
				}
				_ = f.Close()

				mu.Lock()
				scanned++
				for _, h := range localHits {
					if len(hits) >= maxRes {
						break
					}
					hits = append(hits, h)
				}
				mu.Unlock()
			}
		}()
	}

	st, err := os.Stat(root)
	if err != nil {
		close(jobs)
		wg.Wait()
		return nil, err
	}
	if !st.IsDir() {
		jobs <- root
	} else {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && skipDirs[strings.ToLower(d.Name())] {
					return filepath.SkipDir
				}
				return nil
			}
			if fileGlob != "" {
				ok, _ := filepath.Match(fileGlob, strings.ToLower(d.Name()))
				if !ok {
					return nil
				}
			}
			if info, err := d.Info(); err == nil && info.Size() > 5<<20 {
				return nil
			}
			mu.Lock()
			full := len(hits) >= maxRes
			mu.Unlock()
			if full {
				return filepath.SkipAll
			}
			jobs <- p
			return nil
		})
	}
	close(jobs)
	wg.Wait()

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].File == hits[j].File {
			return hits[i].Line < hits[j].Line
		}
		return hits[i].File < hits[j].File
	})

	return mcp.JSONResult(map[string]any{
		"query":        query,
		"filesScanned": scanned,
		"matchCount":   len(hits),
		"matches":      hits,
	}), nil
}

func (b *Bundle) handleFSManage(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strArg(args, "action", ""))
	switch action {
	case "mkdir":
		p, err := b.guard.ResolvePath(strArg(args, "path", ""), true)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "action": "mkdir", "path": p}), nil

	case "copy":
		src, err := b.guard.ResolvePath(strArg(args, "path", ""), false)
		if err != nil {
			return nil, err
		}
		dst, err := b.guard.ResolvePath(strArg(args, "dest", ""), true)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "action": "copy", "src": src, "dest": dst, "bytes": len(data)}), nil

	case "move":
		src, err := b.guard.ResolvePath(strArg(args, "path", ""), true)
		if err != nil {
			return nil, err
		}
		dst, err := b.guard.ResolvePath(strArg(args, "dest", ""), true)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(src, dst); err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "action": "move", "src": src, "dest": dst}), nil

	case "delete":
		p, err := b.guard.ResolvePath(strArg(args, "path", ""), true)
		if err != nil {
			return nil, err
		}
		cp, _ := b.guard.CreateCheckpointWithContext(ctx, p, "delete")
		trashDest := filepath.Join(b.guard.TrashDir(), fmt.Sprintf("%s_%s", time.Now().Format("20060102-150405"), filepath.Base(p)))
		if err := os.Rename(p, trashDest); err != nil {
			return nil, fmt.Errorf("failed to move %s to trash (refusing permanent delete): %w", p, err)
		}
		res := map[string]any{"ok": true, "action": "delete", "path": p, "trashPath": trashDest}
		if cp != nil {
			res["checkpoint_id"] = cp.ID
		}
		return mcp.JSONResult(res), nil

	case "list_checkpoints":
		cps, err := b.guard.ListCheckpoints(intArg(args, "limit", 20))
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"count": len(cps), "checkpoints": cps}), nil

	case "restore_checkpoint":
		cp, err := b.guard.RestoreCheckpoint(strArg(args, "checkpoint_id", ""))
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "restored": cp}), nil

	default:
		return nil, fmt.Errorf("unknown fs_manage action: %s", action)
	}
}

func bytesHasNull(b []byte) bool {
	for _, c := range b {
		if c == 0 {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (b *Bundle) handleBatchRead(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	rawList, ok := args["files"].([]any)
	if !ok || len(rawList) == 0 {
		return nil, fmt.Errorf("files array is required")
	}
	if len(rawList) > 10 {
		rawList = rawList[:10]
	}
	perFileBudget := b.cfgMgr.Get().MaxOutputChars / len(rawList)
	if perFileBudget < 2000 {
		perFileBudget = 2000
	}

	var sb strings.Builder
	for i, item := range rawList {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if i > 0 {
			sb.WriteString("\n========================================\n")
		}
		res, err := b.handleReadFile(ctx, m)
		if err != nil {
			fmt.Fprintf(&sb, "File: %s\n[ERROR] %v\n", strArg(m, "path", ""), err)
			continue
		}
		txt := ""
		if res != nil && len(res.Content) > 0 {
			txt = res.Content[0].Text
		}
		if len(txt) > perFileBudget {
			txt = txt[:perFileBudget] + fmt.Sprintf("\n... [batch truncated, %d chars omitted]\n", len(txt)-perFileBudget)
		}
		sb.WriteString(txt)
	}
	return mcp.TextResult(sb.String()), nil
}

var outlinePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^\s*#{1,4}\s+\S+`),                                                                               // Markdown headings
	regexp.MustCompile(`^\s*(export\s+)?(default\s+)?(async\s+)?(function|class|interface|type|enum)\s+[A-Za-z0-9_$]+`),  // JS/TS
	regexp.MustCompile(`^\s*(export\s+)?(const|let|var)\s+[A-Za-z0-9_$]+\s*=\s*(async\s*)?\([^)]*\)\s*=>`),              // JS/TS arrow fn
	regexp.MustCompile(`^\s*func\s+(\([^)]*\)\s*)?[A-Za-z0-9_]+\s*\(`),                                                  // Go func/method
	regexp.MustCompile(`^\s*type\s+[A-Za-z0-9_]+\s+(struct|interface)\b`),                                               // Go struct/interface
	regexp.MustCompile(`^\s*(async\s+)?def\s+[A-Za-z0-9_]+\s*\(`),                                                       // Python def
	regexp.MustCompile(`^\s*class\s+[A-Za-z0-9_]+`),                                                                     // Python/Java/C#/C++ class
	regexp.MustCompile(`^\s*(pub(\([^)]*\))?\s+)?(async\s+)?(fn|struct|enum|trait|impl)\s+[A-Za-z0-9_<>]+`),             // Rust
}

func (b *Bundle) handleCodeOutline(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	p, err := b.guard.ResolvePath(strArg(args, "path", ""), false)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	type sym struct {
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	var out []sym
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 32*1024), 1024*1024)
	ln := 0
	for sc.Scan() {
		ln++
		line := sc.Text()
		for _, re := range outlinePatterns {
			if re.MatchString(line) {
				t := truncateHeadRunes(strings.TrimSpace(line), 140, "...")
				out = append(out, sym{Line: ln, Text: t})
				break
			}
		}
		if len(out) >= 300 {
			break
		}
	}
	return mcp.JSONResult(map[string]any{
		"path":       p,
		"totalLines": ln,
		"count":      len(out),
		"outline":    out,
	}), nil
}
