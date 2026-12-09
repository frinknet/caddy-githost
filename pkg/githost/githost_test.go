package githost

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/frinknet/caddy-githost/pkg/backend"
	"github.com/frinknet/caddy-githost/pkg/config"
	"go.uber.org/zap"
)

func TestCaddyModule(t *testing.T) {
	info := GitHost{}.CaddyModule()
	if info.ID != "githost" {
		t.Errorf("module ID = %q, want %q", info.ID, "githost")
	}
	if info.New == nil {
		t.Fatal("module New is nil")
	}
	if _, ok := info.New().(*GitHost); !ok {
		t.Fatalf("module New returned %T, want *GitHost", info.New())
	}
}

func TestApplyDefaults(t *testing.T) {
	g := new(GitHost)
	g.ApplyDefaults()

	if g.ListenAddr != config.DefaultListenAddr {
		t.Errorf("listen_addr = %q, want %q", g.ListenAddr, config.DefaultListenAddr)
	}
	if g.RepoRoot.Path != config.DefaultRepoRoot {
		t.Errorf("repo_root = %q, want %q", g.RepoRoot.Path, config.DefaultRepoRoot)
	}
	if g.ConfigDir.Path != config.DefaultConfigDir {
		t.Errorf("config_dir = %q, want %q", g.ConfigDir.Path, config.DefaultConfigDir)
	}
}

func TestPurgeWorktreesRemovesMatchingWorktreeDirs(t *testing.T) {
	root := t.TempDir()
	mustDir := func(rel string) {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	mustDir("wt/site")
	mustDir("wt/other")

	g := &GitHost{
		logger: zap.NewNop(),
		worktrees: []backend.WorktreeConfig{
			{RepoPath: "acme/app.git", Dir: filepath.Join(root, "wt", "site")},
			{RepoPath: "acme/other.git", Dir: filepath.Join(root, "wt", "other")},
		},
	}
	g.purgeWorktrees("acme/app.git")

	if repoExists(filepath.Join(root, "wt", "site")) {
		t.Error("wt/site worktree not removed")
	}
	if !repoExists(filepath.Join(root, "wt", "other")) {
		t.Error("wt/other worktree was removed but tracks a different repo")
	}
}

func repoExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}
