package githost

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/caddyserver/caddy/v2"
	gossh "golang.org/x/crypto/ssh"

	"github.com/frinknet/caddy-githost/pkg/access"
	"github.com/frinknet/caddy-githost/pkg/backend"
	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/mirror"
	"github.com/frinknet/caddy-githost/pkg/transport"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/osfs"
	"go.uber.org/zap"
)

const hostKeyPath = "githost/ssh_host_ed25519"

func init() {
	caddy.RegisterModule(GitHost{})
}

type GitHost struct {
	config.Config
	server    *transport.Server
	store     *access.Store
	backend   backend.Backend
	fetcher   *mirror.Fetcher
	startCtx  context.Context
	worktrees []backend.WorktreeConfig
	repoFS    billy.Filesystem
	configFS  billy.Filesystem
	logger    *zap.Logger
}

func (GitHost) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "githost",
		New: func() caddy.Module { return new(GitHost) },
	}
}

func (g *GitHost) Provision(ctx caddy.Context) error {
	g.startCtx = ctx
	g.logger = ctx.Logger()
	g.ApplyDefaults()
	if err := g.Validate(); err != nil {
		return err
	}

	// Resolve filesystems from Caddy's filesystem registry.
	var repoFS billy.Filesystem
	if g.RepoRoot.FSName == "" {
		// Default OS filesystem: use osfs directly for read-write access.
		repoFS = osfs.New(g.RepoRoot.Path)
	} else {
		fsys, err := g.resolveFS(ctx, g.RepoRoot.FSName, g.RepoRoot.Path)
		if err != nil {
			return err
		}
		repoFS = backend.NewIOFSAdapter(fsys)
	}
	var configFS billy.Filesystem
	if g.ConfigDir.FSName == "" {
		configFS = osfs.New(g.ConfigDir.Path)
	} else {
		fsys, err := g.resolveFS(ctx, g.ConfigDir.FSName, g.ConfigDir.Path)
		if err != nil {
			return err
		}
		configFS = backend.NewIOFSAdapter(fsys)
	}
	g.repoFS = repoFS
	g.configFS = configFS

	// Create directories only for the default OS filesystem.
	// Custom filesystems are assumed to already exist at the given path.
	if g.RepoRoot.FSName == "" {
		if err := os.MkdirAll(g.RepoRoot.Path, 0o755); err != nil {
			return err
		}
	}
	if g.ConfigDir.FSName == "" {
		if err := os.MkdirAll(g.ConfigDir.Path, 0o755); err != nil {
			return err
		}
	}

	store, err := access.Open(g.ConfigDir.Path)
	if err != nil {
		return err
	}
	g.store = store
	g.backend = backend.New(ctx.Logger())
	var hostKey gossh.Signer
	if secret := strings.TrimSpace(g.Secret); secret != "" {
		hostKey, err = transport.HostKeyFromPhrase(secret)
	} else {
		hostKey, err = transport.LoadOrCreateHostKey(ctx, ctx.Storage(), hostKeyPath)
	}
	if err != nil {
		return err
	}

	g.fetcher = mirror.New(ctx.Logger(), g.RepoRoot.Path, g.Mirrors)
	g.fetcher.OnPurgeRepo = func(repoPath string) {
		g.purgeWorktrees(repoPath)
	}
	g.server = transport.NewServer(transport.Options{
		ListenAddr:  g.ListenAddr,
		RepoRoot:    g.RepoRoot.Path,
		RepoFS:      g.repoFS,
		ConfigRepo:  g.ConfigRepo,
		ConfigDir:   g.ConfigDir.Path,
		ConfigFS:    g.configFS,
		Store:       g.store,
		Backend:     g.backend,
		HostKey:     hostKey,
		HookRules:   g.Hooks,
		FilterRules: g.Filters,
		Logger:      ctx.Logger(),
		Worktrees:   g.worktrees,
		Fetcher:     g.fetcher,
	})
	return nil
}

// resolveFS returns the io/fs.FS for the given filesystem name and path.
// An empty fsName uses the default filesystem. For non-default filesystems,
// the path must already exist.
func (g *GitHost) resolveFS(ctx caddy.Context, fsName, path string) (fs.FS, error) {
	if fsName != "" {
		fsys, ok := ctx.FileSystems().Get(fsName)
		if !ok {
			return nil, fmt.Errorf("githost: filesystem %q not found", fsName)
		}
		// For non-default filesystems, verify the path exists.
		if _, err := fs.Stat(fsys, path); err != nil {
			return nil, fmt.Errorf("githost: directory %q does not exist on filesystem %q: %w", path, fsName, err)
		}
		return fsys, nil
	}
	return ctx.FileSystems().Default(), nil
}

func (g *GitHost) Start() error {
	if g.server == nil {
		return nil
	}
	if err := g.server.Start(); err != nil {
		return err
	}
	if g.fetcher != nil {
		if err := g.fetcher.Start(g.startCtx); err != nil {
			return err
		}
	}
	return nil
}

func (g *GitHost) Stop() error {
	if g.server == nil {
		return nil
	}
	if err := g.server.Stop(); err != nil {
		return err
	}
	if g.fetcher != nil {
		if err := g.fetcher.Stop(); err != nil {
			return err
		}
	}
	return nil
}

// RegisterWorktree registers a worktree configuration for post-push updates.
func (g *GitHost) RegisterWorktree(cfg backend.WorktreeConfig) error {
	if cfg.RepoPath == "" {
		return fmt.Errorf("githost: worktree repo path is required")
	}
	if cfg.Branch == "" {
		return fmt.Errorf("githost: worktree branch is required")
	}
	if cfg.Dir == "" {
		return fmt.Errorf("githost: worktree dir is required")
	}
	if !filepath.IsAbs(cfg.Dir) {
		return fmt.Errorf("githost: worktree dir must be absolute: %q", cfg.Dir)
	}
	g.worktrees = append(g.worktrees, cfg)
	return nil
}

// purgeWorktrees removes the worktree directories of every registered
// worktree tracking repoPath. It is invoked by the mirror fetcher when retain
// expires a cached repo, so revoking the repo also revokes the worktree that
// serves it.
func (g *GitHost) purgeWorktrees(repoPath string) {
	for _, wc := range g.worktrees {
		if wc.RepoPath != repoPath {
			continue
		}
		if err := os.RemoveAll(wc.Dir); err != nil {
			g.logger.Error("worktree purge failed",
				zap.String("repo", repoPath),
				zap.String("dir", wc.Dir),
				zap.Error(err))
			continue
		}
		g.logger.Info("worktree purged after retain timeout",
			zap.String("repo", repoPath),
			zap.String("dir", wc.Dir))
	}
}

var (
	_ caddy.Module      = (*GitHost)(nil)
	_ caddy.App         = (*GitHost)(nil)
	_ caddy.Provisioner = (*GitHost)(nil)
)
