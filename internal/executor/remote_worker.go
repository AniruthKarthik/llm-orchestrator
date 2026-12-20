package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type remoteWorker struct {
	store      store.Store
	actionType string
	allowed    []string
	maxTimeout time.Duration
	pollEvery  time.Duration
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
	if destination == "" {
		return nil
	}
	if len(allowed) == 0 {
		return fmt.Errorf("%w: destination %q is not permitted (empty allowlist)", ErrNotApplied, destination)
	}
	target, isURL := parseStrictURL(destination)
	for _, entry := range allowed {
		if destination == entry {
			return nil
		}
		if isURL {
			if prefix, ok := parseStrictURL(entry); ok {
				pPath, tPath := prefix.EscapedPath(), target.EscapedPath()
				pathOK := pPath == "" || tPath == pPath ||
					(strings.HasSuffix(pPath, "/") && strings.HasPrefix(tPath, pPath)) ||
					strings.HasPrefix(tPath, pPath+"/")
				if strings.EqualFold(target.Scheme, prefix.Scheme) &&
					strings.EqualFold(target.Host, prefix.Host) && pathOK {
					return nil
				}
			} else if strings.EqualFold(target.Host, entry) || strings.EqualFold(target.Hostname(), entry) {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: destination %q is not in worker allowlist", ErrNotApplied, destination)
}

func parseStrictURL(raw string) (*url.URL, bool) {
	if !strings.Contains(raw, "://") {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, false
	}
	return u, true
}

func sanitizeWorkerInput(raw map[string]any) map[string]any {
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		lower := strings.ToLower(k)
		if lower == "dep_outputs" || lower == "vault" || lower == "credential" ||
			strings.Contains(lower, "secret") || strings.Contains(lower, "password") ||
			strings.Contains(lower, "api_key") || strings.Contains(lower, "apikey") ||
			strings.Contains(lower, "authorization") || strings.Contains(lower, "token") ||
			strings.Contains(lower, "cookie") || strings.Contains(lower, "private_key") {
			continue
		}
		out[k] = core.DeepCopyValue(v)
	}
	return out
}

func (w *remoteWorker) Execute(ctx context.Context, _ *ExecutionContext, task *core.Task) (map[string]any, error) {
	destination := ""
	if task.Options != nil && task.Options.Action != nil && task.Options.Action.Destination != "" {
		destination = task.Options.Action.Destination
	} else if d, ok := task.Input["destination"].(string); ok {
		destination = d
	}
	if err := validateWorkerDestination(destination, w.allowed); err != nil {
		return nil, err
	}
	timeout := w.maxTimeout
	if timeout <= 0 {
		timeout = store.DefaultWorkerMaxTimeoutMs * time.Millisecond
	}
	if dl, ok := ctx.Deadline(); ok {
		if remaining := time.Until(dl); remaining < timeout {
			timeout = remaining
		}
	}
	if timeout <= 0 {
		return nil, fmt.Errorf("%w: assignment deadline exceeded", context.DeadlineExceeded)
	}
	id := "asgn-" + core.NewID()
	assignment := store.WorkerAssignment{
		ID:           id,
		ActionType:   w.actionType,
		RunID:        task.RunID,
		WorkflowID:   task.WorkflowID,
		TaskID:       task.ID,
		Input:        sanitizeWorkerInput(task.Input),
		Destination:  destination,
		ScratchScope: fmt.Sprintf("ws:%s/assignment:%s", w.store.WorkspaceID(), id),
		Deadline:     time.Now().UTC().Add(timeout),
	}
	if _, err := w.store.EnqueueAssignment(ctx, assignment); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	ticker := time.NewTicker(max(5*time.Millisecond, w.pollEvery))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			persist, cancel := persistenceContext(ctx)
			_ = w.store.CancelAssignment(persist, id)
			cancel()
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
				persist, cancel := persistenceContext(ctx)
				_ = w.store.CancelAssignment(persist, id)
				cancel()
				return nil, context.DeadlineExceeded
			}
		}
	}
}

// RunIsolatedCommand runs a local external worker binary with a clean environment,
// dedicated temporary scratch directory, process-group kill on timeout/cancel,
// and bounded stdout output.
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
	defer os.RemoveAll(scratch)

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
