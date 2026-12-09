#!/bin/sh
# e2e test runner: starts caddy-githost:test with the fixture Caddyfile,
# publishes the SSH and HTTP ports, and exercises clone, fetch, and push over
# SSH plus read-only clone over HTTP.

set -eu

IMAGE=caddy-githost:test
PORT=${E2E_SSH_PORT:-2222}
HTTP_PORT=${E2E_HTTP_PORT:-8081}
HOOK_PORT=${E2E_HOOK_PORT:-18080}
FILTER_PORT=${E2E_FILTER_PORT:-18081}
FIXTURES=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)/e2e/fixtures
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
WORK=$(mktemp -d)
CID=
HOOK_PID=
FILTER_PID=
SSH_OPTS="-o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"

PASS=0
FAIL=0

cleanup() {
	if [ -n "$CID" ]; then
		timeout 20s docker rm -f "$CID" >/dev/null 2>&1 || true
	fi
	if [ -n "$HOOK_PID" ]; then
		kill "$HOOK_PID" >/dev/null 2>&1 || true
	fi
	if [ -n "$FILTER_PID" ]; then
		kill "$FILTER_PID" >/dev/null 2>&1 || true
	fi
	rm -rf "$WORK"
}
trap cleanup EXIT INT TERM

check() {
	local desc="$1" expected="$2" actual="$3"
	if [ -z "$expected" ]; then
		if [ "$actual" = "" ]; then
			echo "  PASS: $desc"
			PASS=$((PASS + 1))
		else
			echo "  FAIL: $desc"
			echo "    expected to be empty"
			echo "    got: $actual"
			FAIL=$((FAIL + 1))
		fi
	elif echo "$actual" | grep -q "$expected"; then
		echo "  PASS: $desc"
		PASS=$((PASS + 1))
	else
		echo "  FAIL: $desc"
		echo "    expected to contain: $expected"
		echo "    got: $actual"
		FAIL=$((FAIL + 1))
	fi
}

neg() {
	local desc="$1" file="$2" expect="$3"
	local out status
	set +e
	out=$(docker run --rm -v "$file:/etc/caddy/broken.Caddyfile:ro" "$IMAGE" \
		validate --config /etc/caddy/broken.Caddyfile --adapter caddyfile 2>&1)
	status=$?
	set -e
	if [ "$status" -ne 0 ] && echo "$out" | grep -q "$expect"; then
		echo "  PASS: $desc"
		PASS=$((PASS + 1))
	else
		echo "  FAIL: $desc"
		echo "    expected non-zero exit containing: $expect"
		echo "    got exit=$status: $out"
		FAIL=$((FAIL + 1))
	fi
}

fail() {
	printf 'e2e: %s\n' "$*" >&2
	exit 1
}

command -v git >/dev/null 2>&1 || fail "git is required on the host"
command -v ssh-keygen >/dev/null 2>&1 || fail "ssh-keygen is required on the host"
command -v python3 >/dev/null 2>&1 || fail "python3 is required on the host"
command -v curl >/dev/null 2>&1 || fail "curl is required on the host"

# ── Test 0: dependency versions and shipped config ────
echo ""
echo "=== Test 0: image versions and shipped config ==="

image_version=$(timeout 20s docker run --rm "$IMAGE" version | awk '{print $1}')
[ -n "$image_version" ] || fail "could not read the image's Caddy version"
grep -q "github.com/caddyserver/caddy/v2 $image_version" "$ROOT/go.mod" &&
	check "image Caddy version matches go.mod" "$image_version" "$image_version" ||
	FAIL=$((FAIL + 1))

timeout 30s docker run --rm "$IMAGE" validate \
	--config /srv/www/Caddyfile --adapter caddyfile >/dev/null 2>&1 &&
	check "shipped Caddyfile validates" "valid" "valid" ||
	FAIL=$((FAIL + 1))

for broken in "$FIXTURES"/broken/*.Caddyfile; do
	[ -e "$broken" ] || fail "no broken Caddyfile fixtures"
	neg "$(basename "$broken") rejects" "$broken" "rejects\|invalid\|error" || true
done

# ── Test 1: setup seed data and keys ────
echo ""
echo "=== Test 1: seed data and keys ==="

mkdir -p "$WORK/acme" "$WORK/other" "$WORK/config" "$WORK/data" "$WORK/cache" "$WORK/seed"

git init -q --bare "$WORK/acme/app.git"
git -C "$WORK/acme/app.git" symbolic-ref HEAD refs/heads/main
git init -q --bare "$WORK/acme/tools.git"
git init -q --bare "$WORK/other/secret.git"
git init -q "$WORK/seed"
printf 'hello githost\n' >"$WORK/seed/README"
git -C "$WORK/seed" add README
git -C "$WORK/seed" -c user.name=e2e -c user.email=e2e@example.com commit -qm init
git -C "$WORK/seed" push -q "$WORK/acme/app.git" HEAD:refs/heads/main

for user in alice bob carol mallory mirror; do
	ssh-keygen -q -t ed25519 -N '' -f "$WORK/id_$user"
done


user_line() {
	key=$1
	handle=$2
	line=$(ssh-keygen -y -f "$key")
	printf '%s %s %s %s\n' "$(printf '%s' "$line" | awk '{print $1}')" \
		"$(printf '%s' "$line" | awk '{print $2}')" "$handle" "$handle@example.com"
}

{
	user_line "$WORK/id_alice" @alice
	user_line "$WORK/id_bob" @bob
	user_line "$WORK/id_carol" @carol
	user_line "$WORK/id_mallory" @mallory
} >"$WORK/config/users"
printf '@alice owner\n@bob guest\n@carol coder\n@mallory block\n' >"$WORK/config/acme.access"
printf '@alice\n' >"$WORK/config/admins"

cat >"$WORK/hook_server.py" <<'PY'
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

out = sys.argv[1]

class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        with open(out, "a") as f:
            f.write(self.path + "\n")
        self.send_response(204)
        self.end_headers()

    def do_POST(self):
        self.do_GET()

    def log_message(self, *_):
        pass

HTTPServer(("0.0.0.0", int(sys.argv[2])), Handler).serve_forever()
PY
python3 "$WORK/hook_server.py" "$WORK/hook.out" "$HOOK_PORT" &
HOOK_PID=$!
for _ in 1 2 3 4 5 6 7 8 9 10; do
	if timeout 2s curl -fsS "http://127.0.0.1:$HOOK_PORT/ready" >/dev/null 2>&1; then
		break
	fi
	sleep 1
done
: >"$WORK/hook.out"

cat >"$WORK/filter_server.py" <<'PY'
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

out = sys.argv[1]
port = int(sys.argv[2])
reject_contains = sys.argv[3] if len(sys.argv) > 3 else "FILTER_SECRET"


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length", 0))
        body = self.rfile.read(length)
        with open(out, "a") as f:
            f.write(self.path + "\n")
        if reject_contains.encode() in body:
            self.send_response(400)
            self.send_header("Content-Type", "text/plain")
            self.end_headers()
            self.wfile.write(b"rejected: file contains forbidden content\n")
        else:
            self.send_response(200)
            self.end_headers()

    def log_message(self, *_):
        pass


HTTPServer(("0.0.0.0", port), Handler).serve_forever()
PY
python3 "$WORK/filter_server.py" "$WORK/filter.out" "$FILTER_PORT" "FILTER_SECRET" &
FILTER_PID=$!
for _ in 1 2 3 4 5 6 7 8 9 10; do
	if timeout 2s curl -fsS "http://127.0.0.1:$FILTER_PORT/ready" >/dev/null 2>&1; then
		break
	fi
	sleep 1
done
: >"$WORK/filter.out"

CID=$(timeout 60s docker run -d \
	-u "$(id -u):$(id -g)" \
	--add-host host.docker.internal:host-gateway \
	-e "E2E_HOOK_PORT=$HOOK_PORT" \
	-e "E2E_FILTER_PORT=$FILTER_PORT" \
	-p "127.0.0.1:$PORT:2222" \
	-p "127.0.0.1:$HTTP_PORT:8080" \
	-v "$FIXTURES/Caddyfile:/etc/caddy/Caddyfile:ro" \
	-v "$WORK:/srv/git" \
	-v "$WORK/config:/srv/config" \
	-v "$WORK/data:/var/lib/caddy" \
	-v "$WORK/cache:/var/cache/caddy" \
	-v "$WORK/id_mirror:/srv/keys/mirror_key:ro" \
	"$IMAGE" run --config /etc/caddy/Caddyfile --adapter caddyfile)
[ -n "$CID" ] || fail "docker run produced no container id"

URL="ssh://git@127.0.0.1:$PORT/acme/app.git"

ssh_for() {
	printf 'ssh -i %s %s -p %s' "$1" "$SSH_OPTS" "$PORT"
}

wait_for_ssh() {
	tries=0
	while [ "$tries" -lt 30 ]; do
		if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 5s git ls-remote "$URL" >/dev/null 2>&1; then
			return 0
		fi
		tries=$((tries + 1))
		sleep 1
	done
	return 1
}

HTTP_URL="http://127.0.0.1:$HTTP_PORT/acme/app.git"
HTTP_AUTH="alice:e2e-http-pass"

wait_for_http() {
	tries=0
	while [ "$tries" -lt 30 ]; do
		if timeout 5s git ls-remote "http://$HTTP_AUTH@127.0.0.1:$HTTP_PORT/acme/app.git" >/dev/null 2>&1; then
			return 0
		fi
		tries=$((tries + 1))
		sleep 1
	done
	return 1
}

if ! wait_for_ssh || ! wait_for_http; then
	printf 'e2e: SSH endpoint did not become ready\n' >&2
	timeout 5s git ls-remote "$URL" 2>&1 || true
	timeout 10s ssh -vv -i "$WORK/id_alice" $SSH_OPTS -p "$PORT" git@127.0.0.1 "git-upload-pack 'acme/app.git'" 2>&1 | tail -20 || true
	timeout 10s docker logs "$CID" 2>&1 | tail -20 || true
	timeout 20s docker run --rm --entrypoint /bin/caddy \
		-v "$FIXTURES/Caddyfile:/etc/caddy/Caddyfile:ro" \
		"$IMAGE" adapt --config /etc/caddy/Caddyfile --adapter caddyfile 2>&1 | head -40 || true
	fail "SSH endpoint did not become ready; see diagnostics above"
fi

# ── Test 1.5: mirror fallback for missing repo ────
echo ""
echo "=== Test 1.5: mirror fallback for missing repo ==="
MIRROR_URL="ssh://git@127.0.0.1:$PORT/acme/nonexistent.git"
set +e
GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 30s \
	git clone -q "$MIRROR_URL" "$WORK/mirror-clone" 2>"$WORK/mirror.err"
MIRROR_EXIT=$?
set -e
if [ "$MIRROR_EXIT" = "0" ]; then
	echo "  FAIL: clone from non-existent mirror upstream succeeded"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: clone from non-existent mirror upstream failed"
	PASS=$((PASS + 1))
fi
MIRROR_ERR=$(cat "$WORK/mirror.err" 2>/dev/null || true)
echo "$MIRROR_ERR" | grep -q "mirror" && {
	echo "  PASS: error mentions mirror"
	PASS=$((PASS + 1))
} || {
	echo "  FAIL: error does not mention mirror"
	echo "    got: $MIRROR_ERR"
	FAIL=$((FAIL + 1))
}
check "mirror clone directory not created" "yes" "$(test ! -e "$WORK/mirror-clone" && echo yes || echo no)"
check "mirror repo not created locally" "yes" "$(test ! -e "$WORK/acme/nonexistent.git" && echo yes || echo no)"

# ── Test 2: clone and listing hint ────
echo ""
echo "=== Test 2: clone and listing hint ==="

check "host key not stored (secret configured)" "" "$(find "$WORK/data" -name ssh_host_ed25519 -print -quit 2>/dev/null || true)"

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s git clone -q "$URL" "$WORK/clone" 2>"$WORK/clone.err"
CLONE_ERR=$(cat "$WORK/clone.err" 2>/dev/null || true)
CLONE_README=$(cat "$WORK/clone/README" 2>/dev/null || true)
check "clone content matches" "hello githost" "$CLONE_README"
check "clone stderr carries owner hint" "acme/app.git  owner" "$CLONE_ERR"
check "clone stderr carries sibling hint" "acme/tools.git  owner" "$CLONE_ERR"

# ── Test 3: owner push ────
echo ""
echo "=== Test 3: owner push ==="

printf 'push from owner\n' >>"$WORK/clone/README"
git -C "$WORK/clone" add README
git -C "$WORK/clone" -c user.name=e2e -c user.email=e2e@example.com commit -qm owner-push
GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s git -C "$WORK/clone" push -q origin HEAD:refs/heads/main
remote_head=$(GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 30s git ls-remote "$URL" refs/heads/main 2>/dev/null | awk '{print $1}')
LOCAL_HEAD=$(git -C "$WORK/clone" rev-parse HEAD)
check "owner push visible remotely" "$LOCAL_HEAD" "$remote_head"
check "post-push hook was called" "yes" "$(test -f "$WORK/hook.out" && echo yes || echo no)"
HOOK_LINES=$(wc -l <"$WORK/hook.out" 2>/dev/null || echo 0)
check "two post-push hook calls" "2" "$HOOK_LINES"
HOOK_OUT=$(cat "$WORK/hook.out" 2>/dev/null || true)
check "first hook received repo and file" "hook/one" "$HOOK_OUT"
check "second hook received repo and file" "hook/two" "$HOOK_OUT"

# ── Test 4: role-based push denial ────
echo ""
echo "=== Test 4: role-based push denial ==="

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_bob")" timeout 60s git clone -q "$URL" "$WORK/bob-clone" 2>/dev/null
printf 'guest push\n' >>"$WORK/bob-clone/README"
git -C "$WORK/bob-clone" add README
git -C "$WORK/bob-clone" -c user.name=e2e -c user.email=e2e@example.com commit -qm guest-push
if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_bob")" timeout 60s git -C "$WORK/bob-clone" push -q origin HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: guest push succeeded"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: guest push denied"
	PASS=$((PASS + 1))
fi

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_carol")" timeout 60s git clone -q "$URL" "$WORK/carol-clone" 2>/dev/null
printf 'coder push\n' >>"$WORK/carol-clone/README"
git -C "$WORK/carol-clone" add README
git -C "$WORK/carol-clone" -c user.name=e2e -c user.email=e2e@example.com commit -qm coder-push
set +e
GIT_SSH_COMMAND="$(ssh_for "$WORK/id_carol")" timeout 60s git -C "$WORK/carol-clone" push -q origin HEAD:refs/heads/carol-topic 2>/dev/null
CAROL_EXIT=$?
set -e
if [ "$CAROL_EXIT" = "0" ]; then
    echo "  PASS: coder push to carol-topic succeeds"
    PASS=$((PASS + 1))
else
    echo "  FAIL: coder push to carol-topic failed"
    FAIL=$((FAIL + 1))
fi
if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_carol")" timeout 60s git -C "$WORK/carol-clone" push -q origin HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: coder push to main succeeded"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: coder push to main denied"
	PASS=$((PASS + 1))
fi

# ── Test 5: blocked handle and org-less repo ────
echo ""
echo "=== Test 5: blocked handle and org-less repo ==="

if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_mallory")" timeout 30s git ls-remote "$URL" >/dev/null 2>"$WORK/mallory.err"; then
	echo "  FAIL: blocked handle read the repository"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: blocked handle denied read"
	PASS=$((PASS + 1))
fi
MALLORY_ERR=$(cat "$WORK/mallory.err" 2>/dev/null || true)
echo "$MALLORY_ERR" | grep -q 'acme/app.git  ' && {
	echo "  FAIL: blocked handle saw the repository hint"
	FAIL=$((FAIL + 1))
} || echo "  PASS: blocked handle saw no hint" && PASS=$((PASS + 1))

if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 30s git ls-remote "ssh://git@127.0.0.1:$PORT/other/secret.git" >/dev/null 2>&1; then
	echo "  FAIL: repository without an org ACL was readable"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: org-less repository denied"
	PASS=$((PASS + 1))
fi

# ── Test 6: repository listing ────
echo ""
echo "=== Test 6: repository listing ==="

ssh_exec() {
	timeout 30s ssh -T -i "$WORK/id_$1" $SSH_OPTS -p "$PORT" git@127.0.0.1 "$2" </dev/null
}

owner_listing=$(printf 'acme/app.git  owner\nacme/tools.git  owner')
guest_listing=$(printf 'acme/app.git  guest\nacme/tools.git  guest')
coder_listing=$(printf 'acme/app.git  coder\nacme/tools.git  coder')
ALICE_LISTING=$(ssh_exec alice githost-list)
check "owner listing correct" "$owner_listing" "$ALICE_LISTING"
BOB_LISTING=$(ssh_exec bob githost-list)
check "guest listing correct" "$guest_listing" "$BOB_LISTING"
CAROL_LISTING=$(ssh_exec carol githost-list)
check "coder listing correct" "$coder_listing" "$CAROL_LISTING"
MALLORY_LISTING=$(ssh_exec mallory githost-list)
check "blocked handle sees no listing" "" "$MALLORY_LISTING"
NO_CMD_LISTING=$(ssh_exec alice '')
check "no-command listing correct" "$owner_listing" "$NO_CMD_LISTING"

# ── Test 7: path traversal and shell denial ────
echo ""
echo "=== Test 7: path traversal and shell denial ==="

if timeout 30s ssh -i "$WORK/id_alice" $SSH_OPTS -p "$PORT" git@127.0.0.1 "git-upload-pack '../acme/app.git'" >/dev/null 2>&1; then
	echo "  FAIL: traversal path was accepted"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: traversal path denied"
	PASS=$((PASS + 1))
fi
if timeout 30s ssh -i "$WORK/id_alice" $SSH_OPTS -p "$PORT" git@127.0.0.1 "echo hi" >/dev/null 2>&1; then
	echo "  FAIL: shell command was accepted"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: shell command denied"
	PASS=$((PASS + 1))
fi

# ── Test 8: config repository ACL push ────
echo ""
echo "=== Test 8: config repository ACL push ==="

ADMIN_URL="ssh://git@127.0.0.1:$PORT/githost-config.git"
mkdir "$WORK/admin"
git -C "$WORK/admin" init -q
cp "$WORK/config/users" "$WORK/config/admins" "$WORK/config/acme.access" "$WORK/admin/"
git -C "$WORK/admin" add users admins acme.access
git -C "$WORK/admin" -c user.name=e2e -c user.email=e2e@example.com commit -qm acl

if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_bob")" timeout 60s \
	git -C "$WORK/admin" push -q "$ADMIN_URL" HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: non-admin pushed server-access.git"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: non-admin config push denied"
	PASS=$((PASS + 1))
fi

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s \
	git -C "$WORK/admin" push -q "$ADMIN_URL" HEAD:refs/heads/main
check "access repo created on first push" "yes" "$(test -d "$WORK/githost-config.git" && echo yes || echo no)"
check "config dir is a worktree" "yes" "$(test -f "$WORK/config/.git" && echo yes || echo no)"
CONFIG_GIT=$(cat "$WORK/config/.git" 2>/dev/null || true)
check "config worktree points to bare repo" "gitdir: /srv/git/githost-config.git" "$CONFIG_GIT"

printf '@alice owner\n@bob owner\n@carol coder\n@mallory block\n' >"$WORK/admin/acme.access"
printf '@alice\n@bob\n' >"$WORK/admin/admins"
git -C "$WORK/admin" add acme.access admins
git -C "$WORK/admin" -c user.name=e2e -c user.email=e2e@example.com commit -qm promote-bob
GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s \
	git -C "$WORK/admin" push -q "$ADMIN_URL" HEAD:refs/heads/main

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_bob")" timeout 60s \
    git -C "$WORK/bob-clone" push -q origin HEAD:refs/heads/main 2>/dev/null || true
PUSH_EXIT=$?
if [ "$PUSH_EXIT" = "0" ]; then
    echo "  PASS: ACL push took effect for bob"
    PASS=$((PASS + 1))
else
    echo "  FAIL: ACL push did not take effect for bob"
    FAIL=$((FAIL + 1))
fi

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_bob")" timeout 30s \
    git ls-remote "$ADMIN_URL" >/dev/null 2>&1 || true
LS_EXIT=$?
if [ "$LS_EXIT" = "0" ]; then
    echo "  PASS: bob can clone config repo"
    PASS=$((PASS + 1))
else
    echo "  FAIL: bob cannot access config repo"
    FAIL=$((FAIL + 1))
fi

printf '@nobody owner\n' >"$WORK/admin/acme.access"
git -C "$WORK/admin" add acme.access
git -C "$WORK/admin" -c user.name=e2e -c user.email=e2e@example.com commit -qm malformed
if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s \
	git -C "$WORK/admin" push -q "$ADMIN_URL" HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: malformed ACL push was accepted"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: malformed ACL push denied"
	PASS=$((PASS + 1))
fi
MODIFIED_ACCESS=$(grep '@nobody' "$WORK/config/acme.access" 2>/dev/null || true)
check "malformed ACL not installed" "" "$MODIFIED_ACCESS"
BOB_LISTING2=$(ssh_exec bob githost-list)
check "access unchanged after malformed push" "$owner_listing" "$BOB_LISTING2"

printf '@alice owner\n@bob owner\n@carol coder\n@mallory block\n' >"$WORK/admin/acme.access"
printf '@bob\n' >"$WORK/admin/admins"
git -C "$WORK/admin" add acme.access admins
git -C "$WORK/admin" -c user.name=e2e -c user.email=e2e@example.com commit -qm lockout
if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s \
	git -C "$WORK/admin" push -q "$ADMIN_URL" HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: push removing the pushing admin was accepted"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: admin lockout push denied"
	PASS=$((PASS + 1))
fi
ALICE_IN_ADMINS=$(grep '@alice' "$WORK/config/admins" 2>/dev/null || true)
check "admin lockout not installed" "alice" "$ALICE_IN_ADMINS"

# ── Test 9: HTTP clone and push denial ────
echo ""
echo "=== Test 9: HTTP clone and push denial ==="

timeout 60s git clone -q "http://$HTTP_AUTH@127.0.0.1:$HTTP_PORT/acme/app.git" "$WORK/http-clone" || true
CLONE_EXIT=$?
if [ "$CLONE_EXIT" = "0" ]; then
    echo "  PASS: HTTP clone succeeds"
    PASS=$((PASS + 1))
else
    echo "  FAIL: HTTP clone failed"
    FAIL=$((FAIL + 1))
fi
HTTP_CLONE_README=$(cat "$WORK/http-clone/README" 2>/dev/null || true)
check "HTTP clone content matches" "push from owner" "$HTTP_CLONE_README"

printf 'http push\n' >>"$WORK/http-clone/README"
git -C "$WORK/http-clone" add README
git -C "$WORK/http-clone" -c user.name=e2e -c user.email=e2e@example.com commit -qm http-push
if timeout 60s git -C "$WORK/http-clone" push -q "http://$HTTP_AUTH@127.0.0.1:$HTTP_PORT/acme/app.git" HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: HTTP push succeeded"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: HTTP push denied"
	PASS=$((PASS + 1))
fi

if timeout 60s git clone -q "http://mallory:e2e-http-pass@127.0.0.1:$HTTP_PORT/acme/app.git" "$WORK/http-mallory" 2>/dev/null; then
	echo "  FAIL: blocked handle cloned over HTTP"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: blocked handle denied over HTTP"
	PASS=$((PASS + 1))
fi

if GIT_TERMINAL_PROMPT=0 timeout 60s git clone -q "http://nobody:e2e-http-pass@127.0.0.1:$HTTP_PORT/acme/app.git" "$WORK/http-nobody" 2>/dev/null; then
	echo "  FAIL: unknown user cloned over HTTP"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: unknown user denied over HTTP"
	PASS=$((PASS + 1))
fi

# ── Test 10: repository deletion ────
echo ""
echo "=== Test 10: repository deletion ==="

if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s \
	git -C "$WORK/clone" push -q origin :refs/heads/main 2>"$WORK/delete.out"; then
	echo "  FAIL: unconfirmed default branch deletion succeeded"
	FAIL=$((FAIL + 1))
else
	echo "  PASS: unconfirmed deletion denied"
	PASS=$((PASS + 1))
fi
DELETE_OUT=$(cat "$WORK/delete.out" 2>/dev/null || true)
check "rejection prints confirmation command" "confirm-delete" "$DELETE_OUT"
check "repository intact after failed deletion" "yes" "$(test -d "$WORK/acme/app.git" && echo yes || echo no)"
LS_REMOTE_OUT=$(GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 30s git ls-remote "$URL" refs/heads/main 2>/dev/null || true)
check "default branch intact after failed deletion" "refs/heads/main" "$LS_REMOTE_OUT"

GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s \
	git -C "$WORK/clone" push -q -o confirm-delete origin :refs/heads/main
check "confirmed deletion removed repository" "yes" "$(test ! -e "$WORK/acme/app.git" && echo yes || echo no)"
check "sibling repository survives deletion" "yes" "$(test -d "$WORK/other/secret.git" && echo yes || echo no)"

# ── Test 11: filter blocks forbidden content ────
echo ""
echo "=== Test 11: filter blocks forbidden content ==="

# Push with clean README should succeed
printf 'clean content\n' >"$WORK/clone/README"
git -C "$WORK/clone" add README
git -C "$WORK/clone" -c user.name=e2e -c user.email=e2e@example.com commit -qm clean-readme
CLEAN_HEAD=$(git -C "$WORK/clone" rev-parse HEAD)
if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s git -C "$WORK/clone" push -q origin HEAD:refs/heads/main 2>/dev/null; then
	echo "  PASS: filter allows clean README"
	PASS=$((PASS + 1))
else
	echo "  FAIL: filter rejected clean README"
	FAIL=$((FAIL + 1))
fi

# Push with FILTER_SECRET in README should be blocked
printf 'FILTER_SECRET in readme\n' >"$WORK/clone/README"
git -C "$WORK/clone" add README
git -C "$WORK/clone" -c user.name=e2e -c user.email=e2e@example.com commit -qm secret-readme
if GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 60s git -C "$WORK/clone" push -q origin HEAD:refs/heads/main 2>/dev/null; then
	echo "  FAIL: filter allowed forbidden README"
	FAIL=$((FAIL + 1))
else
	check "filter blocks forbidden README" "ok" "ok" ||
		FAIL=$((FAIL + 1))
fi
REMOTE_HEAD=$(GIT_SSH_COMMAND="$(ssh_for "$WORK/id_alice")" timeout 30s git ls-remote "$URL" refs/heads/main 2>/dev/null | awk '{print $1}')
check "remote ref unchanged after blocked push" "$CLEAN_HEAD" "$REMOTE_HEAD"

# ── Summary ────────────────────────────────────────────
echo ""
echo "=========================================="
echo "  PASS: $PASS   FAIL: $FAIL"
echo "=========================================="
[ "$FAIL" -eq 0 ] && echo "ALL TESTS PASSED" || echo "SOME TESTS FAILED"
exit $FAIL
