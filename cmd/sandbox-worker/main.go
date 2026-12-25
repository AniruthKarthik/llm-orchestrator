package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "job" {
		deadline, err := strconv.ParseInt(os.Args[2], 10, 64)
		remaining := time.Until(time.UnixMilli(deadline))
		if err != nil || remaining <= 0 {
			os.Exit(124)
		}
		// PID 1 enforces the same cutoff if its poller exits or loses Docker.
		timer := time.AfterFunc(min(remaining, maxJobTime), func() { os.Exit(124) })
		defer timer.Stop()
		if err := verifyJobIsolation(); err != nil {
			slog.Error("offline job isolation check failed", "error", err)
			os.Exit(1)
		}
		if err := jsonKeys(os.Stdin, os.Stdout); err != nil {
			slog.Error("offline job failed", "error", err)
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runWorker(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		slog.Error("sandbox worker stopped", "error", err)
		os.Exit(1)
	}
}

func runWorker(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("sandbox-worker", flag.ContinueOnError)
	socket := flags.String("docker-socket", "", "absolute path to the dedicated rootless Docker Unix socket")
	image := flags.String("image-id", "", "sha256 image ID of the locally built job image")
	origin := flags.String("server", "", "orchestrator HTTPS origin")
	keyFile := flags.String("worker-key-file", "", "path to the owner-only worker credential file")
	checkOnly := flags.Bool("check", false, "check the Docker job boundary and exit")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || os.Geteuid() == 0 {
		return errors.New("sandbox worker requires a non-root user and only named options")
	}
	config, err := os.MkdirTemp("", "llm-sandbox-docker-")
	if err != nil {
		return errors.New("could not create isolated Docker CLI configuration directory")
	}
	defer func() { _ = os.RemoveAll(config) }()
	runner, err := newDockerRunner(*socket, *image, config)
	if err != nil {
		return err
	}
	if err := runner.check(ctx); err != nil || *checkOnly {
		return err
	}
	key, err := readWorkerKey(*keyFile)
	if err != nil {
		return err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	worker, err := newWorker(*origin, key, transport, runner.run)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		claimed, err := worker.poll(ctx)
		var status workerHTTPError
		if errors.Is(err, errWorkerRuntime) ||
			(errors.As(err, &status) && (status == http.StatusUnauthorized || status == http.StatusForbidden)) {
			return err
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("sandbox worker poll failed", "error", err)
		}
		if err != nil || !claimed {
			waitFor(ctx, time.Second)
		}
	}
	return nil
}

func readWorkerKey(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errors.New("could not open worker key file")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", errors.New("could not inspect worker key file")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", errors.New("worker key file must be a regular owner-only file owned by the poller user")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 256))
	key := strings.TrimSpace(string(raw))
	if err != nil || len(raw) == 256 || !workerKeyPattern.MatchString(key) {
		return "", errors.New("invalid worker key file")
	}
	return key, nil
}

func jsonKeys(in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(in, maxInputBytes+1))
	var object map[string]json.RawMessage
	if err != nil || len(raw) > maxInputBytes || json.Unmarshal(raw, &object) != nil || object == nil {
		return errors.New("offline job requires one bounded JSON object")
	}
	result := keysOutput{Keys: make([]string, 0, len(object))}
	for key, value := range object {
		// Keep the names of redacted fields out of the derived result.
		if string(value) != `"[REDACTED]"` {
			result.Keys = append(result.Keys, key)
		}
	}
	sort.Strings(result.Keys)
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = out.Write(encoded)
	return err
}

func verifyJobIsolation() error {
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Flags&net.FlagLoopback == 0 || os.Geteuid() != 65534 {
		return errors.New("job requires a non-root user and a loopback-only network")
	}
	mounts, err := os.ReadFile("/proc/mounts")
	if err != nil || !slices.ContainsFunc(strings.Split(string(mounts), "\n"), func(line string) bool {
		fields := strings.Fields(line)
		return len(fields) > 3 && fields[1] == "/" && slices.Contains(strings.Split(fields[3], ","), "ro")
	}) {
		return errors.New("job requires a read-only root filesystem")
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return errors.New("could not verify job process security settings")
	}
	statusFields := strings.Fields(string(status))
	for name, expected := range map[string]string{"CapEff:": "0000000000000000", "NoNewPrivs:": "1", "Seccomp:": "2"} {
		index := slices.Index(statusFields, name)
		if index < 0 || index+1 >= len(statusFields) || statusFields[index+1] != expected {
			return fmt.Errorf("required job process setting is missing: %s", name)
		}
	}
	for file, expected := range map[string]string{"memory.max": "67108864", "memory.swap.max": "0", "pids.max": "16", "cpu.max": "25000 100000"} {
		value, err := os.ReadFile("/sys/fs/cgroup/" + file)
		if err != nil || strings.TrimSpace(string(value)) != expected {
			return fmt.Errorf("job cgroup bound is unavailable: %s", file)
		}
	}
	return nil
}
