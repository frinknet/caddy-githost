package mirror

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/repo"
	"go.uber.org/zap"
)

func TestMatch(t *testing.T) {
	f := &Fetcher{
		mirrors: []config.Mirror{
			{URL: "git@github.com:acme", Repos: []string{"acme/*"}},
			{URL: "git@gitlab.com:other", Repos: []string{"other/*"}},
		},
	}

	if m := f.Match("acme/app.git"); m == nil || m.URL != "git@github.com:acme" {
		t.Errorf("Match(acme/app.git) = %v, want acme mirror", m)
	}
	if m := f.Match("other/tools.git"); m == nil || m.URL != "git@gitlab.com:other" {
		t.Errorf("Match(other/tools.git) = %v, want other mirror", m)
	}
	if m := f.Match("unknown/repo.git"); m != nil {
		t.Errorf("Match(unknown/repo.git) = %v, want nil", m)
	}
}

func TestUpstreamURL(t *testing.T) {
	cases := []struct {
		mirrorURL string
		repoPath  string
		want      string
	}{
		{"git@github.com:acme", "acme/app.git", "git@github.com:acme/app.git"},
		{"git@github.com:acme", "acme/tools.git", "git@github.com:acme/tools.git"},
		{"git@gitlab.com:org", "org/sub/repo.git", "git@gitlab.com:org/sub/repo.git"},
	}
	for _, c := range cases {
		m := config.Mirror{URL: c.mirrorURL, Repos: []string{"*"}}
		got := upstreamURL(&m, c.repoPath)
		if got != c.want {
			t.Errorf("upstreamURL(%q, %q) = %q, want %q", c.mirrorURL, c.repoPath, got, c.want)
		}
	}
}

func TestNewPreservesMirrors(t *testing.T) {
	mirrors := []config.Mirror{
		{URL: "git@github.com:acme", Repos: []string{"acme/*"}, PollInterval: 5 * time.Minute},
	}
	f := New(nil, "/tmp/repos", mirrors)
	if f.repoRoot != "/tmp/repos" {
		t.Errorf("repoRoot = %q, want %q", f.repoRoot, "/tmp/repos")
	}
	if len(f.mirrors) != 1 || f.mirrors[0].PollInterval != 5*time.Minute {
		t.Errorf("mirrors not preserved: %#v", f.mirrors)
	}
}

func TestPurgeReposRemovesMatchingReposAndCallsOnPurgeRepo(t *testing.T) {
	root := t.TempDir()
	mustDir := func(rel string) {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	mustDir("acme/app.git")
	mustDir("acme/tools.git")
	mustDir("other/app.git")
	// non-.git dirs are ignored
	mustDir("acme/notagit")

	var purged []string
	f := &Fetcher{
		repoRoot: root,
		logger:   zap.NewNop(),
		OnPurgeRepo: func(repoPath string) {
			purged = append(purged, repoPath)
		},
	}
	m := &config.Mirror{URL: "git@github.com:acme", Repos: []string{"acme/*"}}
	if err := f.purgeRepos(m); err != nil {
		t.Fatalf("purgeRepos: %v", err)
	}

	if len(purged) != 2 {
		t.Fatalf("OnPurgeRepo called %d times, want 2: %v", len(purged), purged)
	}
	have := map[string]bool{}
	for _, p := range purged {
		have[p] = true
	}
	if !have["acme/app.git"] || !have["acme/tools.git"] {
		t.Errorf("OnPurgeRepo repos = %v, want acme/app.git and acme/tools.git", purged)
	}

	if repo.Exists(filepath.Join(root, "acme", "app.git")) {
		t.Error("acme/app.git not removed")
	}
	if repo.Exists(filepath.Join(root, "acme", "tools.git")) {
		t.Error("acme/tools.git not removed")
	}
	if !repo.Exists(filepath.Join(root, "other", "app.git")) {
		t.Error("other/app.git was removed but does not match acme/*")
	}
	if !repo.Exists(filepath.Join(root, "acme", "notagit")) {
		t.Error("acme/notagit was removed but does not end in .git")
	}
}
