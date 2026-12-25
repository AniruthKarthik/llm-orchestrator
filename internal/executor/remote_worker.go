package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type remoteWorker struct {
	store          store.Store
	actionType     string
	workerID       string
	allowed        []string
	maxTimeout     time.Duration
	maxOutputBytes int
	pollEvery      time.Duration
}

func (e *Executor) findRemoteWorker(ctx context.Context, actionType string) (*remoteWorker, error) {
	workers, err := e.store.ListExternalWorkers(ctx)
	if err != nil {
		return nil, err
	}
	var allowed []string
	var maxTimeout time.Duration
	found := false
	for _, w := range workers {
		if w.Revoked || w.ActionType != actionType {
			continue
		}
		found = true
		allowed = append(allowed, w.AllowedDestinations...)
		t := time.Duration(w.MaxTimeoutMs) * time.Millisecond
		if maxTimeout == 0 || t < maxTimeout {
			maxTimeout = t
		}
	}
	if !found {
		return nil, nil
	}
	return &remoteWorker{
		store:      e.store,
		actionType: actionType,
		allowed:    allowed,
		maxTimeout: maxTimeout,
		pollEvery:  25 * time.Millisecond,
	}, nil
}

func validateWorkerDestination(destination string, allowed []string) error {
	if !store.WorkerDestinationAllowed(destination, allowed) {
		return fmt.Errorf("%w: destination %q is not in worker allowlist", ErrNotApplied, destination)
	}
	return nil
}

func sanitizeWorkerInput(raw map[string]any) (map[string]any, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var normalized map[string]any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&normalized); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(normalized))
	for k, v := range normalized {
		lower := strings.ToLower(k)
		if lower == "dep_outputs" || lower == "vault" || lower == "credential" ||
			strings.Contains(lower, "secret") || strings.Contains(lower, "password") ||
			strings.Contains(lower, "api_key") || strings.Contains(lower, "apikey") ||
			strings.Contains(lower, "authorization") || strings.Contains(lower, "token") ||
			strings.Contains(lower, "cookie") || strings.Contains(lower, "private_key") {
			continue
		}
		out[k] = redactMemoryValue(v)
	}
	return out, nil
}

func workerDestination(task *core.Task) string {
	if task.Options != nil && task.Options.Action != nil && task.Options.Action.Destination != "" {
		return task.Options.Action.Destination
	}
	destination, _ := task.Input["destination"].(string)
	return destination
}

func (w *remoteWorker) Execute(ctx context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
	destination := workerDestination(task)
	if err := validateWorkerDestination(destination, w.allowed); err != nil {
		return nil, err
	}
	timeout := w.maxTimeout
	if timeout <= 0 {
		timeout = store.DefaultWorkerMaxTimeoutMs * time.Millisecond
	}
	now := time.Now().UTC()
	deadline := now.Add(timeout)
	if callerDeadline, ok := ctx.Deadline(); ok && callerDeadline.Before(deadline) {
		deadline = callerDeadline
	}
	if !deadline.After(now) {
		return nil, fmt.Errorf("%w: assignment deadline exceeded", context.DeadlineExceeded)
	}
	id := "asgn-" + core.NewID()
	input, err := sanitizeWorkerInput(task.Input)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid worker input: %w", ErrNotApplied, err)
	}
	if w.workerID != "" {
		effect, _ := ctx.Value(governedActionKey{}).(store.ActionEffect)
		if effect.IdempotencyKey == "" {
			return nil, fmt.Errorf("%w: durable action required for selected worker", ErrNotApplied)
		}
		id = sandboxAssignmentID(effect)
		input["maxOutputBytes"] = w.maxOutputBytes
	}
	assignment := store.WorkerAssignment{
		ID:           id,
		WorkerID:     w.workerID,
		ActionType:   w.actionType,
		RunID:        task.RunID,
		WorkflowID:   task.WorkflowID,
		TaskID:       task.ID,
		Input:        input,
		Destination:  destination,
		ScratchScope: fmt.Sprintf("ws:%s/assignment:%s", w.store.WorkspaceID(), id),
		Deadline:     deadline,
	}
	if _, err := w.store.EnqueueAssignment(ctx, assignment); err != nil {
		if w.workerID == "" || errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrWorkerRevoked) {
			return nil, fmt.Errorf("%w: %w", ErrNotApplied, err)
		}
		existing, lookupErr := w.store.GetAssignment(ctx, id)
		if lookupErr != nil || existing.WorkerID != w.workerID || existing.ActionType != w.actionType {
			return nil, fmt.Errorf("%w: worker assignment could not be verified: %w", ErrOutcomeUncertain, errors.Join(err, lookupErr))
		}
		assignment = existing
	}
	waitCtx, cancel := context.WithDeadline(ctx, assignment.Deadline)
	defer cancel()
	return w.waitForAssignment(waitCtx, id)
}

func sandboxAssignmentID(effect store.ActionEffect) string {
	return fmt.Sprintf("asgn-%x", sha256.Sum256(fmt.Appendf(nil, "%q:%d", effect.IdempotencyKey, effect.Attempts)))
}

func (w *remoteWorker) waitForAssignment(ctx context.Context, id string) (output map[string]any, err error) {
	defer func() {
		if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			return
		}
		persist, cancel := persistenceContext(ctx)
		defer cancel()
		cancelErr := w.store.CancelAssignment(persist, id)
		current, readErr := w.store.GetAssignment(persist, id)
		if readErr == nil && current.Status == store.AssignmentSucceeded {
			output, err = core.DeepCopyMap(current.Output), nil
			return
		}
		err = errors.Join(err, cancelErr, readErr)
	}()
	ticker := time.NewTicker(max(5*time.Millisecond, w.pollEvery))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			current, err := w.store.GetAssignment(ctx, id)
			if err != nil {
				return nil, err
			}
			switch current.Status {
			case store.AssignmentSucceeded:
				return core.DeepCopyMap(current.Output), nil
			case store.AssignmentFailed:
				if current.Error == "" {
					return nil, errors.New("external worker failed")
				}
				return nil, errors.New(current.Error)
			case store.AssignmentCanceled:
				return nil, errors.New("external worker assignment canceled: " + current.Error)
			case store.AssignmentExpired:
				return nil, context.DeadlineExceeded
			}
			if !time.Now().UTC().Before(current.Deadline) {
				return nil, context.DeadlineExceeded
			}
		}
	}
}

// RunIsolatedCommand runs a trusted binary with a clean environment, temporary
// working directory, process-group cancellation, and bounded stdout. The command
// inherits the calling process's operating-system permissions. Deploy untrusted
// jobs in a worker environment with its own filesystem and network controls.
func RunIsolatedCommand(ctx context.Context, deadline time.Duration, maxOutputBytes int, stdin []byte, name string, args ...string) ([]byte, error) {
	if deadline <= 0 {
		deadline = store.DefaultWorkerMaxTimeoutMs * time.Millisecond
	}
	if maxOutputBytes <= 0 || maxOutputBytes > store.MaxWorkerOutputBytes {
		maxOutputBytes = store.DefaultWorkerMaxOutputBytes
	}
	scratch, err := os.MkdirTemp("", "orch-worker-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(scratch)
	}()

	runCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Dir = scratch
	// Explicitly strip all control-plane environment variables.
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + scratch,
		"TMPDIR=" + scratch,
		"SCRATCH_DIR=" + scratch,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, remaining: 4096}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, int64(maxOutputBytes)+1))
	if len(out) > maxOutputBytes {
		_ = stdout.Close()
		cancel()
		_ = cmd.Wait()
		return nil, store.ErrOutputTooLarge
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if runCtx.Err() != nil {
		return nil, runCtx.Err()
	}
	if waitErr != nil {
		return nil, fmt.Errorf("worker exited with error: %w (%s)", waitErr, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

type limitedWriter struct {
	w         io.Writer
	remaining int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.remaining <= 0 {
		return len(p), nil
	}
	n := min(len(p), l.remaining)
	l.remaining -= n
	_, err := l.w.Write(p[:n])
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
