package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
)

func redactMemoryValue(v any) any {
	switch val := v.(type) {
	case string:
		return observer.RedactString(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveKey(k) {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = redactMemoryValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactMemoryValue(item)
		}
		return out
	default:
		return v
	}
}

func parseMemoryWriteParams(input map[string]any, task *core.Task) (core.MemoryRecord, int, bool, error) {
	scope, _ := input["scope"].(string)
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = core.MemoryScopeWorkspace
	}
	scopeID, _ := input["scopeId"].(string)
	scopeID = strings.TrimSpace(scopeID)
	if scope == core.MemoryScopeAgent {
		if scopeID == "" {
			if aid, _ := input["agentId"].(string); strings.TrimSpace(aid) != "" {
				scopeID = strings.TrimSpace(aid)
			} else if task != nil && task.AgentID != "" {
				scopeID = task.AgentID
			}
		}
		if scopeID == "" {
			return core.MemoryRecord{}, 0, false, fmt.Errorf("%w: agent-scoped memory requires scopeId or agentId", ErrNotApplied)
		}
	} else if scope == core.MemoryScopeWorkspace {
		scopeID = ""
	} else {
		return core.MemoryRecord{}, 0, false, fmt.Errorf("%w: invalid memory scope %q", ErrNotApplied, scope)
	}
	kind, _ := input["kind"].(string)
	kind = strings.ToLower(strings.TrimSpace(kind))
	key, _ := input["key"].(string)
	key = strings.TrimSpace(key)
	if kind == "" || key == "" {
		return core.MemoryRecord{}, 0, false, fmt.Errorf("%w: memory kind and key are required", ErrNotApplied)
	}
	rawData, ok := input["data"].(map[string]any)
	if !ok || rawData == nil {
		return core.MemoryRecord{}, 0, false, fmt.Errorf("%w: memory data object is required", ErrNotApplied)
	}
	redacted, _ := redactMemoryValue(rawData).(map[string]any)
	tags := parseStringSliceInput(input["tags"])

	expectedVersion := 0
	switch v := input["expectedVersion"].(type) {
	case float64:
		expectedVersion = int(v)
	case int:
		expectedVersion = v
	}
	var expiresAt *time.Time
	switch v := input["ttlSeconds"].(type) {
	case float64:
		if v > 0 {
			t := time.Now().UTC().Add(time.Duration(v) * time.Second)
			expiresAt = &t
		}
	case int:
		if v > 0 {
			t := time.Now().UTC().Add(time.Duration(v) * time.Second)
			expiresAt = &t
		}
	}
	sourceRef, _ := input["sourceRef"].(string)
	sourceURL, _ := input["sourceUrl"].(string)
	dedupe, _ := input["deduplicateByContent"].(bool)

	rec := core.MemoryRecord{
		Scope:   scope,
		ScopeID: scopeID,
		Kind:    kind,
		Key:     key,
		Data:    redacted,
		Tags:    tags,
		Provenance: core.MemoryProvenance{
			SourceRef: observer.RedactString(strings.TrimSpace(sourceRef)),
			SourceURL: strings.TrimSpace(sourceURL),
		},
		ExpiresAt: expiresAt,
	}
	return rec, expectedVersion, dedupe, nil
}

type memoryWorker struct {
	executor  *Executor
	operation string // memory.write, memory.read, memory.delete
}

func (w memoryWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	callerAgent, _ := task.Input["callerAgentId"].(string)
	callerAgent = strings.TrimSpace(callerAgent)
	if task.AgentID != "" {
		if callerAgent != "" && callerAgent != task.AgentID {
			return nil, fmt.Errorf("%w: callerAgentId %q does not match bound agent %q", ErrNotApplied, callerAgent, task.AgentID)
		}
		callerAgent = task.AgentID
	}
	actor := ActorFrom(ctx)
	if actor == "" && execCtx != nil {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}

	switch w.operation {
	case "memory.write":
		rec, expectedVersion, dedupe, err := parseMemoryWriteParams(task.Input, task)
		if err != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "memory", w.operation, "", observer.RedactString(err.Error()))
			return nil, err
		}
		if rec.Scope == core.MemoryScopeAgent && callerAgent != "" && rec.ScopeID != callerAgent {
			return nil, fmt.Errorf("%w: agent %q cannot write private memory for %q", ErrNotApplied, callerAgent, rec.ScopeID)
		}
		rec.Provenance.RunID = task.RunID
		rec.Provenance.WorkflowID = task.WorkflowID
		rec.Provenance.TaskID = task.ID
		rec.Provenance.AgentID = callerAgent
		rec.Provenance.Actor = actor

		if dedupe && expectedVersion == 0 {
			// Compute hash by checking existing active entries in same scope/kind after normalizing via PutMemory-compatible JSON.
			existing, err := w.executor.store.ListMemories(ctx, core.MemoryQuery{
				Scope:          rec.Scope,
				ScopeID:        rec.ScopeID,
				CallerAgentID:  rec.ScopeID,
				IncludePrivate: rec.Scope == core.MemoryScopeAgent,
				Kind:           rec.Kind,
				Limit:          200,
			})
			if err != nil {
				return nil, err
			}
			raw, _ := json.Marshal(rec.Data)
			sum := sha256.Sum256(raw)
			hash := hex.EncodeToString(sum[:])
			for _, cur := range existing {
				if cur.DedupeHash == hash {
					return map[string]any{"record": cur, "duplicate": true}, nil
				}
			}
		}

		saved, err := w.executor.store.PutMemory(ctx, rec, expectedVersion)
		if err != nil {
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "memory", rec.Scope+"/"+rec.Kind+"/"+rec.Key, "", observer.RedactString(err.Error()))
			return nil, fmt.Errorf("%w: %w", ErrNotApplied, err)
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "memory", saved.Scope+"/"+saved.Kind+"/"+saved.Key, saved.ID, "")
		return map[string]any{"record": saved, "duplicate": false}, nil

	case "memory.read":
		scope, _ := task.Input["scope"].(string)
		scope = strings.ToLower(strings.TrimSpace(scope))
		scopeID, _ := task.Input["scopeId"].(string)
		scopeID = strings.TrimSpace(scopeID)
		if scope == core.MemoryScopeAgent {
			if scopeID == "" {
				scopeID = callerAgent
			}
			if scopeID == "" {
				return nil, fmt.Errorf("%w: agent-scoped memory read requires scopeId or callerAgentId", ErrNotApplied)
			}
			if callerAgent != "" && scopeID != callerAgent {
				return nil, fmt.Errorf("%w: agent %q cannot read private memory for %q", ErrNotApplied, callerAgent, scopeID)
			}
		}
		kind, _ := task.Input["kind"].(string)
		key, _ := task.Input["key"].(string)
		tag, _ := task.Input["tag"].(string)
		limit := 50
		switch v := task.Input["limit"].(type) {
		case float64:
			if int(v) > 0 {
				limit = int(v)
			}
		case int:
			if v > 0 {
				limit = v
			}
		}
		effectiveCaller := callerAgent
		if effectiveCaller == "" && scope == core.MemoryScopeAgent {
			effectiveCaller = scopeID
		}
		records, err := w.executor.store.ListMemories(ctx, core.MemoryQuery{
			Scope:         scope,
			ScopeID:       scopeID,
			CallerAgentID: effectiveCaller,
			Kind:          kind,
			Key:           key,
			Tag:           tag,
			Limit:         limit,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"records": records, "count": len(records)}, nil

	case "memory.delete":
		id, _ := task.Input["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			return nil, fmt.Errorf("%w: memory id is required", ErrNotApplied)
		}
		cur, err := w.executor.store.GetMemory(ctx, id)
		if err != nil {
			return nil, err
		}
		if cur.Scope == core.MemoryScopeAgent && callerAgent != "" && cur.ScopeID != callerAgent {
			return nil, fmt.Errorf("%w: agent %q cannot delete private memory for %q", ErrNotApplied, callerAgent, cur.ScopeID)
		}
		if err := w.executor.store.DeleteMemory(ctx, id); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotApplied, err)
		}
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "memory", cur.Scope+"/"+cur.Kind+"/"+cur.Key, id, "")
		return map[string]any{"deleted": true, "id": id}, nil
	}
	return nil, fmt.Errorf("%w: unsupported memory operation %q", ErrNotApplied, w.operation)
}
