package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gemini-mcp-hub/internal/mcp"
)

// ProgressStep represents one step in an Antigravity-style live checklist.
type ProgressStep struct {
	Title  string `json:"title"`
	Status string `json:"status"` // pending | in_progress | done | skipped | failed
}

// ProgressState holds the active live checklist shown in Gemini Web & Admin UI.
type ProgressState struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	Focus     string         `json:"focus"`
	Steps     []ProgressStep `json:"steps"`
	StartedAt string         `json:"startedAt"`
	UpdatedAt string         `json:"updatedAt"`
	ElapsedMs int64          `json:"elapsedMs"`
	Active    bool           `json:"active"`
}

// ChoiceQuestion represents a single interactive multiple-choice question.
type ChoiceQuestion struct {
	Question    string   `json:"question"`
	Options     []string `json:"options"`
	MultiSelect bool     `json:"multi_select,omitempty"`
}

// ChoiceAnswer stores the user's selected options for a question.
type ChoiceAnswer struct {
	Question   string   `json:"question"`
	Selected   []string `json:"selected"`
	CustomText string   `json:"custom_text,omitempty"`
}

// ChoicePrompt is a live interactive choice card rendered in Gemini Web & Admin UI.
type ChoicePrompt struct {
	ID          string           `json:"id"`
	Title       string           `json:"title"`
	Questions   []ChoiceQuestion `json:"questions"`
	AllowCustom bool             `json:"allowCustom"`
	Status      string           `json:"status"` // pending | answered | cancelled
	CreatedAt   string           `json:"createdAt"`
	AnsweredAt  string           `json:"answeredAt,omitempty"`
	Answers     []ChoiceAnswer   `json:"answers,omitempty"`
	Note        string           `json:"note,omitempty"`

	doneCh chan struct{}
	once   sync.Once
}

func (p *ChoicePrompt) closeDone() {
	p.once.Do(func() {
		if p.doneCh != nil {
			close(p.doneCh)
		}
	})
}

func (p *ChoicePrompt) clone() map[string]any {
	qs := make([]ChoiceQuestion, len(p.Questions))
	for i, q := range p.Questions {
		cp := q
		cp.Options = append([]string(nil), q.Options...)
		qs[i] = cp
	}
	ans := make([]ChoiceAnswer, len(p.Answers))
	for i, a := range p.Answers {
		cp := a
		cp.Selected = append([]string(nil), a.Selected...)
		ans[i] = cp
	}
	return map[string]any{
		"id":          p.ID,
		"title":       p.Title,
		"questions":   qs,
		"allowCustom": p.AllowCustom,
		"status":      p.Status,
		"createdAt":   p.CreatedAt,
		"answeredAt":  p.AnsweredAt,
		"answers":     ans,
		"note":        p.Note,
	}
}

type workflowUIStore struct {
	mu           sync.Mutex
	progress     *ProgressState
	startedTime  time.Time
	choices      map[string]*ChoicePrompt
	choiceOrder  []string
}

func newWorkflowUIStore() *workflowUIStore {
	return &workflowUIStore{
		choices: make(map[string]*ChoicePrompt),
	}
}

func randomUIID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func (b *Bundle) registerWorkflowUITools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name: "update_progress",
		Description: "Display or update an Antigravity-style live step-by-step progress checklist directly inside the user's Gemini Web page & Dashboard. Call this at the start of any multi-step task (3+ steps) and each time a step completes or changes status.",
		InputSchema: schemaObj(map[string]any{
			"title": schemaStr("Short mission title (optional, e.g. '构建实时网络监控应用')"),
			"focus": schemaStr("Concise live status phrase of current action (optional, e.g. '正在编译并运行测试...')"),
			"steps": map[string]any{
				"type":        "array",
				"description": "Full ordered list of steps (up to 12). Each item has {title, status}.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title":  schemaStr("Short imperative step title (2-8 words)"),
						"status": schemaStr("One of: pending, in_progress, done, skipped, failed"),
					},
					"required": []string{"title", "status"},
				},
			},
			"clear": schemaBool("Set true to clear/dismiss the current progress card"),
		}, nil),
		Annotations: readOnlyAnnot("更新实时步骤进度卡片"),
		Handler:     b.handleUpdateProgress,
	})

	s.Register(&mcp.ToolDef{
		Name: "ask_user_choice",
		Description: "Pop up an interactive Antigravity-style clickable choice / confirmation card directly inside the user's Gemini Web page & Dashboard, and wait for the user's click before continuing! Use this instead of plain-text A/B/C questions whenever you need the user to pick an option, clarify requirements, or confirm a risky action.",
		InputSchema: schemaObj(map[string]any{
			"action":      schemaStr("One of: ask (default), wait (continue waiting for an existing prompt_id), cancel"),
			"prompt_id":   schemaStr("Existing prompt ID (required for action='wait' or 'cancel')"),
			"title":       schemaStr("Card heading (e.g. '请选择技术栈与方案')"),
			"question":    schemaStr("Single question text (shorthand when asking 1 question)"),
			"options": map[string]any{
				"type":        "array",
				"description": "Selectable option labels for single-question shorthand (prefix recommended choice with '(推荐) ')",
				"items":       map[string]any{"type": "string"},
			},
			"multi_select": schemaBool("Allow selecting multiple options for single-question shorthand (default false)"),
			"questions": map[string]any{
				"type":        "array",
				"description": "Multiple questions list: [{question, options: [...], multi_select?: bool}]",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"question":     schemaStr("Question prompt"),
						"options":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"multi_select": schemaBool("Whether multiple options can be selected"),
					},
					"required": []string{"question", "options"},
				},
			},
			"allow_custom": schemaBool("Show an optional custom text input box inside the choice card (default true)"),
			"wait_sec":     schemaInt("Seconds to wait for the user's click before returning pending (default 45, max 55)"),
		}, nil),
		Annotations: readOnlyAnnot("询问交互式单选题"),
		Handler:     b.handleAskUserChoice,
	})
}

func normalizeStepStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "pending", "in_progress", "done", "skipped", "failed":
		return strings.ToLower(strings.TrimSpace(raw))
	case "running", "active":
		return "in_progress"
	case "completed", "complete", "ok":
		return "done"
	default:
		return "pending"
	}
}

func (b *Bundle) handleUpdateProgress(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	if boolArg(args, "clear", false) {
		b.ClearWorkflowProgress()
		return mcp.JSONResult(map[string]any{"ok": true, "cleared": true}), nil
	}

	title := strings.TrimSpace(strArg(args, "title", ""))
	focus := strings.TrimSpace(strArg(args, "focus", ""))

	var steps []ProgressStep
	if rawList, ok := args["steps"].([]any); ok {
		for i, item := range rawList {
			if i >= 12 {
				break
			}
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			stTitle := strings.TrimSpace(strArg(m, "title", ""))
			if stTitle == "" {
				continue
			}
			steps = append(steps, ProgressStep{
				Title:  stTitle,
				Status: normalizeStepStatus(strArg(m, "status", "pending")),
			})
		}
	}

	now := time.Now()
	b.wfUI.mu.Lock()
	defer b.wfUI.mu.Unlock()

	// Start a fresh timer if no active checklist exists or previous one had finished and a brand new pending list arrives
	allDonePrev := false
	if b.wfUI.progress != nil && len(b.wfUI.progress.Steps) > 0 {
		allDonePrev = true
		for _, s := range b.wfUI.progress.Steps {
			if s.Status == "pending" || s.Status == "in_progress" {
				allDonePrev = false
				break
			}
		}
	}
	hasIncompleteNew := false
	for _, s := range steps {
		if s.Status == "pending" || s.Status == "in_progress" {
			hasIncompleteNew = true
			break
		}
	}

	if b.wfUI.progress == nil || !b.wfUI.progress.Active || (allDonePrev && hasIncompleteNew) {
		b.wfUI.startedTime = now
		b.wfUI.progress = &ProgressState{
			ID:        randomUIID("prog"),
			StartedAt: now.Format(time.RFC3339),
			Active:    true,
		}
	}

	if title != "" {
		b.wfUI.progress.Title = title
	}
	if focus != "" || len(steps) > 0 {
		if focus != "" {
			b.wfUI.progress.Focus = focus
		} else if !hasIncompleteNew {
			b.wfUI.progress.Focus = ""
		}
	}
	if len(steps) > 0 {
		b.wfUI.progress.Steps = steps
	}
	b.wfUI.progress.UpdatedAt = now.Format(time.RFC3339)
	b.wfUI.progress.ElapsedMs = time.Since(b.wfUI.startedTime).Milliseconds()
	b.wfUI.progress.Active = true

	doneCnt := 0
	for _, s := range b.wfUI.progress.Steps {
		if s.Status == "done" {
			doneCnt++
		}
	}
	return mcp.JSONResult(map[string]any{
		"ok":         true,
		"id":         b.wfUI.progress.ID,
		"done":       doneCnt,
		"total":      len(b.wfUI.progress.Steps),
		"elapsedSec": b.wfUI.progress.ElapsedMs / 1000,
	}), nil
}

func (b *Bundle) handleAskUserChoice(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action", "ask")))
	waitSec := intArg(args, "wait_sec", 45)
	if waitSec < 3 {
		waitSec = 3
	}
	if waitSec > 55 {
		waitSec = 55
	}

	switch action {
	case "cancel":
		pid := strings.TrimSpace(strArg(args, "prompt_id", ""))
		if pid == "" {
			return nil, errors.New("prompt_id is required for cancel")
		}
		ok, msg := b.AnswerWorkflowChoice(pid, nil, "cancelled by assistant", true)
		return mcp.JSONResult(map[string]any{"ok": ok, "message": msg}), nil

	case "wait":
		pid := strings.TrimSpace(strArg(args, "prompt_id", ""))
		if pid == "" {
			return nil, errors.New("prompt_id is required for wait")
		}
		b.wfUI.mu.Lock()
		p, ok := b.wfUI.choices[pid]
		b.wfUI.mu.Unlock()
		if !ok {
			return nil, fmt.Errorf("prompt not found: %s", pid)
		}
		return b.waitChoicePrompt(ctx, p, time.Duration(waitSec)*time.Second), nil

	case "ask":
		var questions []ChoiceQuestion
		if rawQs, ok := args["questions"].([]any); ok && len(rawQs) > 0 {
			for _, item := range rawQs {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				qText := strings.TrimSpace(strArg(m, "question", ""))
				opts := strSliceArg(m, "options")
				if qText != "" && len(opts) > 0 {
					questions = append(questions, ChoiceQuestion{
						Question:    qText,
						Options:     opts,
						MultiSelect: boolArg(m, "multi_select", false),
					})
				}
			}
		}
		if len(questions) == 0 {
			qText := strings.TrimSpace(strArg(args, "question", ""))
			opts := strSliceArg(args, "options")
			if qText != "" && len(opts) > 0 {
				questions = append(questions, ChoiceQuestion{
					Question:    qText,
					Options:     opts,
					MultiSelect: boolArg(args, "multi_select", false),
				})
			}
		}
		if len(questions) == 0 {
			return nil, errors.New("at least one question with non-empty options is required")
		}

		title := strings.TrimSpace(strArg(args, "title", ""))
		if title == "" {
			title = "请确认你的选择"
		}
		allowCustom := boolArg(args, "allow_custom", true)

		p := &ChoicePrompt{
			ID:          randomUIID("ask"),
			Title:       title,
			Questions:   questions,
			AllowCustom: allowCustom,
			Status:      "pending",
			CreatedAt:   time.Now().Format(time.RFC3339),
			doneCh:      make(chan struct{}),
		}

		b.wfUI.mu.Lock()
		b.wfUI.choices[p.ID] = p
		b.wfUI.choiceOrder = append(b.wfUI.choiceOrder, p.ID)
		// Cap history to 30 prompts
		if len(b.wfUI.choiceOrder) > 30 {
			oldID := b.wfUI.choiceOrder[0]
			b.wfUI.choiceOrder = b.wfUI.choiceOrder[1:]
			if old, ok := b.wfUI.choices[oldID]; ok && old.Status != "pending" {
				delete(b.wfUI.choices, oldID)
			}
		}
		b.wfUI.mu.Unlock()

		b.log.Info("workflow", "Opened interactive user choice card", map[string]any{
			"prompt_id": p.ID,
			"title":     p.Title,
			"questions": len(p.Questions),
		})
		return b.waitChoicePrompt(ctx, p, time.Duration(waitSec)*time.Second), nil

	default:
		return nil, fmt.Errorf("unknown ask_user_choice action: %s", action)
	}
}

func (b *Bundle) waitChoicePrompt(ctx context.Context, p *ChoicePrompt, dur time.Duration) *mcp.ToolResult {
	timer := time.NewTimer(dur)
	defer timer.Stop()
	select {
	case <-p.doneCh:
	case <-timer.C:
	case <-ctx.Done():
	}

	b.wfUI.mu.Lock()
	snap := p.clone()
	status := p.Status
	b.wfUI.mu.Unlock()

	if status == "pending" {
		snap["ok"] = true
		snap["message"] = "The interactive choice card is displayed in the user's Gemini Web / Dashboard UI and still awaiting their click. You may call ask_user_choice(action='wait', prompt_id='" + p.ID + "') once more to keep waiting, or pause politely for their selection."
		return mcp.JSONResult(snap)
	}
	snap["ok"] = true
	return mcp.JSONResult(snap)
}

func strSliceArg(args map[string]any, key string) []string {
	raw, ok := args[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, it := range raw {
		s := strings.TrimSpace(fmt.Sprint(it))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// WorkflowSnapshot returns live progress and pending interactive choices for Admin UI & Gemini Web extension.
func (b *Bundle) WorkflowSnapshot() map[string]any {
	b.wfUI.mu.Lock()
	defer b.wfUI.mu.Unlock()

	var prog any = nil
	if b.wfUI.progress != nil && b.wfUI.progress.Active {
		cp := *b.wfUI.progress
		cp.Steps = append([]ProgressStep(nil), b.wfUI.progress.Steps...)
		if !b.wfUI.startedTime.IsZero() {
			// Freeze elapsed once all steps are terminal
			running := false
			for _, s := range cp.Steps {
				if s.Status == "pending" || s.Status == "in_progress" {
					running = true
					break
				}
			}
			if running {
				cp.ElapsedMs = time.Since(b.wfUI.startedTime).Milliseconds()
			}
		}
		prog = cp
	}

	pending := make([]map[string]any, 0)
	for _, id := range b.wfUI.choiceOrder {
		if p, ok := b.wfUI.choices[id]; ok && p.Status == "pending" {
			pending = append(pending, p.clone())
		}
	}
	return map[string]any{
		"progress":       prog,
		"pendingChoices": pending,
	}
}

// ClearWorkflowProgress hides/resets the active progress checklist.
func (b *Bundle) ClearWorkflowProgress() {
	b.wfUI.mu.Lock()
	defer b.wfUI.mu.Unlock()
	if b.wfUI.progress != nil {
		b.wfUI.progress.Active = false
	}
}

// AnswerWorkflowChoice resolves a pending interactive choice card from the UI/extension.
func (b *Bundle) AnswerWorkflowChoice(id string, answers []ChoiceAnswer, note string, cancelled bool) (bool, string) {
	b.wfUI.mu.Lock()
	p, ok := b.wfUI.choices[id]
	if !ok {
		b.wfUI.mu.Unlock()
		return false, "choice prompt not found"
	}
	if p.Status != "pending" {
		b.wfUI.mu.Unlock()
		return true, "already resolved"
	}
	if cancelled {
		p.Status = "cancelled"
	} else {
		p.Status = "answered"
		p.Answers = answers
	}
	p.Note = strings.TrimSpace(note)
	p.AnsweredAt = time.Now().Format(time.RFC3339)
	b.wfUI.mu.Unlock()

	p.closeDone()
	b.log.Info("workflow", "Resolved interactive user choice card", map[string]any{
		"prompt_id": id,
		"status":    p.Status,
	})
	return true, p.Status
}

// AnswerWorkflowChoiceJSON decodes answers JSON from HTTP handlers cleanly without cross-package type coupling.
func (b *Bundle) AnswerWorkflowChoiceJSON(id string, rawAnswers []byte, note string, cancelled bool) (bool, string) {
	var parsed []ChoiceAnswer
	if len(rawAnswers) > 0 {
		_ = json.Unmarshal(rawAnswers, &parsed)
	}
	return b.AnswerWorkflowChoice(id, parsed, note, cancelled)
}
