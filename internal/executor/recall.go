package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	recallItems          = 4
	recallExcerptBytes   = 512
	recallQueryBytes     = 2048
	recallReferenceBytes = 160
)

func redactRecallText(text string) string {
	return providers.RedactEmbeddingText(observer.RedactString(text))
}

func recallText(text string, limit int) string {
	text = redactRecallText(text)
	if len(text) > limit {
		return strings.ToValidUTF8(text[:limit], "") + "…"
	}
	return strings.ToValidUTF8(text, "")
}

func (e *Executor) withAutomaticRecall(ctx context.Context, ec *ExecutionContext, task *core.Task, agentID, privacy string) (*core.Task, error) {
	if task.Options == nil || task.Options.Recall == nil {
		return task, nil
	}
	options := task.Options.Recall
	recalled := make(map[string]any, 2)
	if options.Memory && task.Input["memory_context"] == nil {
		// Inline agents use the task ID as a synthetic ID. Private recall requires
		// an explicit, pinned agent binding.
		callerAgentID := ""
		if task.AgentID == agentID {
			callerAgentID = agentID
		}
		records, err := e.store.ListMemories(ctx, core.MemoryQuery{CallerAgentID: callerAgentID, Limit: recallItems})
		if err != nil {
			return nil, fmt.Errorf("recall memory: %w", err)
		}
		for i := range records {
			record := &records[i]
			raw, err := json.Marshal(observer.RedactPayload(record.Data))
			if err != nil {
				return nil, fmt.Errorf("encode recalled memory: %w", err)
			}
			record.Data = map[string]any{"excerpt": recallText(string(raw), recallExcerptBytes)}
			record.Kind = recallText(record.Kind, recallReferenceBytes)
			record.Key = recallText(record.Key, recallReferenceBytes)
			record.Provenance = core.MemoryProvenance{RunID: recallText(record.Provenance.RunID, recallReferenceBytes)}
		}
		if len(records) > 0 {
			recalled["memory_context"] = records
		}
	}
	if options.Knowledge && task.Input["knowledge_context"] == nil {
		prompt, _ := task.Input["prompt"].(string)
		if strings.TrimSpace(prompt) == "" && ec != nil && ec.runInput != nil {
			prompt = ec.runInput.Goal
		}
		if strings.TrimSpace(prompt) == "" {
			prompt = task.Name + " " + task.Description
		}
		query := recallText(strings.TrimSpace(prompt), recallQueryBytes)
		memberID, role, err := (knowledgeWorker{executor: e}).searchPrincipal(ctx, ec)
		if err != nil {
			return nil, fmt.Errorf("resolve knowledge recall principal: %w", err)
		}
		var vector []float32
		emb := e.activeEmbeddingProvider()
		// An optional recall can stay lexical under a local-only model ceiling.
		if emb != nil && query != "" && providers.CheckEmbeddingPrivacy(emb, privacy) == nil {
			vector, err = embedKnowledgeQuery(ctx, emb, query)
			if err != nil {
				return nil, fmt.Errorf("embed knowledge recall query: %w", err)
			}
		}
		hits, err := e.store.SearchKnowledge(ctx, store.KnowledgeQuery{
			Query: query, QueryVector: vector, MemberID: memberID, Role: role,
			ConnectorID: strings.TrimSpace(options.ConnectorID), Limit: recallItems, RedactSnippet: redactRecallText,
		})
		if err != nil {
			return nil, fmt.Errorf("recall knowledge: %w", err)
		}
		if len(hits) > 0 {
			citations := make([]any, 0, len(hits))
			for _, hit := range hits {
				citations = append(citations, map[string]any{
					"citation": recallText(hit.Citation, recallReferenceBytes),
					"snippet":  recallText(hit.Snippet, recallExcerptBytes),
				})
			}
			recalled["knowledge_context"] = citations
		}
	}
	if len(recalled) == 0 {
		return task, nil
	}
	snapshot := task.Snapshot()
	if snapshot.Input == nil {
		snapshot.Input = make(map[string]any, len(recalled))
	}
	for key, value := range recalled {
		snapshot.Input[key] = value
	}
	return snapshot, nil
}
