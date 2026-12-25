package store

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
)

type memoryRun struct {
	record      RunRecord
	tasks       map[string]TaskRecord
	attempts    map[string]map[int]TaskRecord
	artifacts   map[string]ArtifactRecord
	approvals   map[string]ApprovalRecord
	checkpoints []CheckpointRecord
}

func (m *MemoryStore) CreateRun(ctx context.Context, run RunRecord, tasks []TaskRecord, artifacts []ArtifactRecord) error {
	if err := validateNewRun(run, tasks, artifacts); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, exists := m.runs[run.ID]; exists && run.Admission.ChannelGoal == nil {
		return ErrConflict
	}
	if run.ParentID != "" {
		parent := m.runs[run.ParentID]
		if parent == nil || parent.record.WorkflowID != run.WorkflowID {
			return ErrNotFound
		}
	}
	r := &memoryRun{
		record: copyRun(run), tasks: make(map[string]TaskRecord), attempts: make(map[string]map[int]TaskRecord),
		artifacts: make(map[string]ArtifactRecord), approvals: make(map[string]ApprovalRecord),
	}
	for _, task := range tasks {
		r.tasks[task.ID] = deepCopyTask(task)
	}
	for _, artifact := range artifacts {
		r.artifacts[artifact.ID] = cloneArtifact(artifact)
	}
	if admission := run.Admission.Trigger; admission != nil {
		if err := m.admitTriggerRun(run, *admission); err != nil {
			return err
		}
	}
	if admission := run.Admission.Schedule; admission != nil {
		if err := m.admitScheduleRun(run, *admission); err != nil {
			return err
		}
	}
	if admission := run.Admission.App; admission != nil {
		if err := m.admitAppRun(run, *admission); err != nil {
			return err
		}
	}
	if admission := run.Admission.Voice; admission != nil {
		if _, err := m.commitVoiceTransition(*admission, run.ID, run.Definition.RequestedBy); err != nil {
			return err
		}
	}
	if admission := run.Admission.ChannelGoal; admission != nil {
		if err := m.admitChannelGoal(*admission, run.Definition.RequestedBy); err != nil {
			return err
		}
	}
	m.runs[run.ID] = r
	return nil
}

func (m *MemoryStore) GetRun(ctx context.Context, id string) (RunDetail, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return RunDetail{}, err
	}
	r := m.runs[id]
	if r == nil {
		return RunDetail{}, ErrNotFound
	}
	result := RunDetail{
		RunRecord: copyRun(r.record), Tasks: make([]TaskRecord, 0, len(r.tasks)),
		Attempts: []TaskRecord{}, Artifacts: []ArtifactRecord{}, Approvals: []ApprovalRecord{},
	}
	for _, task := range r.tasks {
		result.Tasks = append(result.Tasks, deepCopyTask(task))
	}
	for _, attempts := range r.attempts {
		for _, attempt := range attempts {
			result.Attempts = append(result.Attempts, deepCopyTask(attempt))
		}
	}
	for _, artifact := range r.artifacts {
		result.Artifacts = append(result.Artifacts, cloneArtifact(artifact))
	}
	for _, approval := range r.approvals {
		approval.DecidedAt = copyTime(approval.DecidedAt)
		approval.ExpiresAt = copyTime(approval.ExpiresAt)
		result.Approvals = append(result.Approvals, approval)
	}
	sort.Slice(result.Tasks, func(i, j int) bool { return result.Tasks[i].ID < result.Tasks[j].ID })
	sort.Slice(result.Attempts, func(i, j int) bool {
		a, b := result.Attempts[i], result.Attempts[j]
		if a.ID == b.ID {
			return a.Attempt < b.Attempt
		}
		return a.ID < b.ID
	})
	sort.Slice(result.Artifacts, func(i, j int) bool { return result.Artifacts[i].ID < result.Artifacts[j].ID })
	sort.Slice(result.Approvals, func(i, j int) bool { return result.Approvals[i].ID < result.Approvals[j].ID })
	return result, nil
}

func (m *MemoryStore) ListRuns(ctx context.Context, workflowID, before string, limit int) ([]RunRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []RunRecord{}
	var cursor *memoryRun
	if before != "" {
		cursor = m.runs[before]
		if cursor == nil || (workflowID != "" && cursor.record.WorkflowID != workflowID) {
			return nil, ErrNotFound
		}
	}
	for _, r := range m.runs {
		if cursor != nil && (r.record.CreatedAt.After(cursor.record.CreatedAt) ||
			(r.record.CreatedAt.Equal(cursor.record.CreatedAt) && r.record.ID >= cursor.record.ID)) {
			continue
		}
		if workflowID == "" || r.record.WorkflowID == workflowID {
			entry := r.record
			entry.StartedAt, entry.FinishedAt = copyTime(entry.StartedAt), copyTime(entry.FinishedAt)
			entry.Definition = Definition{}
			result = append(result, entry)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].ID > result[j].ID
		}
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})
	return result[:min(len(result), normalizeRunLimit(limit))], nil
}

func (m *MemoryStore) StartRun(ctx context.Context, workflow WorkflowRecord, tasks []TaskRecord) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := m.runs[workflow.RunID]
	if r == nil || r.record.WorkflowID != workflow.ID || r.record.Status != RunQueued {
		return ErrConflict
	}
	if err := m.checkRunQuotaLocked(workflow.RunID); err != nil {
		return err
	}
	r.record.Status, r.record.StartedAt = RunRunning, workflow.StartedAt
	m.appendEventLocked(EventToRecord(RunTransition(workflow, RunRunning, "")))
	if r.record.Projected {
		m.setExecutionLocked(workflow, tasks, false)
		for _, artwork := range r.artifacts {
			m.artifacts[artwork.ID] = cloneArtifact(artwork)
		}
	}
	return nil
}

func (m *MemoryStore) FinishRun(ctx context.Context, workflow WorkflowRecord, status, message string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := m.runs[workflow.RunID]
	if r == nil || r.record.WorkflowID != workflow.ID || (r.record.Status != RunQueued && r.record.Status != RunRunning) {
		return ErrConflict
	}
	workflow = copyWorkflow(workflow)
	r.record.Status, r.record.Error, r.record.FinishedAt = status, message, workflow.FinishedAt
	m.appendEventLocked(EventToRecord(RunTransition(workflow, status, message)))
	if status != RunCompleted {
		for id, task := range r.tasks {
			if !terminalTaskStatus(task.Status) {
				task.Status, task.Error, task.FinishedAt = string(core.TaskCanceled), message, workflow.FinishedAt
				r.tasks[id] = task
				if r.record.Projected && m.workflows[workflow.ID].RunID == workflow.RunID {
					m.tasks[workflow.ID][id] = task
				}
			}
		}
		for id, approval := range r.approvals {
			if approval.Status == ApprovalPending {
				approval.Status, approval.DecidedAt = ApprovalExpired, workflow.FinishedAt
				r.approvals[id] = approval
			}
		}
		for key, effect := range m.effects {
			if effect.RunID == workflow.RunID && effect.Status == EffectPending {
				effect.Status, effect.Error, effect.UpdatedAt = EffectUncertain, message, *workflow.FinishedAt
				m.effects[key] = effect
			}
		}
		if workflow.FinishedAt != nil {
			m.releaseRunReservationsLocked(workflow.RunID, *workflow.FinishedAt)
		}
	}
	if r.record.Projected && m.workflows[workflow.ID].RunID == workflow.RunID {
		m.workflows[workflow.ID] = copyWorkflow(workflow)
	}
	return nil
}

func (m *MemoryStore) releaseRunReservationsLocked(runID string, now time.Time) {
	for id, res := range m.reservations {
		if res.RunID == runID && res.Status == ReservationReserved && !res.RetainOnFailure {
			res.Status, res.UpdatedAt = ReservationReleased, now
			m.reservations[id] = res
		}
	}
}

func (m *MemoryStore) InterruptRuns(ctx context.Context) (int, error) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	now, count := time.Now(), 0
	for _, r := range m.runs {
		if r.record.Status != RunRunning {
			continue
		}
		count++
		r.record.Status, r.record.Error, r.record.FinishedAt = RunInterrupted, interruptionMessage, &now
		for id, task := range r.tasks {
			if !terminalTaskStatus(task.Status) {
				task.Status, task.Error, task.FinishedAt = string(core.TaskCanceled), interruptionMessage, &now
				r.tasks[id] = task
				if r.record.Projected && m.workflows[task.WorkflowID].RunID == r.record.ID {
					m.tasks[task.WorkflowID][id] = task
				}
			}
		}
		for _, attempts := range r.attempts {
			for i, attempt := range attempts {
				if !terminalTaskStatus(attempt.Status) {
					attempt.Status, attempt.Error, attempt.FinishedAt = string(core.TaskCanceled), interruptionMessage, &now
					attempts[i] = attempt
				}
			}
		}
		for id, approval := range r.approvals {
			if approval.Status == ApprovalPending {
				approval.Status, approval.DecidedAt = ApprovalExpired, &now
				r.approvals[id] = approval
			}
		}
		for key, effect := range m.effects {
			if effect.RunID == r.record.ID && effect.Status == EffectPending {
				effect.Status, effect.Error, effect.UpdatedAt = EffectUncertain, interruptionMessage, now
				m.effects[key] = effect
			}
		}
		m.releaseRunReservationsLocked(r.record.ID, now)
		for id, a := range m.assignments {
			if a.RunID == r.record.ID && (a.Status == AssignmentQueued || a.Status == AssignmentClaimed) {
				a.Status, a.LeaseEpoch, a.Error, a.FinishedAt = AssignmentCanceled, a.LeaseEpoch+1, interruptionMessage, &now
				m.assignments[id] = a
			}
		}
		wf := m.workflows[r.record.WorkflowID]
		if wf.RunID == r.record.ID {
			wf.Status, wf.FinishedAt = string(core.WorkflowFailed), &now
			m.workflows[wf.ID] = copyWorkflow(wf)
		}
		event := interruptionEvent(r.record, now)
		m.appendEventLocked(event)
	}
	return count, nil
}

func (m *MemoryStore) runTaskLocked(task TaskRecord) (*memoryRun, error) {
	r := m.runs[task.RunID]
	if r == nil || r.record.WorkflowID != task.WorkflowID || r.record.Status != RunRunning {
		return nil, ErrConflict
	}
	if _, ok := r.tasks[task.ID]; !ok {
		return nil, ErrNotFound
	}
	return r, nil
}

func (m *MemoryStore) setRunTaskLocked(r *memoryRun, task TaskRecord) {
	r.tasks[task.ID] = deepCopyTask(task)
	if event, ok := TaskTransition(task); ok {
		m.appendEventLocked(EventToRecord(event))
	}
	if task.Attempt > 0 {
		m.setAttemptLocked(r, task)
	}
	if r.record.Projected && m.workflows[task.WorkflowID].RunID == task.RunID {
		m.tasks[task.WorkflowID][task.ID] = deepCopyTask(task)
	}
}

func (m *MemoryStore) setAttemptLocked(r *memoryRun, task TaskRecord) {
	if r.attempts[task.ID] == nil {
		r.attempts[task.ID] = make(map[int]TaskRecord)
	}
	if previous, ok := r.attempts[task.ID][task.Attempt]; ok && terminalTaskStatus(previous.Status) {
		return
	}
	r.attempts[task.ID][task.Attempt] = deepCopyTask(task)
}

func (m *MemoryStore) SaveAttempt(ctx context.Context, task TaskRecord) error {
	if _, err := encodeJSONFields(task); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := m.runTaskLocked(task)
	if err != nil {
		return err
	}
	m.setAttemptLocked(r, task)
	return nil
}

func (m *MemoryStore) SaveApproval(ctx context.Context, approval ApprovalRecord, task TaskRecord) error {
	if _, err := encodeJSONFields(task); err != nil {
		return err
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := m.runTaskLocked(task)
	if err != nil {
		return err
	}
	if err := validateApprovalOwner(approval, task); err != nil {
		return err
	}
	if _, exists := r.approvals[approval.ID]; exists {
		return ErrConflict
	}
	approval.DecidedAt = copyTime(approval.DecidedAt)
	approval.ExpiresAt = copyTime(approval.ExpiresAt)
	r.approvals[approval.ID] = approval
	m.setRunTaskLocked(r, task)
	m.appendEventLocked(EventToRecord(ApprovalTransition(approval)))
	return nil
}

func (m *MemoryStore) DecideRunApproval(ctx context.Context, approval ApprovalRecord) error {
	if !validApprovalDecision(approval.Status) {
		return fmt.Errorf("%w: invalid approval status", ErrInvalid)
	}
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r := m.runs[approval.RunID]
	if r == nil || r.record.Status != RunRunning {
		return ErrConflict
	}
	previous, ok := r.approvals[approval.ID]
	if !ok || previous.TaskID != approval.TaskID {
		return ErrConflict
	}
	allowed := previous.Status == ApprovalPending ||
		(previous.Status == ApprovalApproved && approval.Status == ApprovalInvalidated)
	if !allowed {
		return ErrConflict
	}
	if approval.Status == ApprovalApproved && previous.ExpiresAt != nil && !time.Now().Before(*previous.ExpiresAt) {
		return ErrApprovalExpired
	}
	previous.Status = approval.Status
	previous.DecidedAt = copyTime(approval.DecidedAt)
	previous.DecidedBy = approval.DecidedBy
	previous.Reason = approval.Reason
	r.approvals[approval.ID] = previous
	if approval.Status != ApprovalExpired {
		m.appendEventLocked(EventToRecord(ApprovalDecisionEvent(previous)))
	}
	return nil
}

func (m *MemoryStore) ListApprovals(ctx context.Context, status string, limit int) ([]ApprovalRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []ApprovalRecord{}
	for _, r := range m.runs {
		for _, approval := range r.approvals {
			if status != "" && status != "ALL" && approval.Status != status {
				continue
			}
			approval.DecidedAt = copyTime(approval.DecidedAt)
			approval.ExpiresAt = copyTime(approval.ExpiresAt)
			result = append(result, approval)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].ID > result[j].ID
		}
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})
	return result[:min(len(result), normalizeRunLimit(limit))], nil
}

func (m *MemoryStore) ListRunEvents(ctx context.Context, runID string, limit int) ([]EventRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.runs[runID] == nil {
		return nil, fmt.Errorf("%w: execution %s", ErrNotFound, runID)
	}
	entries := []EventRecord{}
	for i := len(m.events) - 1; i >= 0 && len(entries) < normalizeRunLimit(limit); i-- {
		event := m.events[i]
		if event.RunID == runID {
			event.Payload = core.DeepCopyMap(event.Payload)
			entries = append(entries, event)
		}
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	return entries, nil
}

func cloneArtifact(artifact ArtifactRecord) ArtifactRecord {
	artifact.Data = core.DeepCopyValue(artifact.Data)
	artifact.Metadata = core.DeepCopyMap(artifact.Metadata)
	return artifact
}

func (m *MemoryStore) GetRunCheckpoint(ctx context.Context, id string) (CheckpointRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return CheckpointRecord{}, err
	}
	r := m.runs[id]
	if r == nil || len(r.checkpoints) == 0 {
		return CheckpointRecord{}, ErrNotFound
	}
	record := r.checkpoints[len(r.checkpoints)-1]
	record.StateData = append([]byte(nil), record.StateData...)
	return record, nil
}

func (m *MemoryStore) ListLegacyArtifacts(ctx context.Context, workflowID string) ([]ArtifactRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []ArtifactRecord{}, nil
}

func (m *MemoryStore) GetRunSummary(ctx context.Context, id string) (RunRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return RunRecord{}, err
	}
	run := m.runs[id]
	if run == nil {
		return RunRecord{}, ErrNotFound
	}
	entry := run.record
	entry.Definition = Definition{}
	return copyRun(entry), nil
}

func (m *MemoryStore) QueuedRuns(ctx context.Context) ([]RunRecord, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := []RunRecord{}
	for _, run := range m.runs {
		if run.record.Status == RunQueued {
			result = append(result, copyRun(run.record))
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].ID < result[j].ID
		}
		return result[i].CreatedAt.Before(result[j].CreatedAt)
	})
	return result, nil
}
