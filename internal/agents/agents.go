package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
)

// AgentRole defines the role of an agent.
type AgentRole string

const (
	RolePlanner    AgentRole = "PLANNER"
	RoleResearcher AgentRole = "RESEARCHER"
	RoleExecutor   AgentRole = "EXECUTOR"
	RoleReviewer   AgentRole = "REVIEWER"
	RoleEvaluator  AgentRole = "EVALUATOR"
)

// Agent represents a runtime entity with specific configuration.
type Agent struct {
	ID           string
	Name         string
	Description  string
	Role         AgentRole
	SystemPrompt string
	Model        string
	Provider     string
	Tools        []string // List of tool names this agent can use
	Config       map[string]any
	Memory       core.Memory

	mu sync.RWMutex
}

// Clone returns a copy of the agent definition with a fresh mutex.
func (a *Agent) Clone() *Agent {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return &Agent{
		ID:           a.ID,
		Name:         a.Name,
		Description:  a.Description,
		Role:         a.Role,
		SystemPrompt: a.SystemPrompt,
		Model:        a.Model,
		Provider:     a.Provider,
		Tools:        core.DeepCopyStringSlice(a.Tools),
		Config:       core.DeepCopyMap(a.Config),
		Memory:       a.Memory,
	}
}

// AgentRegistry manages agent definitions.
type AgentRegistry struct {
	agents map[string]*Agent
	mu     sync.RWMutex
}

func NewAgentRegistry() *AgentRegistry {
	return &AgentRegistry{
		agents: make(map[string]*Agent),
	}
}

func (r *AgentRegistry) Register(a *Agent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.agents[a.ID]; exists {
		return fmt.Errorf("agent already exists: %s", a.ID)
	}
	r.agents[a.ID] = a
	return nil
}

func (r *AgentRegistry) Get(id string) (*Agent, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, exists := r.agents[id]
	return a, exists
}

func (r *AgentRegistry) List() []*Agent {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]*Agent, 0, len(r.agents))
	for _, a := range r.agents {
		list = append(list, a)
	}
	return list
}

// AgentExecutor is responsible for executing tasks using an agent.
type ProviderResolver interface {
	Provider(context.Context, string, string, string) (providers.Provider, error)
}

// FinishUsage settles a dispatched generation with the usage it reported and its outcome.
type FinishUsage func(ctx context.Context, usage providers.TokenUsage, callErr error) error

type UsageBudgetHook interface {
	Reserve(ctx context.Context, provider, model string, task *core.Task, req *providers.GenerateRequest) (FinishUsage, error)
}

type ToolInvoker interface {
	ToolDefinitions(ctx context.Context, agentID string, names []string) ([]providers.ToolDefinition, error)
	Invoke(ctx context.Context, agentID string, task *core.Task, toolName string, args map[string]any) (map[string]any, error)
}

type AgentExecutor struct {
	managedOnly        bool
	resolver           ProviderResolver
	budgetHook         UsageBudgetHook
	toolInvoker        ToolInvoker
	actor              string
	workspaceID        string
	eventSink          func(context.Context, events.Event)
	generationObserver func(time.Duration, error)
	registry           *AgentRegistry
	artifactRegistry   *core.ArtifactRegistry
	artifactView       *core.ArtifactView
	eventBus           *events.EventBus
}

func NewAgentExecutor(r *AgentRegistry, ar *core.ArtifactRegistry, eb *events.EventBus) *AgentExecutor {
	return &AgentExecutor{
		registry:         r,
		artifactRegistry: ar,
		eventBus:         eb,
	}
}

func (e *AgentExecutor) WithManagedProviders(required bool) *AgentExecutor {
	e.managedOnly = required
	return e
}

func (e *AgentExecutor) WithProviderResolver(resolver ProviderResolver) *AgentExecutor {
	e.resolver = resolver
	return e
}

func (e *AgentExecutor) WithEventSink(sink func(context.Context, events.Event)) *AgentExecutor {
	e.eventSink = sink
	return e
}

// WithGenerationObserver observes model calls after dispatch and before usage settlement.
func (e *AgentExecutor) WithGenerationObserver(observer func(time.Duration, error)) *AgentExecutor {
	e.generationObserver = observer
	return e
}

func (e *AgentExecutor) WithArtifactView(view *core.ArtifactView) *AgentExecutor {
	e.artifactView = view
	return e
}

func (e *AgentExecutor) WithBudgetHook(hook UsageBudgetHook) *AgentExecutor {
	e.budgetHook = hook
	return e
}

func (e *AgentExecutor) storeWorkspaceID() string {
	return e.workspaceID
}

func (e *AgentExecutor) WithCorrelation(workspaceID, actor string) *AgentExecutor {
	e.workspaceID = workspaceID
	e.actor = actor
	return e
}

func (e *AgentExecutor) WithToolInvoker(invoker ToolInvoker) *AgentExecutor {
	e.toolInvoker = invoker
	return e
}

func (e *AgentExecutor) Execute(ctx context.Context, agentID string, task *core.Task) (map[string]any, error) {
	agent, exists := e.registry.Get(agentID)
	if !exists {
		return nil, fmt.Errorf("agent not found: %s", agentID)
	}

	fmt.Printf("[AgentExecutor] Agent %s (%s) is executing task: %s\n", agent.Name, agent.Role, task.Name)

	if agent.Provider != "" {
		var provider providers.Provider
		var err error
		if task.Options != nil && task.Options.Credential != "" {
			if e.resolver == nil {
				return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("credential vault is disabled")}
			}
			provider, err = e.resolver.Provider(ctx, task.Options.Credential, agent.ID, agent.Provider)
		} else if e.managedOnly {
			err = fmt.Errorf("workspace requires a scoped provider credential")
		} else {
			provider, err = providers.Get(agent.Provider)
		}
		if err != nil {
			return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("resolve provider for agent %s: %w", agent.Name, err)}
		}

		var artifacts []*core.Artifact
		if e.artifactView != nil {
			artifacts = e.artifactView.List()
		} else if e.artifactRegistry != nil {
			artifacts = e.artifactRegistry.ListByRun(task.WorkflowID, task.RunID)
		}
		req, err := prepareRequestWithWorkspace(agent, task, provider.Capabilities(), artifacts, e.storeWorkspaceID())
		if err != nil {
			return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: err}
		}

		if e.toolInvoker != nil && provider.Capabilities().SupportsTools && len(agent.Tools) > 0 {
			if toolDefs, tErr := e.toolInvoker.ToolDefinitions(ctx, agent.ID, agent.Tools); tErr == nil && len(toolDefs) > 0 {
				req.Tools = toolDefs
			}
		}

		var resp *providers.GenerateResponse
		var latency time.Duration
		var totalUsage providers.TokenUsage
		var receivedResponse bool
		defer func() {
			if receivedResponse {
				e.publishUsage(ctx, task, agent, totalUsage, latency)
			}
		}()
		const maxToolRounds = 5
		for round := 0; round <= maxToolRounds; round++ {
			if round > 0 && e.resolver != nil && task.Options != nil && task.Options.Credential != "" {
				rechecked, rErr := e.resolver.Provider(ctx, task.Options.Credential, agent.ID, agent.Provider)
				if rErr != nil {
					return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: fmt.Errorf("credential unavailable for generation round %d: %w", round, rErr)}
				}
				provider = rechecked
			}
			dispatch := req
			var finishUsage FinishUsage
			if e.budgetHook != nil {
				finishUsage, err = e.budgetHook.Reserve(ctx, agent.Provider, agent.Model, task, &dispatch)
				if err != nil {
					return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: err}
				}
			}

			started := time.Now()
			resp, err = provider.Generate(ctx, dispatch)
			elapsed := time.Since(started)
			latency += elapsed
			if err == nil && resp == nil {
				err = &providers.GenerationFailure{Kind: providers.FailureResponse, Err: fmt.Errorf("provider %s returned no generation response", agent.Provider)}
			}
			if e.generationObserver != nil {
				e.generationObserver(elapsed, err)
			}
			var usage providers.TokenUsage
			var reported interface{ ReportedUsage() providers.TokenUsage }
			if resp != nil {
				usage = resp.Usage
			} else if errors.As(err, &reported) {
				usage = reported.ReportedUsage()
			}
			if err == nil || usage != (providers.TokenUsage{}) {
				receivedResponse = true
				totalUsage.PromptTokens += usage.PromptTokens
				totalUsage.CompletionTokens += usage.CompletionTokens
				totalUsage.TotalTokens += usage.TotalTokens
			}
			if finishUsage != nil {
				if finishErr := finishUsage(ctx, usage, err); finishErr != nil {
					return nil, &providers.GenerationFailure{Kind: providers.FailureConfiguration, Err: errors.Join(err, finishErr)}
				}
			}
			if err != nil {
				return nil, fmt.Errorf("LLM generation failed: %w", err)
			}

			if len(resp.ToolCalls) == 0 || e.toolInvoker == nil {
				break
			}
			if round == maxToolRounds {
				return nil, &providers.GenerationFailure{Kind: providers.FailureResponse, Err: fmt.Errorf("exceeded maximum tool call rounds (%d)", maxToolRounds)}
			}
			req.Messages = append(req.Messages, providers.Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls})
			for _, tc := range resp.ToolCalls {
				toolResult, toolErr := e.toolInvoker.Invoke(ctx, agent.ID, task, tc.Name, tc.Arguments)
				if errors.Is(toolErr, core.ErrActionOutcomeUncertain) || errors.Is(toolErr, core.ErrToolApprovalBlocked) {
					return nil, toolErr
				}
				var serialized string
				if toolErr != nil {
					b, _ := json.Marshal(map[string]any{"error": toolErr.Error()})
					serialized = string(b)
				} else {
					b, _ := json.Marshal(toolResult)
					serialized = string(b)
				}
				if len(serialized) > 16<<10 {
					serialized = serialized[:16<<10]
				}
				req.Messages = append(req.Messages, providers.Message{Role: "tool", ToolCallID: tc.ID, Content: serialized})
			}
		}
		result := map[string]any{
			"status": "success",
			"agent":  agent.Name,
			"role":   string(agent.Role),
		}

		// Try to parse content as JSON to map it to task outputs
		var jsonOutput map[string]any
		cleanContent := resp.Content
		if start := strings.Index(cleanContent, "```json"); start != -1 {
			if end := strings.Index(cleanContent[start+7:], "```"); end != -1 {
				cleanContent = cleanContent[start+7 : start+7+end]
			}
		} else if start := strings.Index(cleanContent, "```"); start != -1 {
			if end := strings.Index(cleanContent[start+3:], "```"); end != -1 {
				cleanContent = cleanContent[start+3 : start+3+end]
			}
		}
		cleanContent = strings.TrimSpace(cleanContent)

		if err := json.Unmarshal([]byte(cleanContent), &jsonOutput); err == nil {
			for k, v := range jsonOutput {
				result[k] = v
			}
		} else {
			result["response"] = resp.Content
			result["output"] = resp.Content
		}

		// Intelligent type coercion for the 'response' key based on task schema
		if task.OutputSchema != nil {
			if expectedType, ok := task.OutputSchema["response"]; ok && expectedType == "string" {
				if val, exists := result["response"]; exists {
					if _, isString := val.(string); !isString {
						// Stringify complex objects for string-expected fields
						jsonVal, _ := json.Marshal(val)
						result["response"] = string(jsonVal)
					}
				}
			}
		}

		return result, nil
	}

	return nil, fmt.Errorf("agent %s has no provider configured", agent.ID)
}

func (e *AgentExecutor) publishUsage(ctx context.Context, task *core.Task, agent *Agent, usage providers.TokenUsage, latency time.Duration) {
	if e.eventSink != nil || e.eventBus != nil {
		event := events.Event{
			Type:       events.TaskTokenUsage,
			WorkflowID: task.WorkflowID,
			RunID:      task.RunID,
			TaskID:     task.ID,
			Timestamp:  time.Now(),
			Payload: map[string]any{
				"model":             agent.Model,
				"provider":          agent.Provider,
				"latency_ms":        float64(latency) / float64(time.Millisecond),
				"prompt_tokens":     usage.PromptTokens,
				"completion_tokens": usage.CompletionTokens,
				"total_tokens":      usage.TotalTokens,
				"attempt":           task.Attempt,
			},
		}
		if e.workspaceID != "" {
			event.Payload["workspace_id"] = e.workspaceID
		}
		if e.actor != "" {
			event.Payload["actor"] = e.actor
		}
		if index, ok := task.Input["iteration_index"]; ok {
			event.Payload["iteration"] = index
		}
		if e.eventSink != nil {
			e.eventSink(ctx, event)
		} else {
			e.eventBus.Publish(event)
		}
	}
}
