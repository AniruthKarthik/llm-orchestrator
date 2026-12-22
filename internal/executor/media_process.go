package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
)

const mediaCmdTimeout = 30 * time.Second

func runIsolatedMediaCmd(ctx context.Context, limit int, setup func(string) (string, []string, error)) ([]byte, error) {
	scratch, err := os.MkdirTemp("", "orch-media-*")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(scratch)
	}()

	name, args, err := setup(scratch)
	if err != nil {
		return nil, err
	}
	return runMediaCommand(ctx, scratch, limit, name, args...)
}

func runMediaCommand(ctx context.Context, scratch string, limit int, name string, args ...string) ([]byte, error) {
	runCtx, cancel := context.WithTimeout(ctx, mediaCmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Dir = scratch
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + scratch, "TMPDIR=" + scratch, "OMP_THREAD_LIMIT=2"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, remaining: 4096}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stopRead := context.AfterFunc(runCtx, func() { _ = stdout.Close() })
	defer stopRead()
	out, readErr := io.ReadAll(io.LimitReader(stdout, int64(limit)+1))
	if readErr != nil || len(out) > limit {
		contextErr := runCtx.Err()
		cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		if contextErr != nil {
			return nil, contextErr
		}
		if readErr != nil {
			return nil, readErr
		}
		return nil, fmt.Errorf("%w: media tool output exceeded %d bytes", ErrNotApplied, limit)
	}
	waitErr := cmd.Wait()
	if err := runCtx.Err(); err != nil {
		return nil, err
	}
	if waitErr != nil {
		return nil, fmt.Errorf("%s failed: %w (%s)", filepath.Base(name), waitErr, observer.RedactString(strings.TrimSpace(stderr.String())))
	}
	return out, nil
}

func readMediaFile(scratch, name string, limit int) ([]byte, error) {
	info, err := os.Lstat(filepath.Join(scratch, name))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(limit) {
		return nil, fmt.Errorf("%w: media output must be a regular file of at most %d bytes", ErrNotApplied, limit)
	}
	f, err := os.OpenInRoot(scratch, name)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
	}()

	out, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(out) > limit {
		return nil, fmt.Errorf("%w: media output exceeded %d bytes", ErrNotApplied, limit)
	}
	return out, nil
}
