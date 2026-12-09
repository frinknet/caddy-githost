# caddy-githost design

This is the target design for an SSH Git server packaged as a Caddy v2 app. It
describes the implemented design and the remaining aspirational pieces. The
current status lives in `README.md`; known gaps live in `BACKLOG.md`.

## Status

Implemented:

- One Caddy app module, `githost`, configured by a global Caddyfile option.
- SSH listener with public-key authentication against a users file.
- Per-org ACLs and role policy: owner, coder, guest, block.
- Clone, fetch, push, repository creation on owner push, and confirmed
  repository deletion.
- Repository listing over SSH with `githost-list` and a best-effort
  `git ls-remote` hint on stderr.
- A config repository, `server-access.git` by default, whose main branch is
  checked out as a worktree in `config` and reloaded in process. Its
  `users`, `admins`, and `<org>.access` files are plain text files.
- A read-only smart HTTP handler (`http.handlers.githost`) for clone and
  fetch, sharing the app's users file, admins file, and org ACLs.
- Upstream org mirroring via SSH (`mirror` global subdirective): missing repos
  are fetched on demand and cached under `root`; re-fetched on a poll
  interval. Mirrors are read-only.

## Goals and boundaries

Reuse:

- `crypto/ed25519` and `crypto/rand` for the SSH host key.
- Caddy `ctx.Storage()` (`certmagic.Storage`) for the fallback host key.
- A single in-process `Backend` used by the SSH transport.
- `golang.org/x/crypto/ssh` for key parsing, signatures, and transport types.
- `github.com/gliderlabs/ssh` for the TCP server and session handling.
- `github.com/go-git/go-git/v6` for the Git wire protocol, so the image needs
  no external `git` binary.

Out of scope:

- HTTP push. The HTTP handler serves read-only smart HTTP only.
- Interactive shells, PTYs, port forwarding, agent forwarding, SFTP.
- `/etc/ssh`, an OS `sshd`, or per-user OS accounts.
- Fake refs as a repository listing.

## Module and configuration

Module IDs: `githost` for the app (`caddy.Module`, `caddy.App`,
`caddy.Provisioner`) and `http.handlers.githost` for the read-only HTTP
handler (`caddy.Module`, `caddy.Provisioner`, `caddyhttp.MiddlewareHandler`,
`caddyfile.Unmarshaler`).

Caddyfile global option:

```caddyfile
{
	githost {
		listen :22
		root /var/lib/githost/repos
		config /var/caddy/config
		access server-access.git
		secret "correct horse battery staple"
	}
}
```

Fields:

| Field | JSON key | Default | Rules |
| --- | --- | --- | --- |
| Listen address | `listen` | `:22` | `host:port`; binds the given interface, not only wildcard |
| Repository root | `root` | `/var/lib/githost/repos` | absolute path, created on provision |
| Config directory | `config` | `/var/caddy/config` | absolute path, created on provision |
| Config repository | `access` | `server-access.git` | one path component ending in `.git`, under `root` |
| Host key secret | `secret` | empty | optional; derives the host key instead of storing it |

Unknown subdirectives and extra arguments are rejected. There is no user list
in Caddy config; identity and authorization live in files.

The HTTP handler is a site directive named `githost` that takes no arguments.
It is registered after `basic_auth` so an authenticator can populate
`http.auth.user.id`. The handler reads that handle, normalizes it to
`@<handle>`, and serves read-only smart HTTP against the app's access store.

Defaults are applied before validation. `Provision` creates `root` and
`config`, opens the access store, resolves the host key, and builds the
transport and backend.

## Access model

### Users

`<config_dir>/users`, one line per user:

```text
<key-type> <base64-key> @<handle> <email>
```

Blank lines and `#` comments are ignored. Handles match
`[A-Za-z0-9][A-Za-z0-9._-]*` and carry a leading `@`. Duplicate handles and
duplicate keys are load errors. A presented key authenticates as its handle. A
missing users file authenticates nobody.

### Admins

`<config_dir>/admins`, one `@handle` per line, comments allowed:

```text
@alice  # primary admin
```

Every listed handle must exist in `users`; unknown handles and duplicates are
load errors. A missing or empty file means nobody may push or clone the config
repository. The pushing handle must remain in the pushed `admins` file, so an
admin cannot lock itself out.

### Org ACLs

`<config_dir>/<org>.access`, one line per handle:

```text
@<handle> <role> [# comment]
```

| Role | Read | Push | Notes |
| --- | --- | --- | --- |
| `owner` | yes | any ref | may create missing repos in the org |
| `coder` | yes | `refs/heads/<handle>-*` only | checked before ref updates |
| `guest` | yes | no | |
| `block` | no | no | explicit denial |

Unknown handles, unknown roles, and duplicate entries are load errors. A
missing or empty ACL file denies every repository in its org.

### Loading

The access store reads `users`, `admins`, and `*.access` from `config`,
parses them into an immutable snapshot, and swaps the snapshot atomically.
Loading fails closed. Snapshots are refreshed on `caddy reload` and after a
successful push to the config repository.

## Repositories

A repository path is exactly `<org>/<name>.git`. A missing `.git` suffix is
added; quotes and a leading slash are stripped. Reject deeper nesting, `..`,
invalid characters, reserved names (`users`, `server-access`, `*.access`), and
paths escaping `root`.

Repositories are bare directories under `root`. An `owner` pushing to a
missing repository creates it with `HEAD` at `refs/heads/main`. Other roles
cannot create repositories.

### Listing

`githost-list`, or a session that requests no command and no PTY, prints one
line per repository the handle may read:

```text
acme/app.git  owner
acme/tools.git  guest
```

The second column is the role in that org. Repos are sorted by path. Orgs the
handle cannot read, including `block`, contribute nothing. The command exits
`0` even when the listing is empty.

Before `git-upload-pack` starts, the same lines are written to the session's
stderr. The SSH client inherits that stream, so `git clone` and `git fetch`
print the readable repositories among their remote output without changing
stdout, the ref advertisement, or the exit code. Writing to stderr is best
effort: a client that disconnects first sees nothing, and the write error is
ignored. No fake refs are ever advertised.

### Deletion

An owner deletes a repository by deleting its default branch, resolved from
`HEAD`:

```sh
git push origin :refs/heads/main
```

The first push is refused and names the retry, because the deletion would
destroy every other ref with it. Confirm with the `confirm-delete` push option:

```sh
git push -o confirm-delete origin :refs/heads/main
```

Only an owner may delete. Deletion is refused for reserved names and paths that
are not bare repositories. After the ref update, the directory moves into
`<repo_root>/.trash/` and is removed, so a push either leaves the repository
untouched or removes it completely. A later owner push recreates it empty.

## Config repository

`<repo_root>/<config_repo>` is a top-level bare repository with a special
session route. Only handles listed in the current `admins` snapshot may read or
push it. A missing repository is created on the first admin push.

The main branch is the config tree. Every root entry must be `users`,
`admins`, or `<org>.access`; nested paths, non-regular files, unknown names,
and deletion of the default branch are rejected. The push must update the
default branch. The tree is parsed and validated before any ref moves.

Validation rejects a tree whose ACL references an unknown handle, whose
`admins` names an unknown handle, or whose `admins` no longer contains the
pushing handle. A rejected push leaves the installed files and the live
snapshot unchanged.

On success, the pushed tree is checked out into the worktree at `config`,
any stale access file is removed, and the store swaps in the new snapshot. No
`caddy reload` is needed. The config repository is not an org repository and
never appears in listings.

## SSH transport

Authentication:

- Match the presented public key against the users snapshot. `KeysEqual` is
  the comparison; the SSH username is not identity.
- Store the authenticated handle in the session context.
- Deny sessions with no authenticated handle.

Allowed commands:

- `git-upload-pack '<repo>'`
- `git-receive-pack '<repo>'`
- `githost-list`
- no command and no PTY (same listing)

Everything else, including shells, `git-upload-archive`, extra arguments,
PTYs, and forwarding, is rejected with a message on stderr and exit `1`.
Errors are written to stderr before exiting `1`; success exits `0`.

Path safety rejects empty paths, traversal segments, backslashes, deeper
nesting, and paths escaping `root`.

## HTTP transport

The `http.handlers.githost` handler serves read-only smart HTTP.

Authentication:

- Read the authenticated handle from `http.auth.user.id`, set by `basic_auth`
  or another authenticator. The handler normalizes it to `@<handle>`.
- A request with no handle gets `401` with a `WWW-Authenticate: Basic`
  challenge.
- Resolve the handle against the same users snapshot as SSH. Unknown handles
  are denied.

Paths and services:

- `GET <repo>/info/refs?service=git-upload-pack` serves the ref advertisement.
  Any other `service` value, including `git-receive-pack`, is refused with
  `403`.
- `POST <repo>/git-upload-pack` serves the upload-pack RPC.
- `<repo>/git-receive-pack` and `info/refs?service=git-receive-pack` are
  refused with `403`; push is unavailable over HTTP.
- Unsupported methods return `405`, unknown paths `404`, and unknown or
  unreadable repositories follow the same role rules as SSH.

Repository access uses the same `Snapshot` and role checks as SSH. The config
repository is readable over HTTP only by admins. A request handle that cannot
read the repository gets `403`.

## Host key

The server presents one Ed25519 host key.

- With `secret`, the key is derived with scrypt (fixed salt
  `caddy-githost/ssh-host-key/v1`, `N=32768`, `r=8`, `p=1`) and
  `ed25519.NewKeyFromSeed`. Nothing is written to storage, and the same secret
  yields the same key across restarts.
- Without `secret`, the key is loaded from or generated into Caddy storage at
  `githost/ssh_host_ed25519` and reused across restarts and reloads.

The secret is as sensitive as a private key. It must not be blank when set.

## Lifecycle

1. `Provision`: apply defaults, validate, create `root` and `config`,
   sync the config worktree, open the access store, resolve the host key,
   construct the backend and server.
2. `Start`: bind `net.Listen("tcp", listen_addr)` synchronously so bind and
   permission errors surface immediately, then serve in a tracked goroutine.
3. `Stop`: close the SSH server and listener, then wait for session goroutines.

Reloading Caddy provisions a new instance and stops the old one; the host key
persists through storage or the configured secret.

## Mirroring

`mirror` configures an upstream git org to mirror. Caddyfile form:

```caddyfile
githost {
    mirror <url> {
        keyfile   <path>
        repos     <glob>...
        every     <duration>
        retain    <duration>
        readonly
    }
}
```

- `url` — upstream SSH org URL, e.g. `git@github.com:acme`. The org
  component is stripped and each requested repo path `<org>/<name>.git` is
  appended to form the upstream URL.
- `keyfile` — path to a PEM private key file for SSH authentication to the
  upstream. Required.
- `repos` — glob patterns matched against repo paths. `*` matches any
  characters including `/`. Empty matches everything.
- `every` — poll interval for re-fetching cached repos. Defaults to `5m`.
- `retain` — optional Go duration. If set, cached repos whose fetches fail
  continuously for longer than this are purged from `root`. A successful
  fetch resets the clock. Disabled by default.
- `readonly` — present rejects local pushes to mirrored repos. Absent (default) allows local pushes.

When a client requests `<org>/<name>.git` that doesn't exist under `root`
but matches a mirror's `repos` glob, the repo is bare-cloned from upstream and
cached locally. Subsequent requests serve from the cache. On each poll
interval, every cached repo matching the mirror is `git fetch`ed from upstream.
Mirrors are read-only: `git-receive-pack` to a mirrored repo is refused.

Host key verification for the upstream is permissive (any host key accepted).
Pinning via `known_hosts` is a future configuration option.

## Backend

`Backend` is an in-process interface:

```go
type Backend interface {
	UploadPack(ctx context.Context, req Request, stdin io.Reader, stdout, stderr io.Writer) error
	ReceivePack(ctx context.Context, req Request, stdin io.Reader, stdout, stderr io.Writer) error
	UploadPackInfoRefs(ctx context.Context, req Request, stdout io.Writer) error
	UploadPackHTTP(ctx context.Context, req Request, stdin io.Reader, stdout io.Writer) error
}
```

`Request` carries the parsed repository, root, directory, handle, role, Git
protocol version, and, for the config repository, the access store and admin
flag.

The go-git implementation:

- Opens only bare repositories that already exist.
- Takes a per-directory read lock for upload-pack and a write lock for
  receive-pack, so deletion and pushes do not overlap active sessions.
- Enforces coder ref prefixes and owner-only deletion in pre-receive hooks.
- Validates config repository pushes through the same hooks and syncs the
  pushed tree into the `config` worktree.

## Package layout

| Package | Responsibility |
| --- | --- |
| root `githost.go` | package clause and blank imports of `pkg/config` and `pkg/githost` |
| `pkg/config` | `Config`, defaults, validation, global Caddyfile option |
| `pkg/githost` | app module, provisioning, listener lifecycle, read-only HTTP handler |
| `pkg/access` | users, admins, ACL parsing, snapshots, authentication, roles |
| `pkg/repo` | path parsing, safety checks, bare repository creation and removal, listing |
| `pkg/backend` | `Backend` interface, go-git adapter, locking, push policy, config tree |
| `pkg/transport` | SSH server, host key, authentication, command dispatch, listing |
## Antipatterns

- Trusting the SSH username or `s.User()` as identity. Map verified keys to
  handles from the users file.
- Rejecting only literal `..` without checking the joined path still stays
  under `root`.
- Treating `githost-list` or a no-command session as a shell.
- Emitting fake refs to advertise repositories.
- Storing or logging the `secret`.
- Writing errors only to logs. Always write a readable message to stderr
  before an interactive failure, and exit non-zero.
- Leaving the listener or server goroutines running on reload.
- Publishing the container's `:22` onto a host port already used by `sshd`.
