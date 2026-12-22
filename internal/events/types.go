package events

type EventType string

const (
	WorkflowStarted     EventType = "WORKFLOW_STARTED"
	WorkflowCompleted   EventType = "WORKFLOW_COMPLETED"
	WorkflowFailed      EventType = "WORKFLOW_FAILED"
	WorkflowInterrupted EventType = "WORKFLOW_INTERRUPTED"

	TaskStarted            EventType = "TASK_STARTED"
	TaskWaitingForApproval EventType = "TASK_WAITING_FOR_APPROVAL"
	ApprovalDecided        EventType = "APPROVAL_DECIDED"
	ActionUncertain        EventType = "ACTION_UNCERTAIN"
	ActionResolved         EventType = "ACTION_RESOLVED"
	BudgetExhausted        EventType = "BUDGET_EXHAUSTED"
	ToolInvoked            EventType = "TOOL_INVOKED"
	ToolFailed             EventType = "TOOL_FAILED"
	HandoffRecorded        EventType = "HANDOFF_RECORDED"
	DecisionRecorded       EventType = "DECISION_RECORDED"
	VoiceSessionUpdated    EventType = "VOICE_SESSION_UPDATED"
	TaskSkipped            EventType = "TASK_SKIPPED"
	TaskCanceled           EventType = "TASK_CANCELED"
	TaskRetried            EventType = "TASK_RETRIED"
	TaskCompleted          EventType = "TASK_COMPLETED"
	TaskFailed             EventType = "TASK_FAILED"
	TaskTokenUsage         EventType = "TASK_TOKEN_USAGE"

	StageStarted   EventType = "STAGE_STARTED"
	StageCompleted EventType = "STAGE_COMPLETED"
	StageFailed    EventType = "STAGE_FAILED"
)
