package executor

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type fileWorker struct {
	db        store.Store
	operation string
}

type preparedFileMutation struct {
	handle    core.FileHandle
	expected  int
	name      string
	mediaType string
	data      []byte
	sha256Hex string
	fromTask  string
}

func prepareFileMutation(ctx context.Context, db store.Store, task *core.Task, inputs map[string]any, execCtx *ExecutionContext, operation string) (preparedFileMutation, error) {
	var input struct {
		File      core.FileHandle `json:"file"`
		FromTask  string          `json:"fromTask"`
		Name      string          `json:"name"`
		MediaType string          `json:"mediaType"`
		Content   string          `json:"content"`
		Base64    string          `json:"base64"`
	}
	sourceMap := core.DeepCopyMap(task.Input)
	if sourceMap == nil {
		sourceMap = make(map[string]any)
	}
	if deps, ok := inputs["dep_outputs"]; ok && deps != nil {
		sourceMap["dep_outputs"] = deps
	}
	if idx, ok := inputs["iteration_index"]; ok {
		sourceMap["iteration_index"] = idx
	}
	raw, err := json.Marshal(sourceMap)
	if err != nil {
		return preparedFileMutation{}, err
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return preparedFileMutation{}, fmt.Errorf("invalid file input")
	}
	if input.FromTask != "" {
		deps, _ := sourceMap["dep_outputs"].(map[string]any)
		output, ok := deps[input.FromTask].(map[string]any)
		if !ok {
			return preparedFileMutation{}, fmt.Errorf("file source must be a completed dependency")
		}
		if operation == "file.create" {
			var ok bool
			input.Content, ok = output["response"].(string)
			if !ok {
				return preparedFileMutation{}, fmt.Errorf("file source response must be text")
			}
			input.Base64 = ""
		} else {
			raw, err := json.Marshal(output["file"])
			if err != nil {
				return preparedFileMutation{}, err
			}
			if err := json.Unmarshal(raw, &input.File); err != nil {
				return preparedFileMutation{}, fmt.Errorf("dependency has no file handle")
			}
		}
	}
	data := []byte(input.Content)
	if input.Base64 != "" {
		data, err = base64.StdEncoding.Strict().DecodeString(input.Base64)
		if err != nil {
			return preparedFileMutation{}, fmt.Errorf("invalid file base64")
		}
	}
	sum := sha256.Sum256(data)
	expected := 0
	if operation == "file.create" {
		ownerRunID := task.RunID
		if execCtx != nil && execCtx.rootRunID != "" {
			ownerRunID = execCtx.rootRunID
		}
		input.File = core.FileHandle{
			ID:          fmt.Sprintf("file-%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%v", ownerRunID, task.ID, sourceMap["iteration_index"])))),
			WorkspaceID: db.WorkspaceID(),
			Version:     1,
		}
	} else {
		if _, err := db.ReadFile(ctx, input.File); err != nil {
			return preparedFileMutation{}, err
		}
		expected = input.File.Version
	}
	return preparedFileMutation{
		handle:    input.File,
		expected:  expected,
		name:      input.Name,
		mediaType: input.MediaType,
		data:      data,
		sha256Hex: hex.EncodeToString(sum[:]),
		fromTask:  input.FromTask,
	}, nil
}

func (w fileWorker) Reconcile(ctx context.Context, task *core.Task, inputs map[string]any, execCtx *ExecutionContext, _ store.ActionEffect) (bool, string, map[string]any, error) {
	if w.operation != "file.create" && w.operation != "file.write" {
		return false, "", nil, nil
	}
	mut, err := prepareFileMutation(ctx, w.db, task, inputs, execCtx, w.operation)
	if err != nil {
		return false, "", nil, err
	}
	target := mut.handle
	target.Version = mut.expected + 1
	existing, err := w.db.ReadFile(ctx, target)
	if errors.Is(err, store.ErrNotFound) {
		return false, "", nil, nil
	}
	if err != nil {
		return false, "", nil, err
	}
	if existing.SHA256 != mut.sha256Hex || existing.Name != mut.name || existing.MediaType != mut.mediaType {
		return false, "", nil, fmt.Errorf("%w: existing file version conflicts with requested mutation", ErrOutcomeUncertain)
	}
	return true, fmt.Sprintf("%s@v%d", existing.Handle.ID, existing.Handle.Version), map[string]any{
		"file": existing.Handle, "name": existing.Name, "size": existing.Size,
	}, nil
}

func (w fileWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	if w.operation == "file.read" {
		var input struct {
			File     core.FileHandle `json:"file"`
			FromTask string          `json:"fromTask"`
		}
		raw, err := json.Marshal(task.Input)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			return nil, fmt.Errorf("invalid file input")
		}
		if input.FromTask != "" {
			deps, _ := task.Input["dep_outputs"].(map[string]any)
			output, ok := deps[input.FromTask].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("file source must be a completed dependency")
			}
			raw, err := json.Marshal(output["file"])
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &input.File); err != nil {
				return nil, fmt.Errorf("dependency has no file handle")
			}
		}
		f, err := w.db.ReadFile(ctx, input.File)
		if err != nil {
			return nil, err
		}
		if f.Size > 64<<10 {
			return nil, fmt.Errorf("inline file reads are limited to 64 KiB; pass the handle for larger files")
		}
		out := map[string]any{"file": f.Handle, "size": f.Size, "mediaType": f.MediaType}
		if utf8.Valid(f.Data) {
			out["content"] = string(f.Data)
		} else {
			out["base64"] = base64.StdEncoding.EncodeToString(f.Data)
		}
		return out, nil
	}

	mut, err := prepareFileMutation(ctx, w.db, task, task.Input, execCtx, w.operation)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	if w.operation == "file.create" {
		if previous, err := w.db.ReadFile(ctx, mut.handle); err == nil {
			if previous.SHA256 != mut.sha256Hex || previous.Name != mut.name || previous.MediaType != mut.mediaType {
				return nil, fmt.Errorf("%w: %v", ErrNotApplied, store.ErrConflict)
			}
			return map[string]any{"file": previous.Handle, "name": previous.Name, "size": previous.Size}, nil
		}
	}
	actor := ""
	if execCtx != nil {
		actor = execCtx.requestedBy
	}
	if actor == "" && task.RunID != "" {
		detail, err := w.db.GetRun(ctx, task.RunID)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
		}
		actor = detail.Definition.RequestedBy
	}
	if actor == "" {
		actor = "runtime"
	}
	f, err := w.db.PutFile(ctx, store.FileRecord{
		Handle: mut.handle, Name: mut.name, MediaType: mut.mediaType, Data: mut.data,
		CreatedBy: actor, RunID: task.RunID, TaskID: task.ID, ExpiresAt: time.Now().Add(30 * 24 * time.Hour),
	}, mut.expected)
	if err != nil {
		if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: %v", ErrNotApplied, err)
		}
		return nil, err
	}
	return map[string]any{"file": f.Handle, "name": f.Name, "size": f.Size}, nil
}
