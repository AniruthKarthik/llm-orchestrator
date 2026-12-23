package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
)

const (
	RunQueued      = "QUEUED"
	RunRunning     = "RUNNING"
	RunCompleted   = "COMPLETED"
	RunFailed      = "FAILED"
	RunCanceled    = "CANCELED"
	RunInterrupted = "INTERRUPTED"
)

// RunAdmission carries records that must commit with an admitted run.
type RunAdmission struct {
	Trigger     *TriggerAdmission
	Schedule    *ScheduleAdmission
	App         *AppAdmission
	Voice       *VoiceTransition
	ChannelGoal *ChannelGoalAdmission
}

type RunRecord struct {
	ID         string       `json:"id"`
	WorkflowID string       `json:"workflowId"`
	ParentID   string       `json:"parentId,omitempty"`
	Status     string       `json:"status"`
	Error      string       `json:"error,omitempty"`
	CreatedAt  time.Time    `json:"createdAt"`
	StartedAt  *time.Time   `json:"startedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`
	Definition Definition   `json:"-"`
	Projected  bool         `json:"-"`
	Admission  RunAdmission `json:"-"`
}

type RunDetail struct {
	RunRecord
	Tasks     []TaskRecord     `json:"tasks"`
	Attempts  []TaskRecord     `json:"attempts"`
	Artifacts []ArtifactRecord `json:"artifacts"`
	Approvals []ApprovalRecord `json:"approvals"`
}

type ApprovalRecord struct {
	ID          string     `json:"id"`
	RunID       string     `json:"runId"`
	WorkflowID  string     `json:"workflowId"`
	TaskID      string     `json:"taskId"`
	TaskName    string     `json:"taskName"`
	Status      string     `json:"status"`
	ActionKey   string     `json:"actionKey,omitempty"`
	Category    string     `json:"category,omitempty"`
	Operation   string     `json:"operation,omitempty"`
	Destination string     `json:"destination,omitempty"`
	Scope       string     `json:"scope,omitempty"`
	Preview     string     `json:"preview,omitempty"`
	ParamDigest string     `json:"paramDigest,omitempty"`
	RequestedBy string     `json:"requestedBy,omitempty"`
	DecidedBy   string     `json:"decidedBy,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	DecidedAt   *time.Time `json:"decidedAt,omitempty"`
}

const (
	ApprovalPending     = "PENDING"
	ApprovalApproved    = "APPROVED"
	ApprovalRejected    = "REJECTED"
	ApprovalExpired     = "EXPIRED"
	ApprovalInvalidated = "INVALIDATED"
)

type RunStore interface {
	QueuedRuns(context.Context) ([]RunRecord, error)
	CreateRun(context.Context, RunRecord, []TaskRecord, []ArtifactRecord) error
	GetRun(context.Context, string) (RunDetail, error)
	GetRunSummary(context.Context, string) (RunRecord, error)
	GetRunCheckpoint(context.Context, string) (CheckpointRecord, error)
	ListRuns(context.Context, string, string, int) ([]RunRecord, error)
	StartRun(context.Context, WorkflowRecord, []TaskRecord) error
	FinishRun(context.Context, WorkflowRecord, string, string) error
	InterruptRuns(context.Context) (int, error)
	SaveAttempt(context.Context, TaskRecord) error
	SaveApproval(context.Context, ApprovalRecord, TaskRecord) error
	DecideRunApproval(context.Context, ApprovalRecord) error
	ListApprovals(ctx context.Context, status string, limit int) ([]ApprovalRecord, error)
	ListRunEvents(context.Context, string, int) ([]EventRecord, error)
	ReadTrace(ctx context.Context, runID, after string, limit int, usageOnly bool) ([]EventRecord, error)
	ListLegacyArtifacts(context.Context, string) ([]ArtifactRecord, error)
}

func copyRun(run RunRecord) RunRecord {
	run.Admission = RunAdmission{}
	run.StartedAt, run.FinishedAt = copyTime(run.StartedAt), copyTime(run.FinishedAt)
	def := run.Definition
	def.Workflow = copyWorkflow(def.Workflow)
	def.RoutingAgentIDs = append([]string(nil), def.RoutingAgentIDs...)
	def.Tasks = append([]TaskRecord{}, def.Tasks...)
	for i, task := range def.Tasks {
		def.Tasks[i] = deepCopyTask(task)
	}
	def.Agents = append([]AgentRecord{}, def.Agents...)
	for i, agent := range def.Agents {
		def.Agents[i] = AgentToRecord(RecordToAgent(agent))
	}
	def.Skills = append([]SkillVersion{}, def.Skills...)
	for i, sk := range def.Skills {
		def.Skills[i] = cloneSkillVersion(sk)
	}
	if def.RunInput != nil {
		cp := *def.RunInput
		cp.Event = core.DeepCopyMap(cp.Event)
		cp.Params = core.DeepCopyMap(cp.Params)
		cp.Files = append([]core.FileHandle(nil), cp.Files...)
		def.RunInput = &cp
	}
	if def.GoalPlan != nil {
		plan := *def.GoalPlan
		plan.Selections = append([]GoalSelection(nil), plan.Selections...)
		for i := range plan.Selections {
			plan.Selections[i].DependsOn = append([]string(nil), plan.Selections[i].DependsOn...)
		}
		plan.PlanSteps = append([]GoalSelection(nil), plan.PlanSteps...)
		for i := range plan.PlanSteps {
			plan.PlanSteps[i].DependsOn = append([]string(nil), plan.PlanSteps[i].DependsOn...)
		}
		plan.RequiredCapabilities = append([]string(nil), plan.RequiredCapabilities...)
		plan.MissingCapabilities = append([]string(nil), plan.MissingCapabilities...)
		def.GoalPlan = &plan
	}
	run.Definition = def
	return run
}

func normalizeRunLimit(limit int) int {
	if limit <= 0 || limit > 200 {
		return 100
	}
	return limit
}

const interruptionMessage = "server stopped before the execution finished"

func terminalTaskStatus(status string) bool {
	switch status {
	case "COMPLETED", "FAILED", "CANCELED", "SKIPPED":
		return true
	default:
		return false
	}
}

func interruptionEvent(run RunRecord, now time.Time) EventRecord {
	return EventRecord{ID: "interrupted-" + run.ID, RunID: run.ID, WorkflowID: run.WorkflowID,
		Type: string(events.WorkflowInterrupted), Severity: "warn", Message: interruptionMessage, Timestamp: now}
}

func validateNewRun(run RunRecord, tasks []TaskRecord, artifacts []ArtifactRecord) error {
	sources := 0
	for _, set := range []bool{run.Admission.Trigger != nil, run.Admission.Schedule != nil, run.Admission.App != nil, run.Admission.Voice != nil, run.Admission.ChannelGoal != nil} {
		if set {
			sources++
		}
	}
	if sources > 1 {
		return ErrInvalid
	}
	if admission := run.Admission.ChannelGoal; admission != nil {
		if err := admission.validate(run); err != nil {
			return err
		}
	}
	if run.ID == "" || run.WorkflowID == "" || run.Status != RunQueued || run.Definition.Workflow.ID != run.WorkflowID {
		return ErrConflict
	}
	if err := run.Definition.validate(); err != nil {
		return err
	}
	if len(tasks) != len(run.Definition.Tasks) {
		return ErrConflict
	}
	definitionIDs := make(map[string]bool, len(run.Definition.Tasks))
	for _, task := range run.Definition.Tasks {
		definitionIDs[task.ID] = true
	}
	ids := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		if task.RunID != run.ID || task.WorkflowID != run.WorkflowID || !definitionIDs[task.ID] || ids[task.ID] {
			return ErrConflict
		}
		if _, err := encodeJSONField(task); err != nil {
			return err
		}
		ids[task.ID] = true
	}
	artifactIDs := make(map[string]bool, len(artifacts))
	for _, artifact := range artifacts {
		if artifact.RunID != run.ID || artifact.WorkflowID != run.WorkflowID || !ids[artifact.TaskID] ||
			artifact.ID == "" || artifactIDs[artifact.ID] {
			return ErrConflict
		}
		if _, err := encodeJSONField(artifact); err != nil {
			return err
		}
		artifactIDs[artifact.ID] = true
	}
	return nil
}

func validateApprovalOwner(approval ApprovalRecord, task TaskRecord) error {
	if approval.RunID != task.RunID || approval.WorkflowID != task.WorkflowID || approval.TaskID != task.ID {
		return ErrConflict
	}
	return nil
}

func EventToRecord(event events.Event) EventRecord {
	severity := "info"
	switch event.Type {
	case events.WorkflowFailed, events.TaskFailed, events.StageFailed:
		severity = "error"
	case events.TaskRetried, events.TaskWaitingForApproval, events.WorkflowInterrupted:
		severity = "warn"
	}

	message := string(event.Type)
	if errMsg, ok := event.Payload["error"].(string); ok && errMsg != "" {
		message = errMsg
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	id := event.ID
	if id == "" {
		id = event.Timestamp.Format("20060102150405.000000000") + "-" + string(event.Type) + "-" + event.WorkflowID + "-" + event.TaskID
	}

	return EventRecord{
		RunID:      event.RunID,
		ID:         id,
		Type:       string(event.Type),
		WorkflowID: event.WorkflowID,
		TaskID:     event.TaskID,
		Severity:   severity,
		Message:    message,
		Payload:    event.Payload,
		Timestamp:  event.Timestamp,
	}
}

func copyTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	value := *t
	return &value
}

// RunTransition is shared by transactional history and live fan-out.
func RunTransition(record WorkflowRecord, status, message string) events.Event {
	kind, when := events.WorkflowStarted, record.StartedAt
	switch status {
	case RunCompleted:
		kind, when = events.WorkflowCompleted, record.FinishedAt
	case RunFailed, RunCanceled:
		kind, when = events.WorkflowFailed, record.FinishedAt
	case RunInterrupted:
		kind, when = events.WorkflowInterrupted, record.FinishedAt
	}
	event := events.NewEvent(kind, record.ID, "", nil)
	event.ID, event.RunID = transitionID(record.RunID, "", kind), record.RunID
	if when != nil {
		event.Timestamp = *when
	}
	if message != "" {
		event.Payload["error"] = message
	}
	return event
}

// TaskTransition describes the start and terminal states of a task.
func TaskTransition(record TaskRecord) (events.Event, bool) {
	var kind events.EventType
	when := record.FinishedAt
	switch record.Status {
	case "RUNNING":
		if record.Attempt != 0 {
			return events.Event{}, false
		}
		kind, when = events.TaskStarted, record.StartedAt
	case "COMPLETED":
		kind = events.TaskCompleted
	case "FAILED":
		kind = events.TaskFailed
	case "CANCELED":
		kind = events.TaskCanceled
	case "SKIPPED":
		kind = events.TaskSkipped
	default:
		return events.Event{}, false
	}
	event := events.NewEvent(kind, record.WorkflowID, record.ID, nil)
	event.ID, event.RunID = transitionID(record.RunID, record.ID, kind), record.RunID
	if when != nil {
		event.Timestamp = *when
	}
	if record.Error != "" {
		event.Payload["error"] = record.Error
	}
	if record.SkipReason != "" {
		event.Payload["skipReason"] = record.SkipReason
	}
	return event, true
}

func ApprovalTransition(record ApprovalRecord) events.Event {
	payload := map[string]any{"approvalId": record.ID}
	if record.Category != "" {
		payload["category"] = record.Category
	}
	if record.Operation != "" {
		payload["operation"] = record.Operation
	}
	if record.Destination != "" {
		payload["destination"] = record.Destination
	}
	if record.Scope != "" {
		payload["scope"] = record.Scope
	}
	if record.Preview != "" {
		payload["preview"] = record.Preview
	}
	if record.ParamDigest != "" {
		payload["paramDigest"] = record.ParamDigest
	}
	if record.RequestedBy != "" {
		payload["requestedBy"] = record.RequestedBy
	}
	if record.ExpiresAt != nil {
		payload["expiresAt"] = record.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	event := events.NewEvent(events.TaskWaitingForApproval, record.WorkflowID, record.TaskID, payload)
	event.ID, event.RunID, event.Timestamp = record.ID, record.RunID, record.CreatedAt
	return event
}

func ApprovalDecisionEvent(record ApprovalRecord) events.Event {
	payload := map[string]any{
		"approvalId": record.ID,
		"status":     record.Status,
	}
	if record.Category != "" {
		payload["category"] = record.Category
	}
	if record.Operation != "" {
		payload["operation"] = record.Operation
	}
	if record.Destination != "" {
		payload["destination"] = record.Destination
	}
	if record.ParamDigest != "" {
		payload["paramDigest"] = record.ParamDigest
	}
	if record.DecidedBy != "" {
		payload["decidedBy"] = record.DecidedBy
	}
	if record.Reason != "" {
		payload["reason"] = record.Reason
	}
	event := events.NewEvent(events.ApprovalDecided, record.WorkflowID, record.TaskID, payload)
	event.ID = fmt.Sprintf("approval-decision-%x", sha256.Sum256([]byte(record.ID+"\x00"+record.Status)))
	event.RunID = record.RunID
	if record.DecidedAt != nil {
		event.Timestamp = *record.DecidedAt
	}
	return event
}

func validApprovalDecision(status string) bool {
	switch status {
	case ApprovalApproved, ApprovalRejected, ApprovalExpired, ApprovalInvalidated:
		return true
	default:
		return false
	}
}

func transitionID(runID, taskID string, kind events.EventType) string {
	return fmt.Sprintf("transition-%x", sha256.Sum256([]byte(runID+"\x00"+taskID+"\x00"+string(kind))))
}
