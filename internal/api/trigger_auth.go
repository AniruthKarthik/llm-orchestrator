package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/AniruthKarthik/llm-orchestrator/internal/dag"
)

// WorkflowTriggerKeys maps credential digests to the one workflow each credential can access.
type WorkflowTriggerKeys struct {
	workflows map[[sha256.Size]byte]string
}

func ParseWorkflowTriggerKeys(raw, adminKey string) (WorkflowTriggerKeys, error) {
	var keys WorkflowTriggerKeys
	if strings.TrimSpace(raw) == "" {
		return keys, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return keys, errors.New("WORKFLOW_TRIGGER_KEYS_JSON must be a JSON object")
	}
	keys.workflows = make(map[[sha256.Size]byte]string)
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		workflowID, valid := token.(string)
		if err != nil || !valid || !dag.ValidID(workflowID) || seen[workflowID] {
			return WorkflowTriggerKeys{}, errors.New("workflow trigger IDs must be valid and unique")
		}
		seen[workflowID] = true
		var credential string
		if err := decoder.Decode(&credential); err != nil {
			return WorkflowTriggerKeys{}, errors.New("workflow trigger credentials must be JSON strings")
		}
		if len(credential) < 32 || len(credential) > 256 || strings.IndexFunc(credential, func(r rune) bool {
			return r <= ' ' || r > '~' || r == ','
		}) >= 0 {
			return WorkflowTriggerKeys{}, errors.New("workflow trigger credentials must contain 32–256 printable non-space ASCII characters without commas")
		}
		digest := sha256.Sum256([]byte(credential))
		if _, duplicate := keys.workflows[digest]; duplicate || keysMatch(credential, adminKey) {
			return WorkflowTriggerKeys{}, errors.New("workflow trigger credentials must be distinct from each other and from API_KEY")
		}
		keys.workflows[digest] = workflowID
	}
	if _, err := decoder.Token(); err != nil {
		return WorkflowTriggerKeys{}, errors.New("invalid workflow trigger credential object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return WorkflowTriggerKeys{}, errors.New("expected one workflow trigger credential object")
	}
	if len(keys.workflows) > 0 && strings.TrimSpace(adminKey) == "" {
		return WorkflowTriggerKeys{}, errors.New("API_KEY is required when configuring workflow trigger credentials")
	}
	return keys, nil
}

type triggerScopeKey struct{}

func (s *Server) SetWorkflowTriggerKeys(keys WorkflowTriggerKeys) {
	s.triggerKeys = keys
}

func (s *Server) triggerRequest(r *http.Request) (*http.Request, bool) {
	key := headerKey(r)
	if key == "" || len(s.triggerKeys.workflows) == 0 {
		return r, false
	}
	workflowID, found := s.triggerKeys.workflows[sha256.Sum256([]byte(key))]
	if !found {
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), triggerScopeKey{}, workflowID)), true
}

func triggerWorkflow(r *http.Request) string {
	workflowID, _ := r.Context().Value(triggerScopeKey{}).(string)
	return workflowID
}

const executeWorkflowRoute = "POST /api/v1/workflows/{id}/execute"
const executionStatusRoute = "GET /api/v1/executions/{runID}/status"
