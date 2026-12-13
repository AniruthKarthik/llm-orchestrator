package core

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// ArtifactType defines the kind of data stored in an artifact.
type ArtifactType string

const (
	ArtifactTypeText ArtifactType = "TEXT"
	ArtifactTypeCode ArtifactType = "CODE"
	ArtifactTypeFile ArtifactType = "FILE"
	ArtifactTypeJSON ArtifactType = "JSON"
)

// Artifact represents a piece of data produced or consumed by a task.
type Artifact struct {
	RunID      string
	ID         string
	WorkflowID string
	TaskID     string // The task that produced this artifact
	Name       string
	Type       ArtifactType
	Data       any
	Metadata   map[string]any
	CreatedAt  time.Time
}

// ArtifactRegistry manages artifacts in memory.
type ArtifactRegistry struct {
	artifacts map[string]*Artifact
	workflows map[string][]*Artifact
	runs      map[artifactRun][]*Artifact
	mu        sync.RWMutex
}

type artifactRun struct{ workflowID, runID string }

func NewArtifactRegistry() *ArtifactRegistry {
	return &ArtifactRegistry{
		artifacts: make(map[string]*Artifact),
		workflows: make(map[string][]*Artifact),
		runs:      make(map[artifactRun][]*Artifact),
	}
}

func (r *ArtifactRegistry) Register(a *Artifact) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.artifacts[a.ID]; exists {
		return fmt.Errorf("artifact already exists: %s", a.ID)
	}
	r.artifacts[a.ID] = a
	r.workflows[a.WorkflowID] = append(r.workflows[a.WorkflowID], a)
	key := artifactRun{a.WorkflowID, a.RunID}
	r.runs[key] = append(r.runs[key], a)
	return nil
}

func (r *ArtifactRegistry) Get(id string) (*Artifact, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, exists := r.artifacts[id]
	return a, exists
}

func (r *ArtifactRegistry) ListByWorkflow(workflowID string) []*Artifact {
	r.mu.RLock()
	list := append([]*Artifact{}, r.workflows[workflowID]...)
	r.mu.RUnlock()
	return sortArtifacts(list)
}

// ArtifactView exposes the artifacts registered before a stage began.
// Registrations append to the index, leaving existing entries stable.
type ArtifactView struct {
	entries []*Artifact
	once    sync.Once
	sorted  []*Artifact
}

func (r *ArtifactRegistry) View(workflowID, runID string) *ArtifactView {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return &ArtifactView{entries: r.runs[artifactRun{workflowID, runID}]}
}

// List returns a read-only, deterministic view shared by the stage workers.
func (v *ArtifactView) List() []*Artifact {
	v.once.Do(func() {
		v.sorted = sortArtifacts(append([]*Artifact(nil), v.entries...))
	})
	return v.sorted
}

func (r *ArtifactRegistry) ListByRun(workflowID, runID string) []*Artifact {
	return r.View(workflowID, runID).List()
}

func sortArtifacts(list []*Artifact) []*Artifact {
	sort.Slice(list, func(i, j int) bool {
		if list[i].TaskID == list[j].TaskID {
			return list[i].ID < list[j].ID
		}
		return list[i].TaskID < list[j].TaskID
	})
	return list
}

func (r *ArtifactRegistry) ListByTask(taskID string) []*Artifact {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]*Artifact, 0)
	for _, a := range r.artifacts {
		if a.TaskID == taskID {
			list = append(list, a)
		}
	}
	return list
}

func (r *ArtifactRegistry) ListAll() []*Artifact {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]*Artifact, 0, len(r.artifacts))
	for _, a := range r.artifacts {
		list = append(list, a)
	}
	return list
}
