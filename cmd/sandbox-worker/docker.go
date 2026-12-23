package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	imageIDPattern   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	errWorkerRuntime = errors.New("worker container runtime unavailable")
)

type daemonInfo struct {
	CgroupDriver    string
	CgroupVersion   string
	SecurityOptions []string
}

func (d daemonInfo) validate() error {
	if !slices.Contains(d.SecurityOptions, "name=rootless") || d.CgroupDriver != "systemd" || d.CgroupVersion != "2" {
		return fmt.Errorf("%w: rootless Docker with systemd cgroup v2 is required", errWorkerRuntime)
	}
	if !slices.ContainsFunc(d.SecurityOptions, func(option string) bool {
		return option == "name=seccomp" || strings.HasPrefix(option, "name=seccomp,")
	}) {
		return fmt.Errorf("%w: Docker seccomp is required", errWorkerRuntime)
	}
	return nil
}

type dockerRunner struct {
	program string
	socket  string
	image   string
	config  string
}

func newDockerRunner(socket, image, config string) (dockerRunner, error) {
	if !imageIDPattern.MatchString(image) {
		return dockerRunner{}, errors.New("worker requires a pinned local sha256 image ID")
	}
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return dockerRunner{}, errors.New("worker requires an absolute Docker Unix socket path")
	}
	info, err := os.Lstat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return dockerRunner{}, errors.New("worker Docker socket is unavailable")
	}
	program, err := exec.LookPath("docker")
	if err != nil || !filepath.IsAbs(program) {
		return dockerRunner{}, errors.New("worker requires an installed Docker CLI")
	}
	return dockerRunner{program: program, socket: socket, image: image, config: config}, nil
}

type boundedOutput struct {
	buffer   bytes.Buffer
	limit    int
	cancel   context.CancelFunc
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		b.overflow = true
		b.cancel()
		return 0, errors.New("command output exceeded its byte limit")
	}
	return b.buffer.Write(p)
}

func (r dockerRunner) command(ctx context.Context, input []byte, limit int, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.program, append([]string{"--host", "unix://" + r.socket, "--config", r.config}, args...)...)
	// The daemon address and CLI configuration are explicit. No poller
	// environment, including provider or proxy settings, reaches Docker.
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.Stdin = bytes.NewReader(input)
	out := &boundedOutput{limit: limit, cancel: cancel}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if out.overflow {
		return nil, errors.New("Docker command exceeded its output limit")
	}
	if err != nil {
		return nil, fmt.Errorf("Docker command failed: %w", err)
	}
	return out.buffer.Bytes(), nil
}

func (r dockerRunner) checkDaemon(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	const format = `{"CgroupDriver":{{json .CgroupDriver}},"CgroupVersion":{{json .CgroupVersion}},"SecurityOptions":{{json .SecurityOptions}}}`
	raw, err := r.command(ctx, nil, 4096, "info", "--format", format)
	if err := parent.Err(); err != nil {
		return err
	}
	var info daemonInfo
	if err != nil || json.Unmarshal(raw, &info) != nil {
		return fmt.Errorf("%w: could not verify Docker properties", errWorkerRuntime)
	}
	return info.validate()
}

func (r dockerRunner) check(ctx context.Context) error {
	if err := r.checkDaemon(ctx); err != nil {
		return err
	}
	jobCtx, cancel := context.WithTimeout(ctx, maxJobTime)
	defer cancel()
	raw, err := r.runContainer(jobCtx, []byte(`{"ready":true}`), 128)
	if err != nil {
		return fmt.Errorf("%w: Docker canary failed: %v", errWorkerRuntime, err)
	}
	if strings.TrimSpace(string(raw)) != `{"keys":["ready"]}` {
		return fmt.Errorf("%w: Docker canary returned an invalid result", errWorkerRuntime)
	}
	return nil
}

func (r dockerRunner) run(ctx context.Context, input json.RawMessage, limit int) ([]byte, error) {
	if err := r.checkDaemon(ctx); err != nil {
		return nil, err
	}
	return r.runContainer(ctx, input, limit)
}

func (r dockerRunner) createArgs(name string, deadline time.Time) []string {
	return []string{
		"container", "create", "--interactive", "--name", name, "--pull=never",
		"--network=none", "--read-only", "--ipc=private", "--cgroupns=private", "--user=65534:65534",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--no-healthcheck",
		"--tmpfs=/scratch:rw,noexec,nosuid,nodev,size=8m,mode=1777",
		"--memory=64m", "--memory-swap=64m", "--pids-limit=16", "--cpus=0.25",
		"--log-driver=none", "--entrypoint=/sandbox-worker",
		r.image, "job", strconv.FormatInt(deadline.UnixMilli(), 10),
	}
}

func (r dockerRunner) runContainer(ctx context.Context, input []byte, limit int) (raw []byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, maxJobTime)
	defer cancel()
	deadline, _ := ctx.Deadline()
	name := "llm-sandbox-" + strings.ToLower(rand.Text())
	defer func() {
		if cleanupErr := r.cleanup(context.WithoutCancel(ctx), name); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()
	if _, err := r.command(ctx, nil, 128, r.createArgs(name, deadline)...); err != nil {
		return nil, err
	}
	return r.command(ctx, input, limit, "container", "start", "--attach", "--interactive", name)
}

func (r dockerRunner) cleanup(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := r.command(ctx, nil, 128, "container", "rm", "--force", "--volumes", name); err == nil {
		return nil
	}
	existing, err := r.command(ctx, nil, 128, "container", "ls", "--all", "--quiet", "--filter", "name=^/"+name+"$")
	if err == nil && len(bytes.TrimSpace(existing)) == 0 {
		return nil
	}
	return fmt.Errorf("%w: could not confirm removal of job container %s", errWorkerRuntime, name)
}
