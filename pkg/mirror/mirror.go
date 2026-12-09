package mirror

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/repo"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/client"
	"github.com/go-git/go-git/v6/plumbing/transport/ssh"
	"go.uber.org/zap"
	gossh "golang.org/x/crypto/ssh"
)

// mirrorState tracks consecutive fetch failures for a single mirror.
type mirrorState struct {
	firstFail time.Time
	purged    bool
}

// Fetcher mirrors upstream org repos into a local repo root on demand and on a
// poll interval. Mirrors are read-only: fetches never push back upstream.
type Fetcher struct {
	logger   *zap.Logger
	repoRoot string
	mirrors  []config.Mirror
	mu       sync.Mutex
	states   map[string]*mirrorState // keyed by mirror URL
	stop     chan struct{}
	wg       sync.WaitGroup
	// OnPurgeRepo, if set, is called for each cached repo path purged when
	// retain is exceeded. Used by the githost app to also remove worktrees
	// tracking purged repos so access is fully revoked.
	OnPurgeRepo func(repoPath string)
}

// New creates a mirror fetcher for the given mirrors under repoRoot.
func New(logger *zap.Logger, repoRoot string, mirrors []config.Mirror) *Fetcher {
	return &Fetcher{
		logger:   logger,
		repoRoot: repoRoot,
		mirrors:  mirrors,
		states:   make(map[string]*mirrorState),
		stop:     make(chan struct{}),
	}
}

// Match returns the mirror config for the given repo path, or nil if none
// matches.
func (f *Fetcher) Match(repoPath string) *config.Mirror {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.mirrors {
		m := &f.mirrors[i]
		for _, glob := range m.Repos {
			ok, err := filepath.Match(glob, repoPath)
			if err == nil && ok {
				return m
			}
		}
	}
	return nil
}

// FetchUpstream clones or fetches a repo from its mirror upstream. If the repo
// already exists locally it runs git fetch; otherwise it clones.
func (f *Fetcher) FetchUpstream(ctx context.Context, m *config.Mirror, repoPath string) error {
	dir := filepath.Join(f.repoRoot, repoPath)
	if repo.Exists(dir) {
		err := f.fetch(ctx, m, repoPath, dir)
		if err != nil {
			f.recordFailure(m)
			return err
		}
		f.clearFailure(m)
		return nil
	}
	err := f.clone(ctx, m, repoPath, dir)
	if err != nil {
		f.recordFailure(m)
		return err
	}
	f.clearFailure(m)
	return nil
}

// clone performs a bare clone of the upstream repo into dir.
func (f *Fetcher) clone(ctx context.Context, m *config.Mirror, repoPath, dir string) error {
	upstream := upstreamURL(m, repoPath)
	auth, err := sshAuth(m)
	if err != nil {
		return fmt.Errorf("mirror %s: ssh auth: %w", m.URL, err)
	}
	_, err = git.PlainCloneContext(ctx, dir, &git.CloneOptions{
		URL:           upstream,
		ClientOptions: []client.Option{client.WithSSHAuth(auth)},
		RemoteName:    "origin",
		Tags:          git.AllTags,
		Bare:          true,
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		os.RemoveAll(dir)
	}
	return err
}

// fetch runs git fetch against the upstream for an existing local clone.
func (f *Fetcher) fetch(ctx context.Context, m *config.Mirror, repoPath, dir string) error {
	auth, err := sshAuth(m)
	if err != nil {
		return fmt.Errorf("mirror %s: ssh auth: %w", m.URL, err)
	}
	r, err := git.PlainOpen(dir)
	if err != nil {
		return fmt.Errorf("mirror %s: open local repo: %w", m.URL, err)
	}
	remote, err := r.Remote("origin")
	if err != nil {
		return fmt.Errorf("mirror %s: remote origin: %w", m.URL, err)
	}
	err = remote.FetchContext(ctx, &git.FetchOptions{
		ClientOptions: []client.Option{client.WithSSHAuth(auth)},
		Tags:          git.AllTags,
		Force:         true,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return err
	}
	return nil
}

// recordFailure notes a failed fetch for m. If retain is configured and
// failures have persisted longer than that duration, it returns true so the
// caller can purge the matching local repos.
func (f *Fetcher) recordFailure(m *config.Mirror) bool {
	if m.RetainDuration <= 0 {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	state, ok := f.states[m.URL]
	if !ok {
		state = &mirrorState{firstFail: time.Now()}
		f.states[m.URL] = state
	}
	if state.purged {
		return false
	}
	if time.Since(state.firstFail) >= m.RetainDuration {
		state.purged = true
		return true
	}
	return false
}

// clearFailure resets the failure tracker for m on a successful fetch.
func (f *Fetcher) clearFailure(m *config.Mirror) {
	if m.RetainDuration <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.states, m.URL)
}

// purgeRepos deletes every cached repo under repoRoot that matches m's repos
// globs. It is called once per mirror when retain is exceeded.
func (f *Fetcher) purgeRepos(m *config.Mirror) error {
	entries, err := os.ReadDir(f.repoRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		org := entry.Name()
		repoEntries, err := os.ReadDir(filepath.Join(f.repoRoot, org))
		if err != nil {
			continue
		}
		for _, repoEntry := range repoEntries {
			if !repoEntry.IsDir() || !strings.HasSuffix(repoEntry.Name(), ".git") {
				continue
			}
			repoPath := org + "/" + repoEntry.Name()
			if !f.matchesAny(repoPath, m.Repos) {
				continue
			}
			dir := filepath.Join(f.repoRoot, repoPath)
			if err := os.RemoveAll(dir); err != nil {
				f.logger.Error("mirror purge failed",
					zap.String("url", m.URL),
					zap.String("repo", repoPath),
					zap.Error(err))
				continue
			}
			f.logger.Info("mirror purged repo after sustained failures",
				zap.String("url", m.URL),
				zap.String("repo", repoPath),
				zap.Duration("retain", m.RetainDuration))
			if f.OnPurgeRepo != nil {
				f.OnPurgeRepo(repoPath)
			}
		}
	}
	return nil
}

// upstreamURL builds the upstream SSH URL for a repo path under a mirror.
// The mirror URL is git@host:org; the repo path is org/repo.git. The org
// prefix is stripped and the remainder is appended to the mirror URL.
func upstreamURL(m *config.Mirror, repoPath string) string {
	org := orgFromURL(m.URL)
	rel := repoPath
	if org != "" {
		rel = strings.TrimPrefix(repoPath, org+"/")
	}
	base := strings.TrimSuffix(m.URL, "/")
	return base + "/" + rel
}

// orgFromURL extracts the org/path component from an scp-style or ssh:// URL.
// git@host:org → org
func orgFromURL(url string) string {
	if idx := strings.LastIndex(url, ":"); idx >= 0 {
		return strings.TrimPrefix(url[idx+1:], "/")
	}
	return ""
}

// sshAuth reads the mirror's private key from a file and returns ssh.Auth.
func sshAuth(m *config.Mirror) (*ssh.PublicKeys, error) {
	if m.Keyfile == "" {
		return nil, fmt.Errorf("no ssh key file configured for mirror %s", m.URL)
	}
	pemBytes, err := os.ReadFile(m.Keyfile)
	if err != nil {
		return nil, fmt.Errorf("read key file for %s: %w", m.URL, err)
	}
	auth, err := ssh.NewPublicKeys("git", pemBytes, "")
	if err != nil {
		return nil, fmt.Errorf("parse private key for %s: %w", m.URL, err)
	}
	auth.HostKeyCallback = func(hostname string, remote net.Addr, key gossh.PublicKey) error {
		// Accept any host key. In production this should be pinned via
		// known_hosts, but that is a config-shape question left for later.
		return nil
	}
	return auth, nil
}

// Start begins background polling for all configured mirrors. Each mirror with
// a non-zero poll interval gets its own goroutine.
func (f *Fetcher) Start(ctx context.Context) error {
	for i := range f.mirrors {
		m := &f.mirrors[i]
		if m.PollInterval <= 0 {
			continue
		}
		f.wg.Add(1)
		go f.pollLoop(ctx, m)
	}
	return nil
}

// pollLoop refetches every matching repo on the mirror's interval.
func (f *Fetcher) pollLoop(ctx context.Context, m *config.Mirror) {
	defer f.wg.Done()
	ticker := time.NewTicker(m.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.stop:
			return
		case <-ticker.C:
			if err := f.pollAll(ctx, m); err != nil {
				f.logger.Error("mirror poll failed",
					zap.String("url", m.URL),
					zap.Error(err))
			}
		}
	}
}

// pollAll fetches every repo under repoRoot that matches this mirror.
func (f *Fetcher) pollAll(ctx context.Context, m *config.Mirror) error {
	entries, err := os.ReadDir(f.repoRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		org := entry.Name()
		repoEntries, err := os.ReadDir(filepath.Join(f.repoRoot, org))
		if err != nil {
			continue
		}
		for _, repoEntry := range repoEntries {
			if !repoEntry.IsDir() || !strings.HasSuffix(repoEntry.Name(), ".git") {
				continue
			}
			repoPath := org + "/" + repoEntry.Name()
			if !f.matchesAny(repoPath, m.Repos) {
				continue
			}
			if err := f.FetchUpstream(ctx, m, repoPath); err != nil {
				f.logger.Error("mirror fetch failed",
					zap.String("url", m.URL),
					zap.String("repo", repoPath),
					zap.Error(err))
				if f.recordFailure(m) {
					if err := f.purgeRepos(m); err != nil {
						f.logger.Error("mirror purge failed",
							zap.String("url", m.URL),
							zap.Error(err))
					}
				}
			} else {
				f.clearFailure(m)
			}
		}
	}
	return nil
}

func (f *Fetcher) matchesAny(repoPath string, globs []string) bool {
	for _, g := range globs {
		if ok, _ := filepath.Match(g, repoPath); ok {
			return true
		}
	}
	return false
}

// Stop halts background polling and waits for goroutines to exit.
func (f *Fetcher) Stop() error {
	close(f.stop)
	f.wg.Wait()
	return nil
}
