package githost

import (
	"errors"
	"fmt"
	"text/template"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp/templates"
	"github.com/frinknet/caddy-githost/pkg/backend"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
)

func init() {
	caddy.RegisterModule(TemplateFuncs{})
}

// TemplateFuncs provides git template functions for use with Caddy's templates
// handler. It implements caddyhttp.CustomFunctions so it can be loaded as a
// templates extension.
//
// Functions:
//   - gitcommit "message" - commits changes in the worktree
//   - gitmerge <branch>   - merges a branch into the current branch
//   - gitchange <branch>  - switches to a different branch
//
// Each function requires an active worktree config on the current HTTPHandler.
type TemplateFuncs struct {
	app *GitHost
}

// CaddyModule returns the Caddy module information.
func (TemplateFuncs) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.templates.extensions.raw.githost-template-funcs",
		New: func() caddy.Module { return new(TemplateFuncs) },
	}
}

// Provision resolves the githost app.
func (t *TemplateFuncs) Provision(ctx caddy.Context) error {
	app, err := ctx.AppIfConfigured("githost")
	if err != nil {
		return err
	}
	g, ok := app.(*GitHost)
	if !ok {
		return errors.New("githost-template-funcs: app module has an unexpected type")
	}
	t.app = g
	return nil
}

// CustomTemplateFunctions returns the git template functions.
func (t *TemplateFuncs) CustomTemplateFunctions() template.FuncMap {
	return template.FuncMap{
		"gitcommit": t.gitCommit,
		"gitmerge":  t.gitMerge,
		"gitchange": t.gitChange,
	}
}

// gitCommit stages all changes and commits them with the given message.
func (t *TemplateFuncs) gitCommit(message string) error {
	wt := t.app.findWorktree()
	if wt == nil {
		return errors.New("githost: no worktree configured")
	}

	r, err := git.PlainOpen(wt.Dir)
	if err != nil {
		return fmt.Errorf("open worktree repo: %w", err)
	}

	wtTree, err := r.Worktree()
	if err != nil {
		return fmt.Errorf("get worktree: %w", err)
	}

	// Stage all changes
	status, err := wtTree.Status()
	if err != nil {
		return fmt.Errorf("git status: %w", err)
	}
	for file := range status {
		if _, err := wtTree.Add(file); err != nil {
			return fmt.Errorf("git add %s: %w", file, err)
		}
	}

	// Commit
	sig := &object.Signature{
		Name:  "caddy-githost",
		Email: "caddy-githost@localhost",
		When:  time.Now(),
	}
	if _, err := wtTree.Commit(message, &git.CommitOptions{
		Author:    sig,
		Committer: sig,
	}); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	return nil
}

// gitMerge merges the given branch into the current branch by doing a
// hard reset to that branch (fast-forward style).
func (t *TemplateFuncs) gitMerge(branch string) error {
	wt := t.app.findWorktree()
	if wt == nil {
		return errors.New("githost: no worktree configured")
	}

	r, err := git.PlainOpen(wt.Dir)
	if err != nil {
		return fmt.Errorf("open worktree repo: %w", err)
	}

	ref, err := r.Reference(plumbing.NewBranchReferenceName(branch), true)
	if err != nil {
		return fmt.Errorf("branch %s not found: %w", branch, err)
	}

	wtTree, err := r.Worktree()
	if err != nil {
		return fmt.Errorf("get worktree: %w", err)
	}

	if err := wtTree.Reset(&git.ResetOptions{
		Commit: ref.Hash(),
		Mode:   git.HardReset,
	}); err != nil {
		return fmt.Errorf("git reset --hard %s: %w", branch, err)
	}
	return nil
}

// gitChange switches the worktree to the given branch.
func (t *TemplateFuncs) gitChange(branch string) error {
	wt := t.app.findWorktree()
	if wt == nil {
		return errors.New("githost: no worktree configured")
	}

	r, err := git.PlainOpen(wt.Dir)
	if err != nil {
		return fmt.Errorf("open worktree repo: %w", err)
	}

	wtTree, err := r.Worktree()
	if err != nil {
		return fmt.Errorf("get worktree: %w", err)
	}

	if err := wtTree.Checkout(&git.CheckoutOptions{
		Branch: plumbing.NewBranchReferenceName(branch),
		Create: false,
	}); err != nil {
		return fmt.Errorf("git checkout %s: %w", branch, err)
	}
	return nil
}

// findWorktree returns the first registered worktree config.
func (g *GitHost) findWorktree() *backend.WorktreeConfig {
	if len(g.worktrees) == 0 {
		return nil
	}
	return &g.worktrees[0]
}

// Compile-time interface checks.
var (
	_ caddy.Module              = (*TemplateFuncs)(nil)
	_ caddy.Provisioner         = (*TemplateFuncs)(nil)
	_ templates.CustomFunctions = (*TemplateFuncs)(nil)
)
