package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDaemonRequiresRootlessWithSeccompAndCgroupV2(t *testing.T) {
	valid := daemonInfo{CgroupDriver: "systemd", CgroupVersion: "2",
		SecurityOptions: []string{"name=seccomp,profile=builtin", "name=rootless"}}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []daemonInfo{
		{CgroupDriver: "systemd", CgroupVersion: "2", SecurityOptions: []string{"name=seccomp,profile=builtin"}},
		{CgroupDriver: "systemd", CgroupVersion: "2", SecurityOptions: []string{"name=rootless"}},
		{CgroupDriver: "none", CgroupVersion: "2", SecurityOptions: valid.SecurityOptions},
		{CgroupDriver: "systemd", CgroupVersion: "1", SecurityOptions: valid.SecurityOptions},
	} {
		if err := invalid.validate(); err == nil {
			t.Errorf("accepted unsafe daemon properties: %+v", invalid)
		}
	}
}

func TestDockerCreateUsesFixedContainerAuthority(t *testing.T) {
	runner := dockerRunner{image: "sha256:" + strings.Repeat("a", 64)}
	deadline := time.Unix(1800000000, 0)
	args := runner.createArgs("llm-sandbox-fixture", deadline)
	for _, required := range []string{
		"--pull=never", "--network=none", "--read-only", "--user=65534:65534", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--memory=64m", "--memory-swap=64m", "--pids-limit=16",
		"--cpus=0.25", "--log-driver=none", "--entrypoint=/sandbox-worker", "--no-healthcheck",
	} {
		if !slices.Contains(args, required) {
			t.Errorf("missing container setting %s", required)
		}
	}
	for _, arg := range args {
		for _, forbidden := range []string{"--mount", "--volume", "--device", "--privileged", "--env", "--publish"} {
			if strings.HasPrefix(arg, forbidden) {
				t.Errorf("unsafe container setting %s", arg)
			}
		}
	}
	if !reflect.DeepEqual(args[len(args)-3:], []string{runner.image, "job", strconv.FormatInt(deadline.UnixMilli(), 10)}) {
		t.Errorf("incorrect fixed launch command: %v", args)
	}
}

func TestOversizedCommandOutputCancelsCapture(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var buf boundedOutput
	buf.limit, buf.cancel = 8, cancel
	if _, err := buf.Write([]byte("1234")); err != nil {
		t.Fatal(err)
	}
	if _, err := buf.Write([]byte("56789")); err == nil {
		t.Fatal("capture exceeded its bound")
	}
	if ctx.Err() == nil || buf.buffer.Len() != 4 {
		t.Fatal("oversized output was retained or capture was left running")
	}
}

func TestStreamingCommandOutputCannotBypassBound(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	buf := &boundedOutput{limit: 8, cancel: cancel}
	// Hide WriterTo, as a pipe can use the destination's ReaderFrom.
	input := struct{ io.Reader }{strings.NewReader("excessive output")}
	if _, err := io.Copy(buf, input); err == nil || ctx.Err() == nil || buf.buffer.Len() > 8 {
		t.Fatalf("copy bypassed the bound: %d bytes, error %v", buf.buffer.Len(), err)
	}
}

func TestOfflineJSONKeys(t *testing.T) {
	var out bytes.Buffer
	if err := jsonKeys(strings.NewReader(`{"z":1,"a":{"x":2},"password":"[REDACTED]"}`), &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != `{"keys":["a","z"]}` {
		t.Fatalf("unexpected transform output %s", got)
	}
	for _, input := range []string{`null`, `[]`, `{} {}`, `{"large":"` + strings.Repeat("a", 32768) + `"}`} {
		out.Reset()
		if err := jsonKeys(strings.NewReader(input), &out); err == nil || out.Len() != 0 {
			t.Errorf("accepted invalid or oversized input of %d bytes", len(input))
		}
	}
}

// The test exercises the real confinement checks and Docker process path with a
// trusted job. Production admission through checkDaemon is verified separately.
func TestDockerTrustedJob(t *testing.T) {
	if os.Getenv("TEST_SANDBOX_IMAGE") == "" {
		t.Skip("set TEST_SANDBOX_IMAGE to a locally built sandbox-worker image ID")
	}
	runner, err := newDockerRunner(os.Getenv("TEST_SANDBOX_DOCKER_SOCKET"), os.Getenv("TEST_SANDBOX_IMAGE"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := runner.runContainer(t.Context(), []byte(`{"b":true,"a":1}`), 256)
	if err != nil || strings.TrimSpace(string(raw)) != `{"keys":["a","b"]}` {
		t.Fatalf("trusted container returned %q, %v", raw, err)
	}
	if _, err := runner.runContainer(t.Context(), []byte(`{"b":true,"a":1}`), 4); err == nil {
		t.Fatal("Docker job output exceeded the bound")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runner.runContainer(ctx, []byte(`{}`), 256); err == nil {
		t.Fatal("Docker job started after cancellation")
	}
}

func TestDockerConfigurationRequiresPinnedImageAndUnixSocket(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ socket, image string }{
		{"/run/user/1001/docker.sock", "sandbox-worker:latest"},
		{"unix:///run/user/1001/docker.sock", image},
		{"relative.sock", image},
		{filepath.Join(t.TempDir(), "absent.sock"), image},
	} {
		if _, err := newDockerRunner(tc.socket, tc.image, t.TempDir()); err == nil {
			t.Errorf("accepted unsupported Docker configuration: %+v", tc)
		}
	}
}

func TestCanceledDaemonCheckIsAJobFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	runner := dockerRunner{program: "/bin/false", config: t.TempDir()}
	if err := runner.checkDaemon(ctx); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errWorkerRuntime) {
		t.Fatalf("assignment deadline stopped a healthy worker: %v", err)
	}
}

func TestDockerJobEnforcesDeadlineWithoutPoller(t *testing.T) {
	if os.Getenv("TEST_SANDBOX_IMAGE") == "" {
		t.Skip("set TEST_SANDBOX_IMAGE to a locally built sandbox-worker image ID")
	}
	runner, err := newDockerRunner(os.Getenv("TEST_SANDBOX_DOCKER_SOCKET"), os.Getenv("TEST_SANDBOX_IMAGE"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := "llm-sandbox-test-" + strings.ToLower(rand.Text())
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	// Hold the container's stdin open without an attached poller.
	deadline := time.Now().Add(3 * time.Second)
	args := runner.createArgs(name, deadline)
	if _, err := runner.command(ctx, nil, 128, args...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runner.cleanup(context.Background(), name); err != nil {
			t.Error(err)
		}
	})
	if _, err := runner.command(ctx, nil, 128, "container", "start", name); err != nil {
		t.Fatal(err)
	}
	raw, err := runner.command(ctx, nil, 128, "container", "wait", name)
	if err != nil || strings.TrimSpace(string(raw)) != "124" {
		t.Fatalf("container did not enforce its own deadline: exit code %q, error %v", raw, err)
	}
}

func TestDockerCleanupRemovesAnActiveJob(t *testing.T) {
	if os.Getenv("TEST_SANDBOX_IMAGE") == "" {
		t.Skip("set TEST_SANDBOX_IMAGE to a locally built sandbox-worker image ID")
	}
	runner, err := newDockerRunner(os.Getenv("TEST_SANDBOX_DOCKER_SOCKET"), os.Getenv("TEST_SANDBOX_IMAGE"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := "llm-sandbox-test-" + strings.ToLower(rand.Text())
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	t.Cleanup(func() {
		if err := runner.cleanup(context.Background(), name); err != nil {
			t.Error(err)
		}
	})
	if _, err := runner.command(ctx, nil, 128, runner.createArgs(name, time.Now().Add(maxJobTime))...); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.command(ctx, nil, 128, "container", "start", name); err != nil {
		t.Fatal(err)
	}
	running, err := runner.command(ctx, nil, 128, "container", "inspect", "--format", "{{.State.Running}}", name)
	if err != nil || strings.TrimSpace(string(running)) != "true" {
		t.Fatalf("fixture was not running before cleanup: %q %v", running, err)
	}
	if err := runner.cleanup(ctx, name); err != nil {
		t.Fatal(err)
	}
	existing, err := runner.command(ctx, nil, 128, "container", "ls", "--all", "--quiet", "--filter", "name=^/"+name+"$")
	if err != nil || len(bytes.TrimSpace(existing)) != 0 {
		t.Fatalf("active job remained after cleanup: %q %v", existing, err)
	}
}

func TestReadWorkerKeyRequiresAnOwnerOnlyRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "worker.key")
	const credential = "wrk-fixture-key"
	if err := os.WriteFile(path, []byte(credential+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if key, err := readWorkerKey(path); err != nil || key != credential {
		t.Fatal("worker could not read a valid owner-only credential")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkerKey(link); err == nil {
		t.Fatal("worker accepted a symlink as its credential file")
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readWorkerKey(path); err == nil {
		t.Fatal("worker accepted a group-readable credential")
	}
}
