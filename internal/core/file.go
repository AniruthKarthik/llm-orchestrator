package core

// FileHandle identifies an immutable revision within one workspace.
// It carries no bearer credentials and always requires authorized resolution.
type FileHandle struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Version     int    `json:"version"`
}
