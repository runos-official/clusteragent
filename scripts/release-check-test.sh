#!/usr/bin/env bash
# Test for the check mode of release.sh without a version (the code-gates-only mode).
#
# Every case runs the real script in a throwaway fixture: a small Go module, a
# copy of the gate scripts, a detached HEAD, no local dev branch, an origin that
# does not exist and a gh stub that records each call. No GitHub. The fixture
# module has no dependencies and runs with GOPROXY=off, so it downloads nothing.
#
# The fixture is not this repository on purpose. The code gates run
# `go test ./...`, and in this repository that run would start this test again.
#
# Usage: scripts/release-check-test.sh        (exit 0 = every case passed)
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT

PASS=0; FAIL=0
ok()  { PASS=$((PASS + 1)); printf 'ok   %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$1"; }
expect_eq() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1: want '$3', got '$2'"; fi; }
expect_out() { if grep -qF -- "$2" "$T/out"; then ok "$1"; else bad "$1: output has no '$2':"; sed 's/^/     | /' "$T/out"; fi; }
expect_no_out() { if grep -qF -- "$2" "$T/out"; then bad "$1: output has '$2'"; else ok "$1"; fi; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
# The fixture is its own Go module and its own git repository. No setting of the
# caller reaches it: no Go workspace, no go env file, no GOPATH mode, no git
# directory, no git template (its hooks run at each commit) and no git config (a
# global commit.gpgsign alone breaks every commit).
# The release branches of the caller stay outside too: each case names its own.
# The fixture module has no dependencies, so the gates need no module download.
export GOWORK=off GOENV=off GO111MODULE=on GOPROXY=off GOFLAGS=
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR \
      GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CEILING_DIRECTORIES GIT_NAMESPACE \
      GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT GIT_TEMPLATE_DIR \
      RUNOS_RELEASE_INTEGRATION_BRANCH RUNOS_RELEASE_RECORD_BRANCH
# No work of git in the background after a commit or a push: it would write into $T while this script removes it.
printf '[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n[receive]\n\tautogc = false\n' >"$T/gitconfig"
export GIT_CONFIG_GLOBAL="$T/gitconfig" GIT_CONFIG_NOSYSTEM=1

# A gh stub first on PATH. The code-gates-only mode must never call gh. The stub is
# signed in only while $T/gh-signed-in exists.
mkdir -p "$T/bin"
cat >"$T/bin/gh" <<STUB
#!/usr/bin/env bash
echo "gh \$*" >>"$T/gh-calls"
[ -e "$T/gh-signed-in" ] || exit 1
case "\$1 \$2" in "auth status") exit 0 ;; "repo view") echo example/fixture; exit 0 ;; esac
exit 1
STUB
chmod +x "$T/bin/gh"
export PATH="$T/bin:$PATH"

# fixture <name>: a git repository at $T/<name> with a two-file Go module and the
# gate scripts, HEAD detached on its only commit, no dev branch, and an origin
# path that does not exist. A step that fails ends the test: a case in a half-made
# fixture proves nothing.
fixture() {
  make_fixture "$1" || { echo "release-check-test.sh: cannot make fixture $1" >&2; exit 1; }
}
make_fixture() {
  local d="$T/$1"
  mkdir -p "$d/scripts" "$d/hello" &&
  cp "$HERE/release.sh" "$HERE/leakcheck.py" "$HERE/leakcheck.config" \
     "$HERE/leakcheck.baseline" "$HERE/unscannable_check.py" "$d/scripts/" &&
  printf 'module example.invalid/fixture\n\ngo 1.21\n' >"$d/go.mod" &&
  printf 'package hello\n\n// Greeting returns a fixed greeting.\nfunc Greeting() string { return "hello" }\n' >"$d/hello/hello.go" &&
  printf 'package hello\n\nimport "testing"\n\nfunc TestGreeting(t *testing.T) {\n\tif Greeting() != "hello" {\n\t\tt.Fatal("wrong greeting")\n\t}\n}\n' >"$d/hello/hello_test.go" &&
  ( cd "$d" &&
    git init -q -b work . &&
    git remote add origin "$T/no-such-origin.git" &&
    git add -A && git commit -q -m fixture &&
    git checkout -q --detach &&
    git branch -q -D work )
}
# run <name> [args...]: run the fixture's release.sh, output in $T/out, exit code in $T/rc.
run() {
  local name="$1"; shift
  ( cd "$T/$name" && bash scripts/release.sh "$@" ) >"$T/out" 2>&1
  echo $? >"$T/rc"
}
rc() { cat "$T/rc"; }
head_of() { git -C "$T/$1" rev-parse HEAD; }
detached() { if git -C "$T/$1" symbolic-ref -q HEAD >/dev/null; then echo attached; else echo detached; fi; }

expect_code_gates() {
  local label="$1"
  expect_eq     "$label: exits 0" "$(rc)" "0"
  expect_out    "$label: runs the leak gate" "leakcheck: clean"
  expect_out    "$label: runs the scannability gate" "unscannable: clean"
  expect_out    "$label: runs the build" "go build"
  expect_out    "$label: runs vet" "go vet"
  expect_out    "$label: runs the race tests" "go test"
  expect_no_out "$label: does not claim that every release gate passed" "All gates passed"
  expect_eq     "$label: calls no gh" "$(cat "$T/gh-calls" 2>/dev/null)" ""
}

# 1 to 4. Check mode with an empty version, and with the version absent.
fixture a
BEFORE="$(head_of a)"
run a "" --check
expect_code_gates "empty version, --check"
expect_eq "empty version, --check: one line names the skipped release checks" \
  "$(grep -c 'skipped release checks:' "$T/out")" "1"
expect_out "empty version, --check: the skipped-checks line says no release was checked" "No release was checked"
expect_out "empty version, --check: the skipped-checks line names the payload scan" "payload sensitivity scan"
expect_eq "empty version, --check: HEAD did not move" "$(head_of a)" "$BEFORE"
expect_eq "empty version, --check: HEAD stays detached" "$(detached a)" "detached"
expect_eq "empty version, --check: no dev branch was created" \
  "$(git -C "$T/a" rev-parse -q --verify refs/heads/dev || echo absent)" "absent"

run a --check
expect_code_gates "absent version, --check"
expect_eq "absent version, --check: HEAD did not move" "$(head_of a)" "$BEFORE"

# 5. A failing test fails the gate, and the output shows the failing test.
fixture b
printf 'package hello\n\nimport "testing"\n\nfunc TestInjectedFailure(t *testing.T) {\n\tt.Fatal("injected failure")\n}\n' >"$T/b/hello/fail_test.go"
run b "" --check
if [ "$(rc)" != "0" ]; then ok "failing test: exits non-zero"; else bad "failing test: exited 0"; fi
expect_out "failing test: the output names the failing test" "TestInjectedFailure"
expect_out "failing test: the output holds the failure message" "injected failure"

# 5b. Tests that need PostgreSQL skip without one, and a skip is green. So the gate
# starts a server, or uses the one of the caller, and is red when it has neither.
fixture e
printf 'package hello\n\nimport (\n\t"os"\n\t"testing"\n)\n\nfunc TestStore(t *testing.T) {\n\tif os.Getenv("CLUSTERAGENT_TEST_POSTGRES_DSN") == "" {\n\t\tt.Skip("no database")\n\t}\n}\n' >"$T/e/hello/store_test.go"
git -C "$T/e" add hello/store_test.go
cat >"$T/bin/docker" <<STUB
#!/usr/bin/env bash
echo "docker \$*" >>"$T/docker-calls"
case "\$1" in run) [ -z "\${DOCKER_DOWN:-}" ] ;; port) echo 127.0.0.1:54321 ;; esac
STUB
chmod +x "$T/bin/docker"
unset CLUSTERAGENT_TEST_POSTGRES_DSN
export DOCKER_DOWN=1
run e "" --check
if [ "$(rc)" != "0" ]; then ok "no database: exits non-zero"; else bad "no database: exited 0"; fi
expect_out "no database: says that the tests would skip" "the tests of the store would skip"
unset DOCKER_DOWN
rm -f "$T/docker-calls"
run e "" --check
expect_eq "a database in docker: exits 0" "$(rc)" "0"
STARTED="$(sed -n 's/^docker run .*--name \(clusteragent-gate-[0-9-]*\) .*/\1/p' "$T/docker-calls")"
expect_eq "a database in docker: one is started" "$(printf '%s\n' "$STARTED" | grep -c .)" "1"
expect_eq "a database in docker: the same one is removed" "$(sed -n 's/^docker rm -f -v //p' "$T/docker-calls")" "$STARTED"
rm "$T/docker-calls"
CLUSTERAGENT_TEST_POSTGRES_DSN=postgres://u:p@127.0.0.1:5432/runos_test run e "" --check
expect_eq "a database of the caller: exits 0" "$(rc)" "0"
expect_eq "a database of the caller: no container" "$(cat "$T/docker-calls" 2>/dev/null)" ""
for dsn in postgres://u:p@db.example.invalid:5432/runos_test postgres://u:p@127.0.0.1:5432/runos "host=127.0.0.1 dbname=runos_test" \
  'postgres://u:p?host=db.example.invalid&x=@127.0.0.1:5432/a_test'; do
  CLUSTERAGENT_TEST_POSTGRES_DSN="$dsn" run e "" --check
  if [ "$(rc)" != "0" ]; then ok "refuses the address $dsn"; else bad "accepts the address $dsn"; fi
done

# 6. A new credential-shaped line fails at the leak gate. The mode does not skip it.
fixture c
# Built from two halves so that this file itself holds no credential shape.
printf 'package hello\n\nconst key = "%s%s"\n' "AKI" "AEXAMPLEEXAMPLE00" >"$T/c/hello/key.go"
git -C "$T/c" add hello/key.go
run c "" --check
if [ "$(rc)" != "0" ]; then ok "credential line: exits non-zero"; else bad "credential line: exited 0"; fi
expect_out "credential line: the leak gate reports it" "leak gate failed"
expect_no_out "credential line: no later gate ran" "go build"

# 7. No arguments: the usage line, exit 1.
fixture d
run d
expect_eq "no arguments: exits 1" "$(rc)" "1"
expect_out "no arguments: prints the usage line" "usage: scripts/release.sh"
expect_no_out "no arguments: runs no gate" "Leak gate"

# 8. Swapped arguments: the usage line, exit 1. No pass that checked no release.
run d --check v1.2.3
expect_eq "--check before the version: exits 1" "$(rc)" "1"
expect_out "--check before the version: prints the usage line" "usage: scripts/release.sh"
expect_no_out "--check before the version: runs no gate" "Leak gate"

# 9. A version in check mode still selects the release preflight.
run d v1.2.3 --check
if [ "$(rc)" != "0" ]; then ok "version and --check: exits non-zero without gh sign-in"; else bad "version and --check: exited 0"; fi
expect_out "version and --check: runs the release preflight" "Preflight (v1.2.3)"
expect_out "version and --check: asks gh for the sign-in" "gh is not authenticated"
expect_no_out "version and --check: does not enter the code-gates-only mode" "skipped release checks:"
rm -f "$T/gh-calls"

# 10. A candidate in its own worktree, while dev is checked out in another one. Only
# the check of a release candidate may name an objective branch, and only with the
# record branch of the same number. Such a check moves no ref and no worktree.
fixture s
OBJ=fm/obj-9-candidate
printf '# Changelog\n\n## v1.1.0\n\n- next\n\n## v1.1.0-rc.1\n\n- next\n' >"$T/s/CHANGELOG.md"
( cd "$T/s" && git add CHANGELOG.md && git commit -q -m notes &&
  git init -q --bare "$T/s-origin.git" && git remote set-url origin "$T/s-origin.git" &&
  git checkout -q -b dev && git push -q origin dev dev:main &&
  git worktree add -q -b "$OBJ" "$T/s-obj" &&
  cd "$T/s-obj" && echo candidate >candidate.txt && git add candidate.txt && git commit -q -m candidate &&
  git push -q origin "$OBJ" ) || { echo "release-check-test.sh: cannot make fixture s" >&2; exit 1; }
: >"$T/gh-signed-in"
s_refs() { git -C "$T/s" for-each-ref --format='%(refname) %(objectname)' refs/heads refs/tags; git -C "$T/s-origin.git" for-each-ref; }
scoped() { RUNOS_RELEASE_INTEGRATION_BRANCH="$1" RUNOS_RELEASE_RECORD_BRANCH="$2" run "$3" "$4" ${5+"$5"}; }
S_BEFORE="$(s_refs)"
scoped "$OBJ" deployed-rc/obj-9 s-obj v1.1.0-rc.1 --check
expect_eq "objective candidate: exits 0 while dev is checked out elsewhere" "$(rc)" "0"
expect_out "objective candidate: every gate ran" "All gates passed"
expect_eq "objective candidate: its worktree stays on the branch" "$(git -C "$T/s-obj" symbolic-ref --short HEAD)" "$OBJ"
expect_eq "objective candidate: the other worktree stays on dev" "$(git -C "$T/s" symbolic-ref --short HEAD)" "dev"
expect_eq "objective candidate: no branch and no tag moved" "$(s_refs)" "$S_BEFORE"

# The gates read the candidate, not dev: a credential that only the candidate has.
( cd "$T/s-obj" && printf 'package hello\n\nconst key = "%s%s"\n' "AKI" "AEXAMPLEEXAMPLE00" >hello/key.go &&
  git add hello/key.go && git commit -q -m key && git push -q origin "$OBJ" )
scoped "$OBJ" deployed-rc/obj-9 s-obj v1.1.0-rc.1 --check
if [ "$(rc)" != "0" ]; then ok "objective candidate: a credential in it fails"; else bad "objective candidate: a credential in it passes"; fi
( cd "$T/s-obj" && git reset -q --hard HEAD~1 && git push -q -f origin "$OBJ" )

# A record that the candidate does not hold: it could not move forward to it.
git -C "$T/s-obj" push -q origin "$OBJ:refs/heads/deployed-rc/obj-9"
scoped "$OBJ" deployed-rc/obj-9 s-obj v1.1.0-rc.1 --check
expect_eq "objective candidate: passes with its record on origin" "$(rc)" "0"
( cd "$T/s" && git checkout -q -b other && git commit -q --allow-empty -m other &&
  git push -q -f origin other:refs/heads/deployed-rc/obj-9 && git checkout -q dev && git branch -q -D other )
scoped "$OBJ" deployed-rc/obj-9 s-obj v1.1.0-rc.1 --check
if [ "$(rc)" != "0" ]; then ok "objective candidate: a diverged record fails"; else bad "objective candidate: a diverged record passes"; fi
expect_out "objective candidate: a diverged record is named" "deployed-rc/obj-9 cannot fast-forward"

refused() { # <label> <branch> <record> <worktree> <text> <args...>
  local label="$1" branch="$2" record="$3" tree="$4" text="$5"; shift 5
  scoped "$branch" "$record" "$tree" "$@"
  if [ "$(rc)" != "0" ]; then ok "$label: refused"; else bad "$label: exited 0"; fi
  expect_out "$label: says why" "$text"
  expect_no_out "$label: runs no gate" "Leak gate"
}
refused "objective branch: a release"        "$OBJ" deployed-rc/obj-9 s-obj "only allowed for an RC in --check mode" v1.1.0-rc.1
refused "objective branch: a final"          "$OBJ" deployed-rc/obj-9 s-obj "only allowed for an RC in --check mode" v1.1.0 --check
refused "objective branch: another number"   "$OBJ" deployed-rc/obj-8 s-obj "matching record branch" v1.1.0-rc.1 --check
refused "objective branch: no record"        "$OBJ" ""                s-obj "matching record branch" v1.1.0-rc.1 --check
refused "a branch that is no objective"      feature/x deployed-rc/obj-9 s-obj "valid objective branch" v1.1.0-rc.1 --check
refused "an empty branch name"               "" deployed-rc/obj-9     s-obj "valid objective branch" v1.1.0-rc.1 --check
refused "dev with an objective record"       dev deployed-rc/obj-9    s "valid objective branch" v1.1.0-rc.1 --check
refused "an unknown record"                  dev other                s "release record must be" v1.1.0-rc.1 --check
refused "a candidate that records on main"   dev main                 s "cannot record on main" v1.1.0-rc.1 --check
refused "objective branch: wrong worktree"   "$OBJ" deployed-rc/obj-9 s "start the scoped release gate on" v1.1.0-rc.1 --check
scoped "$OBJ" deployed-rc/obj-9 s-obj "" --check
expect_eq "the code gates alone ignore the branch names" "$(rc)" "0"
run s v1.1.0-rc.1 --check
expect_eq "without the two variables dev is checked, as before" "$(rc)" "0"
rm -f "$T/gh-signed-in"

printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
