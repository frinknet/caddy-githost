package backend

import (
	"context"
	"io"

	"github.com/frinknet/caddy-githost/pkg/access"
	"github.com/frinknet/caddy-githost/pkg/repo"
)

type Request struct {
	Repo        repo.Repo
	Root        string
	Dir         string
	ConfigDir   string
	Handle      string
	Role        access.Role
	GitProtocol string
	Admin       bool
	Access      *access.Store
	Hooks       []string
	Worktrees   []WorktreeConfig
}

// WorktreeConfig stores a worktree tracking configuration.
// RepoPath is the bare repository path relative to repo root (e.g., "org/repo.git").
// Branch is the branch name to track.
// Dir is the absolute path to the worktree directory.
type WorktreeConfig struct {
	RepoPath string
	Branch   string
	Dir      string
}

type Backend interface {
	UploadPack(ctx context.Context, req Request, stdin io.Reader, stdout, stderr io.Writer) error
	ReceivePack(ctx context.Context, req Request, stdin io.Reader, stdout, stderr io.Writer) error
	UploadPackInfoRefs(ctx context.Context, req Request, stdout io.Writer) error
	UploadPackHTTP(ctx context.Context, req Request, stdin io.Reader, stdout io.Writer) error
}
