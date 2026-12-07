package githost

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/frinknet/caddy-githost/pkg/access"
	"github.com/frinknet/caddy-githost/pkg/backend"
	"github.com/frinknet/caddy-githost/pkg/config"
	"github.com/frinknet/caddy-githost/pkg/repo"
)

func init() {
	caddy.RegisterModule(HTTPHandler{})
	httpcaddyfile.RegisterHandlerDirective("githost", parseHTTPHandler)
	httpcaddyfile.RegisterDirectiveOrder("githost", httpcaddyfile.After, "basic_auth")
}

// HTTPHandler serves read-only Git smart HTTP for repositories managed by the
// githost app.
//
// No block = serve all readable repos (backward compatible):
//
//	githost
//
// Block with worktree tracking = sync files from SSH pushes, pass through
// HTTP requests that don't match the tracked repo:
//
//	githost {
//	    origin acme/site.git
//	    branch main
//	    worktree dir /srv/www/site
//	}
//
// Block with serve = serve only allowlisted repos over HTTP:
//
//	githost {
//	    serve acme/*
//	    serve public/*
//	}
//
// Block with both = track worktree and serve allowlisted repos.
type HTTPHandler struct {
	app      *GitHost
	worktree *backend.WorktreeConfig
	serve    []string
	hasBlock bool
}

// CaddyModule returns the Caddy module information.
func (HTTPHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.githost",
		New: func() caddy.Module { return new(HTTPHandler) },
	}
}

// Provision resolves the githost app that owns the access store and backend.
func (h *HTTPHandler) Provision(ctx caddy.Context) error {
	app, err := ctx.AppIfConfigured("githost")
	if err != nil {
		return err
	}
	g, ok := app.(*GitHost)
	if !ok {
		return errors.New("githost: app module has an unexpected type")
	}
	h.app = g
	if h.worktree != nil {
		// Resolve the worktree directory's filesystem from Caddy's registry.
		fsName, dirPath := config.ParseFSPath(h.worktree.Dir)
		var fsys billy.Filesystem
		if fsName == "" {
			// Default OS filesystem: use osfs directly for read-write access.
			fsys = osfs.New(dirPath)
		} else {
			var ok bool
			var ifs fs.FS
			ifs, ok = ctx.FileSystems().Get(fsName)
			if !ok {
				return fmt.Errorf("githost: filesystem %q not found", fsName)
			}
			fsys = backend.NewIOFSAdapter(ifs)
		}
		h.worktree.FS = fsys
		h.worktree.Dir = dirPath
		if err := g.RegisterWorktree(*h.worktree); err != nil {
			return err
		}
	}
	return nil
}

// UnmarshalCaddyfile parses the githost directive.
// No arguments = read-only HTTP Git for all repos.
// With block = worktree tracking and/or serve allowlist.
func (h *HTTPHandler) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next()
	if !d.NextBlock(0) {
		// No block - serve all readable repos (backward compatible)
		return nil
	}

	h.hasBlock = true
	h.worktree = &backend.WorktreeConfig{}

	for d.NextBlock(0) {
		switch d.Val() {
		case "origin":
			var origin string
			if !d.Args(&origin) {
				return d.ArgErr()
			}
			// origin is the internal repo path, e.g. "org/repo.git"
			h.worktree.RepoPath = origin
		case "branch":
			if !d.Args(&h.worktree.Branch) {
				return d.ArgErr()
			}
		case "worktree":
			var dir string
			if !d.Args(&dir) {
				return d.ArgErr()
			}
			h.worktree.Dir = dir
		case "serve":
			var repo string
			if !d.Args(&repo) {
				return d.ArgErr()
			}
			h.serve = append(h.serve, repo)
		default:
			return d.Errf("unrecognized githost directive %q", d.Val())
		}
	}
	return nil
}

// ServeHTTP serves Git smart HTTP. It accepts only the read-only upload-pack
// service; receive-pack and push are refused. Paths that don't match a
// served repo are passed to the next handler.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if h.app == nil {
		return caddyhttp.Error(http.StatusInternalServerError, errors.New("githost: app is not provisioned"))
	}

	repoPath, action, ok := splitHTTPPath(r.URL.Path)
	if !ok {
		return next.ServeHTTP(w, r)
	}

	// When a block is present, enforce an allowlist. Pass through repos
	// that aren't explicitly served or tracked.
	if h.hasBlock && !h.isServable(repoPath) {
		return next.ServeHTTP(w, r)
	}

	handle := requestHandle(r)
	if handle == "" && !h.isAnonymousAllowed(repoPath) {
		w.Header().Set("WWW-Authenticate", `Basic realm="githost"`)
		return caddyhttp.Error(http.StatusUnauthorized, errors.New("githost: authentication required"))
	}

	if action == "receive-pack" {
		return caddyhttp.Error(http.StatusForbidden, errors.New("githost: push is not available over HTTP"))
	}

	req, err := h.requestFor(r, handle, repoPath)
	if err != nil {
		return err
	}

	tw := &trackingWriter{ResponseWriter: w}
	switch action {
	case "info-refs":
		if r.Method != http.MethodGet {
			return caddyhttp.Error(http.StatusMethodNotAllowed, errors.New("githost: info/refs requires GET"))
		}
		if service := r.URL.Query().Get("service"); service != "git-upload-pack" {
			return caddyhttp.Error(http.StatusForbidden, errors.New("githost: only the upload-pack service is available"))
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		if err := h.app.backend.UploadPackInfoRefs(r.Context(), req, tw); err != nil {
			if tw.wrote {
				return nil
			}
			return caddyhttp.Error(http.StatusInternalServerError, err)
		}
		return nil

	case "upload-pack":
		if r.Method != http.MethodPost {
			return caddyhttp.Error(http.StatusMethodNotAllowed, errors.New("githost: upload-pack requires POST"))
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		w.Header().Set("Cache-Control", "no-cache")
		if err := h.app.backend.UploadPackHTTP(r.Context(), req, r.Body, tw); err != nil {
			if tw.wrote {
				return nil
			}
			return caddyhttp.Error(http.StatusInternalServerError, err)
		}
		return nil

	default:
		return caddyhttp.Error(http.StatusNotFound, errors.New("githost: not found"))
	}
}

// isServable reports whether the given repo path is served by this handler.
// When no block is present (serveAll mode), every readable repo is servable.
// When a block is present, only repos matching a `serve` glob or the tracked
// worktree repo are servable.
func (h *HTTPHandler) isServable(repoPath string) bool {
	if !h.hasBlock {
		return true
	}
	if h.worktree != nil && h.worktree.RepoPath == repoPath {
		return true
	}
	for _, pattern := range h.serve {
		if matched, _ := filepath.Match(pattern, repoPath); matched {
			return true
		}
	}
	return false
}

// isAnonymousAllowed reports whether anonymous requests (no authenticated
// handle) may read the given repo. This is true when the repo's org grants
// @public read access in its ACL file.
func (h *HTTPHandler) isAnonymousAllowed(repoPath string) bool {
	rp, err := repo.Parse(repoPath)
	if err != nil {
		return false
	}
	snap := h.app.store.Snapshot()
	if snap == nil {
		return false
	}
	return snap.IsPublic(rp.Org)
}

func (h *HTTPHandler) requestFor(r *http.Request, handle, repoPath string) (backend.Request, error) {
	req := backend.Request{
		Handle:      handle,
		GitProtocol: r.Header.Get("Git-Protocol"),
	}

	snap := h.app.store.Snapshot()
	if snap == nil {
		return req, caddyhttp.Error(http.StatusForbidden, errors.New("githost: access store is not configured"))
	}

	// Authenticated handle required for non-anonymous access
	if handle != "" {
		if !snap.HasHandle(handle) {
			return req, caddyhttp.Error(http.StatusForbidden, errors.New("githost: unknown handle"))
		}
	}

	if repoPath == h.app.ConfigRepo || repoPath == strings.TrimSuffix(h.app.ConfigRepo, ".git") {
		if handle == "" || !snap.IsAdmin(handle) {
			return req, caddyhttp.Error(http.StatusForbidden, errors.New("githost: config repository requires admin"))
		}
		req.Root = h.app.RepoRoot.Path
		req.Dir = filepath.Join(h.app.RepoRoot.Path, h.app.ConfigRepo)
		req.Admin = true
		req.Access = h.app.store
		if !repo.Exists(req.Dir) {
			return req, caddyhttp.Error(http.StatusNotFound, errors.New("githost: repository not found"))
		}
		return req, nil
	}

	rp, err := repo.Parse(repoPath)
	if err != nil {
		return req, caddyhttp.Error(http.StatusNotFound, errors.New("githost: repository not found"))
	}

	// Anonymous access: require @public in the org ACL
	if handle == "" {
		if !snap.IsPublic(rp.Org) {
			return req, caddyhttp.Error(http.StatusForbidden, errors.New("githost: repository is not publicly readable"))
		}
		req.Role = accessRoleGuest
	} else {
		role := snap.Role(rp.Org, handle)
		if !role.CanRead() {
			return req, caddyhttp.Error(http.StatusForbidden, errors.New("githost: access denied"))
		}
		req.Role = role
	}

	dir, err := rp.Dir(h.app.RepoRoot.Path)
	if err != nil {
		return req, caddyhttp.Error(http.StatusNotFound, errors.New("githost: repository not found"))
	}
	req.Repo = rp
	req.Root = h.app.RepoRoot.Path
	req.Dir = dir
	if !repo.Exists(req.Dir) {
		return req, caddyhttp.Error(http.StatusNotFound, errors.New("githost: repository not found"))
	}
	return req, nil
}

type trackingWriter struct {
	http.ResponseWriter
	wrote bool
}

func (t *trackingWriter) WriteHeader(code int) {
	t.wrote = true
	t.ResponseWriter.WriteHeader(code)
}

func (t *trackingWriter) Write(p []byte) (int, error) {
	t.wrote = true
	return t.ResponseWriter.Write(p)
}

func requestHandle(r *http.Request) string {
	repl, ok := r.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer)
	if !ok {
		return ""
	}
	handle, _ := repl.GetString("http.auth.user.id")
	if handle == "" {
		return ""
	}
	if !strings.HasPrefix(handle, "@") {
		handle = "@" + handle
	}
	return handle
}

func splitHTTPPath(path string) (repoPath, action string, ok bool) {
	path = strings.TrimPrefix(path, "/")
	switch {
	case strings.HasSuffix(path, "/info/refs"):
		return strings.TrimSuffix(path, "/info/refs"), "info-refs", true
	case strings.HasSuffix(path, "/git-upload-pack"):
		return strings.TrimSuffix(path, "/git-upload-pack"), "upload-pack", true
	case strings.HasSuffix(path, "/git-receive-pack"):
		return strings.TrimSuffix(path, "/git-receive-pack"), "receive-pack", true
	default:
		return "", "", false
	}
}

func parseHTTPHandler(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var handler HTTPHandler
	if err := handler.UnmarshalCaddyfile(h.Dispenser); err != nil {
		return nil, err
	}
	return &handler, nil
}

var (
	_ caddy.Module                = (*HTTPHandler)(nil)
	_ caddy.Provisioner           = (*HTTPHandler)(nil)
	_ caddyhttp.MiddlewareHandler = (*HTTPHandler)(nil)
	_ caddyfile.Unmarshaler       = (*HTTPHandler)(nil)
)

// accessRoleGuest is the role assigned to anonymous readers of public repos.
var accessRoleGuest = access.RoleGuest
