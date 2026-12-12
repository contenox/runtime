package acpsvc

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/contenox/runtime/libacp"
	"github.com/contenox/runtime/runtime/approvalflow"
	"github.com/contenox/runtime/runtime/taskengine"
)

func (t *Transport) translateEvents(ctx context.Context, sid libacp.SessionID, ch <-chan []byte) {
	for payload := range ch {
		t.publishEvent(ctx, sid, payload)
	}
}

func (t *Transport) publishEvent(ctx context.Context, sid libacp.SessionID, payload []byte) {
	var ev taskengine.TaskEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}
	if ev.Kind == taskengine.TaskEventContextShift || ev.Kind == taskengine.TaskEventTokenUsage {
		sess, _ := t.sessionFor(sid)
		t.recordContextEvent(ctx, sess, ev)
	}
	switch ev.Kind {
	case taskengine.TaskEventContextShift:
		if ev.ContextShift != nil {
			t.sendUpdate(ctx, contextShiftNotification(sid, ev))
		}
	case taskengine.TaskEventStepChunk:
		if !taskengine.IsAssistantProseHandler(ev.TaskHandler) {
			return
		}
		if ev.Content != "" {
			t.sendUpdate(ctx, libacp.SessionNotification{
				SessionID: sid,
				Update:    libacp.NewAgentMessageChunk(ev.Content),
			})
		}
		if ev.Thinking != "" {
			t.sendUpdate(ctx, libacp.SessionNotification{
				SessionID: sid,
				Update:    libacp.NewAgentThoughtChunk(ev.Thinking),
			})
		}
	case taskengine.TaskEventStepStarted:
		if taskengine.IsToolBearingHandler(ev.TaskHandler) {
			return
		}
		t.sendUpdate(ctx, toolCallNotification(sid, ev, libacp.ToolCallStatusInProgress))
	case taskengine.TaskEventStepCompleted:
		if taskengine.IsToolBearingHandler(ev.TaskHandler) {
			return
		}
		t.sendUpdate(ctx, toolCallNotification(sid, ev, libacp.ToolCallStatusCompleted))
	case taskengine.TaskEventStepFailed:
		if taskengine.IsToolBearingHandler(ev.TaskHandler) {
			return
		}
		t.sendUpdate(ctx, toolCallNotification(sid, ev, libacp.ToolCallStatusFailed))
	case taskengine.TaskEventPrint:
		if ev.Content != "" {
			t.sendUpdate(ctx, libacp.SessionNotification{
				SessionID: sid,
				Update:    libacp.NewAgentMessageChunk(ev.Content),
			})
		}
	case taskengine.TaskEventToolCallPending:
		id := t.toolCallWireID(sid, ev, false)
		t.sendToolCallUpdateGuarded(ctx, sid, id, toolCallPendingNotification(sid, ev, id))
	case taskengine.TaskEventToolCall:
		id := t.toolCallWireID(sid, ev, true)
		t.sendToolCallUpdateGuarded(ctx, sid, id, toolCallUpdateNotification(sid, ev, id))
		if note, ok := planUpdateNotification(sid, ev); ok {
			t.sendUpdate(ctx, note)
		}
	case taskengine.TaskEventTokenUsage:
		used := ev.TokenUsed
		size := ev.TokenSize
		if size <= 0 {
			if s, ok := t.sessionFor(sid); ok && s != nil {
				if eff := s.effectiveTokenLimit(); eff > 0 {
					size = eff
				}
			}
		}
		if size > 0 || used > 0 {
			t.sendUpdate(ctx, libacp.SessionNotification{
				SessionID: sid,
				Update: libacp.SessionUpdate{
					SessionUpdate: libacp.SessionUpdateUsageUpdate,
					Used:          used,
					Size:          size,
				},
			})
		}
	}
}

func toolCallInProgressNotification(sid libacp.SessionID, ev taskengine.TaskEvent) libacp.SessionNotification {
	return libacp.SessionNotification{
		SessionID: sid,
		Update: libacp.SessionUpdate{
			SessionUpdate: libacp.SessionUpdateToolCallUpdate,
			ToolCallID:    fallbackToolCallID(ev),
			Kind:          toolKindFor(ev.ToolName),
			Status:        libacp.ToolCallStatusInProgress,
		},
	}
}

func toolCallNotification(sid libacp.SessionID, ev taskengine.TaskEvent, status libacp.ToolCallStatus) libacp.SessionNotification {
	update := libacp.SessionUpdate{
		SessionUpdate: libacp.SessionUpdateToolCallUpdate,
		ToolCallID:    ev.TaskID,
		Title:         taskTitle(ev),
		Kind:          libacp.ToolKindOther,
		Status:        status,
	}
	if ev.Error != "" {
		update.Meta = json.RawMessage(`{"error":` + jsonString(ev.Error) + `}`)
	}
	return libacp.SessionNotification{SessionID: sid, Update: update}
}

func routeNotification(sid libacp.SessionID, ev taskengine.TaskEvent) libacp.SessionNotification {
	update := libacp.SessionUpdate{
		SessionUpdate: libacp.SessionUpdateToolCall,
		ToolCallID:    ev.TaskID + "-" + strconv.FormatInt(ev.Timestamp.UnixNano(), 10),
		Title:         "Routed to " + ev.Transition,
		Kind:          libacp.ToolKindOther,
		Status:        libacp.ToolCallStatusCompleted,
	}
	return libacp.SessionNotification{SessionID: sid, Update: update}
}

func toolCallPendingNotification(sid libacp.SessionID, ev taskengine.TaskEvent, toolCallID string) libacp.SessionNotification {
	update := libacp.SessionUpdate{
		SessionUpdate: libacp.SessionUpdateToolCall,
		ToolCallID:    toolCallID,
		Title:         toolCallTitle(ev),
		Kind:          toolKindFor(ev.ToolName),
		Status:        libacp.ToolCallStatusPending,
	}
	if raw, err := json.Marshal(ev.ApprovalArgs); err == nil && len(ev.ApprovalArgs) > 0 {
		update.RawInput = raw
	}
	if locs := toolCallLocations(ev); len(locs) > 0 {
		update.Locations = locs
	}
	return libacp.SessionNotification{SessionID: sid, Update: update}
}

func toolCallUpdateNotification(sid libacp.SessionID, ev taskengine.TaskEvent, toolCallID string) libacp.SessionNotification {
	status := libacp.ToolCallStatusCompleted
	if ev.Error != "" {
		status = libacp.ToolCallStatusFailed
	}

	update := libacp.SessionUpdate{
		SessionUpdate: libacp.SessionUpdateToolCallUpdate,
		ToolCallID:    toolCallID,
		Title:         toolCallTitle(ev),
		Kind:          toolKindFor(ev.ToolName),
		Status:        status,
	}

	if raw, err := json.Marshal(ev.ApprovalArgs); err == nil && len(ev.ApprovalArgs) > 0 {
		update.RawInput = raw
	}
	if ev.Content != "" {
		update.RawOutput = json.RawMessage(jsonString(ev.Content))
	}

	if diff := diffContentFromEvent(ev); diff != nil {
		update.ToolContent = []libacp.ToolCallContent{*diff}
	}

	if ev.Error != "" && len(update.ToolContent) == 0 {
		block := libacp.NewTextContent(ev.Error)
		update.ToolContent = []libacp.ToolCallContent{{
			Type:    libacp.ToolCallContentRegular,
			Content: &block,
		}}
	}

	if locs := toolCallLocations(ev); len(locs) > 0 {
		update.Locations = locs
	}

	if ev.Error != "" {
		update.Meta = json.RawMessage(`{"error":` + jsonString(ev.Error) + `}`)
	}

	return libacp.SessionNotification{SessionID: sid, Update: update}
}

func toolCallIDFromCtx(ctx context.Context) string {
	v, _ := ctx.Value(taskengine.ContextKeyToolCallID).(string)
	return v
}

func terminalAttachNotification(sid libacp.SessionID, toolCallID, terminalID, title string) libacp.SessionNotification {
	return libacp.SessionNotification{
		SessionID: sid,
		Update: libacp.SessionUpdate{
			SessionUpdate: libacp.SessionUpdateToolCall,
			ToolCallID:    toolCallID,
			Title:         title,
			Kind:          libacp.ToolKindExecute,
			Status:        libacp.ToolCallStatusInProgress,
			ToolContent: []libacp.ToolCallContent{
				{Type: libacp.ToolCallContentTerminal, TerminalID: terminalID},
			},
		},
	}
}

func fallbackToolCallID(ev taskengine.TaskEvent) string {
	if ev.ApprovalID != "" {
		return ev.ApprovalID
	}
	if ev.ToolName != "" {
		return ev.ToolName
	}
	return ev.TaskID
}

func toolCallTitle(ev taskengine.TaskEvent) string {
	if ev.ToolName != "" {
		if summary := summarizeToolCallArgs(ev.ToolName, ev.ApprovalArgs); summary != "" {
			return ev.ToolName + ": " + summary
		}
		return ev.ToolName
	}
	return taskTitle(ev)
}

func summarizeToolCallArgs(toolName string, args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	base := toolName
	if idx := strings.LastIndex(toolName, "."); idx >= 0 {
		base = toolName[idx+1:]
	}

	asString := func(key string) string {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
		return ""
	}
	asStringSlice := func(key string) []string {
		v, ok := args[key]
		if !ok {
			return nil
		}
		arr, ok := v.([]any)
		if !ok {
			return nil
		}
		out := make([]string, 0, len(arr))
		for _, x := range arr {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}

	var summary string
	switch base {
	case "exec", "run", "execute", "local_shell":
		cmd := asString("command")
		if cmd == "" {
			break
		}
		parts := []string{cmd}
		if a := asString("args"); a != "" {
			parts = append(parts, a)
		} else {
			parts = append(parts, asStringSlice("args")...)
		}
		summary = strings.Join(parts, " ")
	case "read_file", "read_file_range", "read_image", "write_file", "generate_image", "generate_video", "stat_file", "list_dir", "delete_file":
		summary = asString("path")
	case "grep":
		if p := asString("pattern"); p != "" {
			if path := asString("path"); path != "" {
				summary = p + " in " + path
			} else {
				summary = p
			}
		}
	case "workspace_search", "native-workspace_workspace_search":
		summary = asString("question")
	case "sed":
		if path := asString("path"); path != "" {
			if pat := asString("pattern"); pat != "" {
				summary = pat + " in " + path
			} else {
				summary = path
			}
		}
	case "fetch_url", "fetch", "http_get":
		summary = asString("url")
	}

	if summary == "" {
		return ""
	}
	summary = strings.TrimSpace(strings.ReplaceAll(summary, "\n", " "))
	const maxRunes = 80
	if r := []rune(summary); len(r) > maxRunes {
		summary = string(r[:maxRunes-1]) + "…"
	}
	return summary
}

func toolKindFor(toolName string) libacp.ToolKind {
	for _, prefix := range []string{"browser.", "browser_"} {
		if tool, ok := strings.CutPrefix(toolName, prefix); ok {
			return approvalflow.ToolKindFor("browser", tool)
		}
	}
	if toolName == "" {
		return libacp.ToolKindOther
	}
	base := toolName
	if idx := strings.Index(toolName, "."); idx >= 0 {
		base = toolName[idx+1:]
	}
	// The ACP tool names are flattened to native-git_git_diff; the dotted form
	// is what the approval path uses.
	base = strings.TrimPrefix(base, "native-git_")
	if kind, ok := gitToolKind(base); ok {
		return kind
	}
	switch {
	case base == "workspace_search" || base == "native-workspace_workspace_search":
		return libacp.ToolKindSearch
	case strings.HasPrefix(base, "read"), strings.HasPrefix(base, "stat"), strings.HasPrefix(base, "list"), strings.HasPrefix(base, "grep"):
		return libacp.ToolKindRead
	case strings.HasPrefix(base, "write"), base == "sed":
		return libacp.ToolKindEdit
	case strings.HasPrefix(base, "delete"):
		return libacp.ToolKindDelete
	case strings.HasPrefix(base, "move"):
		return libacp.ToolKindMove
	case strings.HasPrefix(base, "fetch"), strings.HasPrefix(base, "http"):
		return libacp.ToolKindFetch
	case strings.HasPrefix(toolName, "local_shell."), strings.HasPrefix(base, "exec"), strings.HasPrefix(base, "run"):
		return libacp.ToolKindExecute
	}
	return libacp.ToolKindOther
}

// gitToolKind classifies the native git toolset by what the call does to the
// repository: inspection is a read, index/history changes are edits, a branch
// switch is a mode switch, and discarding working-tree changes is a delete.
func gitToolKind(name string) (libacp.ToolKind, bool) {
	switch name {
	case "git_status", "git_diff", "git_log", "git_show", "git_branch_list", "git_blame", "github_pulls", "github_pull", "github_files", "github_comments":
		return libacp.ToolKindRead, true
	case "git_add", "git_commit":
		return libacp.ToolKindEdit, true
	case "git_checkout_branch":
		return libacp.ToolKindEdit, true
	case "git_restore":
		return libacp.ToolKindDelete, true
	}
	return libacp.ToolKindOther, false
}

func toolCallLocations(ev taskengine.TaskEvent) []libacp.ToolCallLocation {
	path := ""
	if diff := diffContentFromEvent(ev); diff != nil && diff.Path != "" {
		path = diff.Path
	} else if p, ok := ev.ApprovalArgs["path"].(string); ok {
		path = strings.TrimSpace(p)
	}
	if path == "" {
		return nil
	}
	return []libacp.ToolCallLocation{{Path: path}}
}

func diffContentFromEvent(ev taskengine.TaskEvent) *libacp.ToolCallContent {
	if ev.ToolDiffPath != "" && ev.ToolDiffOldText != ev.ToolDiffNewText {
		return &libacp.ToolCallContent{
			Type:    libacp.ToolCallContentDiff,
			Path:    ev.ToolDiffPath,
			OldText: ev.ToolDiffOldText,
			NewText: ev.ToolDiffNewText,
		}
	}
	return diffContentFromResult(ev.Content)
}

func diffContentFromResult(content string) *libacp.ToolCallContent {
	if content == "" {
		return nil
	}
	var fw struct {
		Path    string `json:"path"`
		Written bool   `json:"written"`
		OldText string `json:"old_text"`
		NewText string `json:"new_text"`
	}
	if err := json.Unmarshal([]byte(content), &fw); err != nil {
		return nil
	}
	if fw.Path == "" || !fw.Written {
		return nil
	}
	return &libacp.ToolCallContent{
		Type:    libacp.ToolCallContentDiff,
		Path:    fw.Path,
		OldText: fw.OldText,
		NewText: fw.NewText,
	}
}

func taskTitle(ev taskengine.TaskEvent) string {
	if ev.TaskID != "" {
		return ev.TaskID + " (" + ev.TaskHandler + ")"
	}
	return ev.TaskHandler
}

func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}
