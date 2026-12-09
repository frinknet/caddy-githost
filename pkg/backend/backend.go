package backend

import (
	"context"
	"io"

	"github.com/frinknet/caddy-githost/pkg/access"
	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/repo"
	"github.com/go-git/go-billy/v6"
)

type Request struct {
	Repo        repo.Repo
	Root        string
	RepoFS      billy.Filesystem
	Dir         string
	DirFS       billy.Filesystem
	ConfigDir   string
	ConfigFS    billy.Filesystem
	Handle      string
	Role        access.Role
	GitProtocol string
	Admin       bool
	Access      *access.Store
	HookRules   []config.Rule
	FilterRules []config.Rule
	Worktrees   []WorktreeConfig
}

// WorktreeConfig stores a worktree tracking configuration.
// RepoPath is the bare repository path relative to repo root (e.g., "org/repo.git").
// Branch is the branch name to track.
// Dir is the absolute path to the worktree directory.
// FS is the resolved billy filesystem for the worktree directory (resolved at provision time).
type WorktreeConfig struct {
	RepoPath string
	Branch   string
	Dir      string
	FS       billy.Filesystem
}

type Backend interface {
	UploadPack(ctx context.Context, req Request, stdin io.Reader, stdout, stderr io.Writer) error
	ReceivePack(ctx context.Context, req Request, stdin io.Reader, stdout, stderr io.Writer) error
	UploadPackInfoRefs(ctx context.Context, req Request, stdout io.Writer) error
	UploadPackHTTP(ctx context.Context, req Request, stdin io.Reader, stdout io.Writer) error
}
