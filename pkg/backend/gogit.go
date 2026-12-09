package backend

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/frinknet/caddy-githost/pkg/access"
	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/filter"
	"github.com/frinknet/caddy-githost/pkg/repo"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/cache"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/plumbing/protocol/packp"
	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/go-git/go-git/v6/storage"
	"github.com/go-git/go-git/v6/storage/filesystem"
	"github.com/go-git/go-git/v6/utils/ioutil"
	xworktree "github.com/go-git/go-git/v6/x/plumbing/worktree"
	"go.uber.org/zap"
)

type GoGit struct {
	locks  sync.Map
	logger *zap.Logger
}

func New(logger *zap.Logger) *GoGit {
	return &GoGit{logger: logger}
}

func (b *GoGit) UploadPack(ctx context.Context, req Request, stdin io.Reader, stdout, _ io.Writer) error {
	st, err := openStore(req.Dir, repoFSFor(req))
	if err != nil {
		return err
	}

	lock := b.repoLock(req.Dir)
	lock.RLock()
	defer lock.RUnlock()

	return transport.UploadPack(ctx, st,
		io.NopCloser(stdin),
		ioutil.WriteNopCloser(stdout),
		&transport.UploadPackRequest{
			GitProtocol:   req.GitProtocol,
			AdvertiseRefs: false,
			StatelessRPC:  false,
		})
}

func (b *GoGit) UploadPackInfoRefs(ctx context.Context, req Request, stdout io.Writer) error {
	st, err := openStore(req.Dir, repoFSFor(req))
	if err != nil {
		return err
	}

	lock := b.repoLock(req.Dir)
	lock.RLock()
	defer lock.RUnlock()

	return transport.UploadPack(ctx, st, nil,
		ioutil.WriteNopCloser(stdout),
		&transport.UploadPackRequest{
			GitProtocol:   req.GitProtocol,
			AdvertiseRefs: true,
			StatelessRPC:  true,
		})
}

func (b *GoGit) UploadPackHTTP(ctx context.Context, req Request, stdin io.Reader, stdout io.Writer) error {
	st, err := openStore(req.Dir, repoFSFor(req))
	if err != nil {
		return err
	}

	lock := b.repoLock(req.Dir)
	lock.RLock()
	defer lock.RUnlock()

	return transport.UploadPack(ctx, st,
		io.NopCloser(stdin),
		ioutil.WriteNopCloser(stdout),
		&transport.UploadPackRequest{
			GitProtocol:   req.GitProtocol,
			AdvertiseRefs: false,
			StatelessRPC:  true,
		})
}

func (b *GoGit) ReceivePack(ctx context.Context, req Request, stdin io.Reader, stdout, _ io.Writer) error {
	st, err := openStore(req.Dir, repoFSFor(req))
	if err != nil {
		return err
	}

	lock := b.repoLock(req.Dir)
	lock.Lock()
	defer lock.Unlock()

	var deleteRepo bool
	var adminSyncErr error
	var pushedBranches []string
	err = transport.ReceivePack(ctx, st,
		io.NopCloser(stdin),
		ioutil.WriteNopCloser(stdout),
		&transport.ReceivePackRequest{
			GitProtocol:   req.GitProtocol,
			AdvertiseRefs: false,
			StatelessRPC:  false,
			Hooks: transport.ReceivePackHooks{
				PreReceive: func(_ context.Context, info *transport.PreReceiveInfo) error {
					if req.Admin {
						files, err := proposedAdminFiles(info.Storer, info.Commands)
						if err != nil {
							return err
						}
						return validateAdminPush(req, files)
					}

					if err := checkPushPolicy(req, info); err != nil {
						return err
					}
					remove, err := checkDeletion(req, info)
					deleteRepo = remove && err == nil
					if err != nil {
						return err
					}

					// Run filter checks on proposed files before refs move.
					// Any non-200 response aborts the push.
					if err := checkFilters(ctx, b.logger, info.Storer, req.FilterRules, req.Repo.String(), req.Handle, info.Commands); err != nil {
						return err
					}
					return nil
				},
				PostReceive: func(_ context.Context, info *transport.PostReceiveInfo) error {
					pushedBranches = affectedBranches(info.Commands)
					if req.Admin {
						if req.Access == nil {
							adminSyncErr = fmt.Errorf("config repository: access store is not configured")
							return adminSyncErr
						}
						if err := SyncWorktree(req.Dir, req.ConfigDir); err != nil {
							adminSyncErr = err
							return err
						}
						adminSyncErr = req.Access.Reload()
						if adminSyncErr != nil {
							return adminSyncErr
						}
					}
					// Sync worktrees for this push (all pushes, admin or not)
					repoName := req.Repo.String()
					for _, wc := range req.Worktrees {
						if wc.RepoPath == repoName {
							for _, branch := range pushedBranches {
								if strings.HasPrefix(branch, ":") {
									continue // deletion, skip
								}
								if branch != wc.Branch {
									continue // not this worktree's branch
								}
								if err := SyncWorktreeFromRequest(req.Root, wc, branch); err != nil {
									if b.logger != nil {
										b.logger.Error("worktree sync failed",
											zap.String("repo", repoName),
											zap.String("branch", branch),
											zap.String("dir", wc.Dir),
											zap.Error(err))
									}
								}
							}
						}
					}

					// Fire hook notifications for matching files (best effort).
					var hookChanges []filter.FileChange
					for _, cmd := range info.Commands {
						if err := walkCommitFiles(st, cmd, func(file *object.File) error {
							contents, _ := file.Contents()
							hookChanges = append(hookChanges, filter.FileChange{
								Repo:    req.Repo.String(),
								File:    file.Name,
								Ref:     cmd.Name.String(),
								Handle:  req.Handle,
								Content: contents,
							})
							return nil
						}); err != nil {
							b.logger.Error("hook walk failed", zap.Error(err))
						}
					}
					filter.Notify(ctx, b.logger, req.HookRules, hookChanges)
					return nil
				},
			},
		})
	if err != nil {
		return err
	}
	if adminSyncErr != nil {
		return adminSyncErr
	}
	if deleteRepo {
		if err := repo.RemoveBare(req.Root, req.Dir); err != nil {
			return err
		}
	}
	return nil
}

// checkFilters collects all proposed file changes and posts them in a single
// batch per matching filter endpoint. Any non-200 response aborts the push
// before refs move.
func checkFilters(ctx context.Context, logger *zap.Logger, st storage.Storer, rules []config.Rule, repo, handle string, commands []*packp.Command) error {
	if len(rules) == 0 {
		return nil
	}
	var changes []filter.FileChange
	for _, cmd := range commands {
		if err := walkCommitFiles(st, cmd, func(file *object.File) error {
			contents, err := file.Contents()
			if err != nil {
				return err
			}
			change := filter.FileChange{
				Repo:    repo,
				File:    file.Name,
				Ref:     cmd.Name.String(),
				Handle:  handle,
				Content: contents,
			}
			changes = append(changes, change)
			return nil
		}); err != nil {
			return err
		}
	}
	return filter.Check(ctx, logger, rules, changes)
}

// walkCommitFiles calls fn for each file in the commit referenced by cmd.
// Delete commands and non-branch refs are skipped.
func walkCommitFiles(st storage.Storer, cmd *packp.Command, fn func(*object.File) error) error {
	if cmd.Action() == packp.Delete {
		return nil
	}
	if !strings.HasPrefix(string(cmd.Name), "refs/heads/") {
		return nil
	}
	commit, err := object.GetCommit(st, cmd.New)
	if err != nil {
		return err
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	return tree.Files().ForEach(fn)
}

func affectedBranches(commands []*packp.Command) []string {
	branches := make([]string, 0, len(commands))
	for _, cmd := range commands {
		if !strings.HasPrefix(string(cmd.Name), "refs/heads/") {
			continue
		}
		branch := cmd.Name.Short()
		if cmd.Action() == packp.Delete {
			branch = ":" + branch
		}
		branches = append(branches, branch)
	}
	sort.Strings(branches)
	return branches
}

const confirmDeleteOption = "confirm-delete"

func checkDeletion(req Request, info *transport.PreReceiveInfo) (bool, error) {
	head, err := info.Storer.Reference(plumbing.HEAD)
	if err != nil || head.Type() != plumbing.SymbolicReference {
		return false, nil
	}
	target := head.Target()

	deletesHead := false
	for _, cmd := range info.Commands {
		if cmd.Action() == packp.Delete && cmd.Name == target {
			deletesHead = true
			break
		}
	}
	if !deletesHead {
		return false, nil
	}

	if req.Role != access.RoleOwner {
		return false, fmt.Errorf("only the owner may delete repository %s", req.Repo.String())
	}
	if !repo.IsBare(req.Dir) {
		return false, fmt.Errorf("refusing to delete %s: not a bare repository", req.Repo.String())
	}
	for _, opt := range info.PushOptions {
		if opt == confirmDeleteOption {
			return true, nil
		}
	}
	return false, fmt.Errorf("deleting %s deletes repository %s; retry with: git push -o %s <remote> :%s",
		target, req.Repo.String(), confirmDeleteOption, target)
}

func validateAdminPush(req Request, files map[string][]byte) error {
	snap, err := access.ParseFiles(files)
	if err != nil {
		return err
	}
	if !snap.IsAdmin(req.Handle) {
		return fmt.Errorf("config repository: pushed admins file removes %s", req.Handle)
	}
	return nil
}

func proposedAdminFiles(st storage.Storer, commands []*packp.Command) (map[string][]byte, error) {
	head, err := st.Reference(plumbing.HEAD)
	if err != nil {
		return nil, err
	}
	target := plumbing.NewBranchReferenceName("main")
	if head.Type() == plumbing.SymbolicReference {
		target = head.Target()
	} else {
		target = head.Name()
	}

	var hash plumbing.Hash
	found := false
	for _, cmd := range commands {
		if cmd.Name != target {
			continue
		}
		if cmd.Action() == packp.Delete {
			return nil, fmt.Errorf("config repository: refusing to delete %s", target)
		}
		hash = cmd.New
		found = true
		break
	}
	if !found {
		return nil, fmt.Errorf("config repository: push must update %s", target)
	}

	commit, err := object.GetCommit(st, hash)
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}

	files := make(map[string][]byte)
	err = tree.Files().ForEach(func(file *object.File) error {
		if strings.Contains(file.Name, "/") {
			return fmt.Errorf("config repository: nested path %q is not allowed", file.Name)
		}
		if !file.Mode.IsFile() {
			return fmt.Errorf("config repository: %q is not a regular file", file.Name)
		}
		contents, err := file.Contents()
		if err != nil {
			return err
		}
		files[file.Name] = []byte(contents)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func (b *GoGit) repoLock(dir string) *sync.RWMutex {
	lock, _ := b.locks.LoadOrStore(dir, new(sync.RWMutex))
	return lock.(*sync.RWMutex)
}

func openStore(dir string, fsys billy.Filesystem) (storage.Storer, error) {
	if fsys != nil {
		return filesystem.NewStorage(fsys, cache.NewObjectLRUDefault()), nil
	}
	if !repo.Exists(dir) {
		return nil, fmt.Errorf("repository not found")
	}
	return filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault()), nil
}

// repoFSFor returns the billy filesystem for the request's repository directory.
// If RepoFS is set (custom filesystem), it returns a chrooted view; otherwise nil
// (caller should use osfs via openStore without fsys).
func repoFSFor(req Request) billy.Filesystem {
	if req.RepoFS == nil {
		return nil
	}
	rel, err := filepath.Rel(req.Root, req.Dir)
	if err != nil {
		return nil
	}
	fs, err := req.RepoFS.Chroot(rel)
	if err != nil {
		return nil
	}
	return fs
}

func checkPushPolicy(req Request, info *transport.PreReceiveInfo) error {
	if req.Role != access.RoleCoder {
		return nil
	}
	prefix := "refs/heads/" + access.HandleName(req.Handle) + "-"
	for _, cmd := range info.Commands {
		if !strings.HasPrefix(cmd.Name.String(), prefix) {
			return fmt.Errorf("coder may only push refs starting with %s", prefix)
		}
	}
	return nil
}

// SyncWorktreeFromRequest updates a worktree from its config after a push.
// If the branch doesn't exist yet in the bare repo, it is created from main.
func SyncWorktreeFromRequest(repoRoot string, wc WorktreeConfig, branch string) error {
	barerepo := filepath.Join(repoRoot, wc.RepoPath)

	if !repo.Exists(barerepo) {
		return nil // Repo doesn't exist yet
	}

	dotGit := osfs.New(filepath.Join(barerepo, ".git"), osfs.WithBoundOS())
	dotGitStorage := filesystem.NewStorage(dotGit, cache.NewObjectLRUDefault())

	r, err := git.Open(dotGitStorage, osfs.New(barerepo))
	if err != nil {
		return err
	}

	refName := plumbing.NewBranchReferenceName(branch)
	ref, err := r.Reference(refName, true)
	if err != nil {
		return nil // Branch doesn't exist
	}

	// Check if worktree metadata already exists
	wtName := worktreeName(branch)
	wtMetaDir := filepath.Join(barerepo, ".git", "worktrees", wtName)

	wtManager, err := xworktree.New(dotGitStorage)
	if err != nil {
		return err
	}

	if _, err := os.Stat(wtMetaDir); os.IsNotExist(err) {
		// Worktree doesn't exist yet - create it
		if err := os.MkdirAll(wc.Dir, 0o755); err != nil {
			return err
		}
		wtFs := osfs.New(wc.Dir)
		if err := wtManager.Add(wtFs, wtName, xworktree.WithCommit(ref.Hash()), xworktree.WithDetachedHead()); err != nil {
			return err
		}
		return nil
	}

	// Worktree exists - hard reset to new commit
	r2, err := git.PlainOpen(wc.Dir)
	if err != nil {
		return err
	}
	wt2, err := r2.Worktree()
	if err != nil {
		return err
	}
	return wt2.Reset(&git.ResetOptions{
		Commit: ref.Hash(),
		Mode:   git.HardReset,
	})
}

// worktreeName sanitizes a branch name for use as a go-git worktree name.
// go-git validates worktree names with ^[a-zA-Z0-9\-]+$.
func worktreeName(branch string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		return '-'
	}, branch)
}
