package main

import (
	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

// registerLegacyAgents preserves explicit agent IDs in older YAML workflows.
func registerLegacyAgents(ar *agents.AgentRegistry, workflow *core.Workflow) {
	for _, task := range workflow.GetTasks() {
		if _, exists := ar.Get(task.AgentID); exists {
			continue
		}
		switch task.AgentID {
		case "researcher-1":
			_ = ar.Register(&agents.Agent{
				ID:           "researcher-1",
				Name:         "Test Researcher",
				Role:         agents.RoleResearcher,
				Model:        "llama-3.1-8b-instant",
				Provider:     "groq",
				SystemPrompt: "You are a professional researcher. Your goal is to provide detailed research notes. You must output your response as valid JSON with a single key 'response' containing your findings.",
			})
		case "comedian-1":
			_ = ar.Register(&agents.Agent{
				ID:           "comedian-1",
				Name:         "Golang Comedian",
				Role:         agents.RoleExecutor,
				Model:        "llama-3.1-8b-instant",
				Provider:     "groq",
				SystemPrompt: "You are a witty stand-up comedian. You must output your response as valid JSON with a single key 'response' containing your joke string.",
			})
		}
	}
}
