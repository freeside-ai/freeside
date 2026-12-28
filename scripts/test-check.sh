#!/usr/bin/env bash
# test-check.sh — fixtures for scripts/check.sh, the component check entry
# point. Tool commands are replaced by recording stand-ins, so the suite
# needs neither Go, Swift, nor network; the one case that runs the real Go
# and C compiler skips itself without them. Exit code: 0 when every assertion
# passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CHECK=$SCRIPT_DIR/check.sh

TMP=$(mktemp -d)
export DAEMON_TEST_MAX_RUNS=0 DAEMON_TEST_STATE_DIR=$TMP/state
# The daemon test cases run go test ./... whole; the partition cases near the
# end unset or set this themselves.
export DAEMON_TEST_INTEGRATION_PARTITIONS=1
# The Go cache trim asks go for GOCACHE before any daemon step; the other
# go stand-ins don't answer that. The trim cases at the end set it themselves.
export FREESIDE_GOCACHE_LIMIT_GB=0
# A caller's live-suite variable would keep the caller's HOME in every case.
for name in $(compgen -e); do
  if [[ $name == FREESIDE_* && ${name#FREESIDE} == *_LIVE* ]]; then unset "$name"; fi
done
unset DAEMON_TEST_SANDBOX SCRIPTS_SUITE_SHARD SCRIPTS_SUITE_JOBS FREESIDE_SUITE_WORKERS FREESIDE_UPDATE_TEST_JOBS
unset GOCACHE GOMODCACHE GOPATH GOENV
unset MISE_DATA_DIR MISE_CONFIG_DIR XDG_DATA_HOME XDG_CONFIG_HOME
# The cgo flag cases state what each step inherits; a developer's own value
# would change every expectation.
unset CGO_CPPFLAGS
# A slot-holding macOS case resolves HOME for the sandbox, so a case that
# inherited the caller's HOME failed wherever that directory doesn't exist,
# such as a project image's recipe run. Cases that test HOME set their own.
export HOME=$TMP/home
mkdir -p "$HOME"
# A slot-holding run asks go for these four values before HOME changes; every
# go stand-in such a run reaches answers `go env` with them, records nothing,
# and fails that call when GO_ENV_FAIL is set.
export FAKE_GO_ENV=$TMP/go-env
mkdir -p "$FAKE_GO_ENV/cache" "$FAKE_GO_ENV/modcache" "$FAKE_GO_ENV/path"
# shellcheck disable=SC2016 # The stand-ins expand these at run time.
go_env_answer='if [[ $1 == env ]]; then
  [[ -z ${GO_ENV_FAIL:-} ]] || exit 1
  printf "%s\n" "$FAKE_GO_ENV/cache" "$FAKE_GO_ENV/modcache" "$FAKE_GO_ENV/path" "$FAKE_GO_ENV/env"
  exit 0
fi'
trap 'rm -rf "$TMP"' EXIT

pass=0
fail=0
case_number=0
CASE=''
OUT=''
RC=0

begin_case() {
  case_number=$((case_number + 1))
  CASE=$(printf '%02d %s' "$case_number" "$1")
  echo "case: $CASE"
}

report_failure() {
  fail=$((fail + 1))
  echo "FAIL [$CASE]: $*"
  printf '%s\n' "$OUT" | sed 's/^/    | /'
}

assert_rc() {
  if [ "$RC" -eq "$1" ]; then
    pass=$((pass + 1))
  else
    report_failure "expected rc=$1, got rc=$RC"
  fi
}

assert_contains() {
  case $OUT in
    *"$1"*) pass=$((pass + 1)) ;;
    *) report_failure "output does not contain: $1" ;;
  esac
}

run_check() { # <args...>; sets OUT and RC
  set +e
  OUT=$("$CHECK" "$@" 2>&1)
  RC=$?
  set -e
}

make_stub() { # <name> <exit-code>; prints a stand-in that records its args
  local stub=$TMP/$1
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$@" >"%s.args"\nexit %s\n' \
    "$stub" "$2" >"$stub"
  chmod +x "$stub"
  printf '%s' "$stub"
}

begin_case "--list prints every component with its steps"
run_check --list
assert_rc 0
assert_contains 'api          lint'
assert_contains 'convergence  run'
assert_contains 'docs         plan-links'

begin_case "no arguments is a usage error"
run_check
assert_rc 2

begin_case "unknown component is a usage error"
run_check nosuch
assert_rc 2

begin_case "unknown step is a usage error before any step runs"
stub=$(make_stub vacuum-unused 0)
VACUUM=$stub run_check api lint nosuch
assert_rc 2
assert_contains "unknown step 'nosuch' for api"
if [ ! -e "$stub.args" ]; then
  pass=$((pass + 1))
else
  report_failure "a step ran despite the usage error"
fi

begin_case "api lint runs the pinned vacuum invocation through VACUUM"
stub=$(make_stub vacuum 0)
VACUUM=$stub run_check api lint
assert_rc 0
assert_contains 'PASS: api lint'
expected=$'lint\n-r\napi/vacuum.ruleset.yaml\n-f\napi/functions\n--details\n--fail-severity\nwarn\napi/openapi.yaml'
if [ "$(cat "$stub.args")" = "$expected" ]; then
  pass=$((pass + 1))
else
  OUT=$(cat "$stub.args")
  report_failure "vacuum received unexpected arguments"
fi

begin_case "api policy fails when a fixture passes the lint"
stub=$(make_stub vacuum-clean 0)
VACUUM=$stub run_check api policy
assert_rc 1
assert_contains 'passed the lint; it must fail rule'

begin_case "api policy fails when a fixture fails without reporting its rule"
stub=$(make_stub vacuum-silent 1)
VACUUM=$stub run_check api policy
assert_rc 1
assert_contains 'failed without reporting rule'

begin_case "api policy passes when each fixture fails and reports its rule"
stub=$TMP/vacuum-rules
cat >"$stub" <<'STUB'
#!/usr/bin/env bash
sed -n "1s/^# expects-rule: //p" "${!#}"
exit 1
STUB
chmod +x "$stub"
VACUUM=$stub run_check api policy
assert_rc 0
assert_contains 'PASS: api policy'

begin_case "a failing step fails the run"
stub=$(make_stub vacuum-fail 3)
VACUUM=$stub run_check api
assert_rc 3
case $OUT in
  *'PASS: api'*) report_failure "PASS printed after a failed step" ;;
  *) pass=$((pass + 1)) ;;
esac

# The compat step runs in a fixture repository whose origin/main holds a
# spec at level 1, floor 1, after a first commit with no compatibility
# lines at all. Each case writes the working-tree spec and a stubbed
# oasdiff report; the check compares the two specs' levels and counts the
# report's ERR-level changes.
compat_root=$TMP/compat
mkdir -p "$compat_root/scripts" "$compat_root/api"
cp "$CHECK" "$SCRIPT_DIR/api-compatibility-check.sh" \
  "$SCRIPT_DIR/api-contract-digest.sh" "$compat_root/scripts/"
printf '%s\n' 'response-property-one-of-added err' >"$compat_root/api/oasdiff-severity.txt"
compat_git() {
  env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE GIT_CONFIG_GLOBAL=/dev/null \
    GIT_CONFIG_NOSYSTEM=1 git -C "$compat_root" -c user.name=fixture \
    -c user.email=fixture@example.invalid "$@"
}
compat_spec() { # [<level> <floor>]; writes the fixture spec, no lines without arguments
  {
    printf 'openapi: 3.0.3\ninfo:\n  title: fixture\n  version: 0.1.0\n'
    if [ $# -eq 2 ]; then
      printf '  x-compatibility-level: %s\n  x-compatibility-floor: %s\n' "$1" "$2"
    fi
    printf 'paths: {}\n'
  } >"$compat_root/api/openapi.yaml"
}
compat_git init -q
compat_spec
compat_git add -A
compat_git commit -q -m 'spec before compatibility lines'
compat_pre=$(compat_git rev-parse HEAD)
compat_spec 1 1
compat_git commit -q -am 'spec at level 1, floor 1'
compat_git update-ref refs/remotes/origin/main HEAD
oasdiff_stub=$TMP/oasdiff
cat >"$oasdiff_stub" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$0.args"
printf '%s' "${OASDIFF_REPORT-[]}"
exit "${OASDIFF_RC:-0}"
STUB
chmod +x "$oasdiff_stub"
compat_breaking='[{"id":"response-property-one-of-added","text":"added a union arm","level":3}]'
compat_additive='[{"id":"response-property-enum-value-added","text":"added an enum value","level":1}]'
run_compat() { # <env-assignments...> [-- <compat script args...>]; sets OUT and RC
  local assignments=() args=()
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  if [ $# -gt 0 ]; then
    shift
    args=("$@")
  fi
  set +e
  if [ ${#args[@]} -eq 0 ]; then
    OUT=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE OASDIFF="$oasdiff_stub" \
      ${assignments[@]+"${assignments[@]}"} "$compat_root/scripts/check.sh" api compat 2>&1)
  else
    OUT=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE OASDIFF="$oasdiff_stub" \
      ${assignments[@]+"${assignments[@]}"} \
      bash "$compat_root/scripts/api-compatibility-check.sh" "${args[@]}" 2>&1)
  fi
  RC=$?
  set -e
}

begin_case "api compat fails a breaking change that leaves the level unchanged"
compat_spec 1 1
run_compat OASDIFF_REPORT="$compat_breaking"
assert_rc 1
assert_contains 'x-compatibility-level raised from 1 to 2'

begin_case "api compat passes an additive change and runs the pinned oasdiff invocation"
compat_spec 1 1
run_compat OASDIFF_REPORT="$compat_additive"
assert_rc 0
assert_contains 'PASS: api compat'
case $(cat "$oasdiff_stub.args") in
  breaking$'\n'*/base.yaml$'\n'api/openapi.yaml$'\n'--flatten-allof$'\n'--severity-levels$'\n'api/oasdiff-severity.txt$'\n'--format$'\n'json)
    pass=$((pass + 1))
    ;;
  *)
    OUT=$(cat "$oasdiff_stub.args")
    report_failure "oasdiff received unexpected arguments"
    ;;
esac

begin_case "api compat passes a breaking change that raises the level"
for levels in '2 1' '2 2'; do
  # shellcheck disable=SC2086 # two words: the level and the floor
  compat_spec $levels
  run_compat OASDIFF_REPORT="$compat_breaking"
  assert_rc 0
  assert_contains 'PASS: api compat'
done

begin_case "api compat fails a floor above the level"
compat_spec 1 2
run_compat OASDIFF_REPORT="$compat_additive"
assert_rc 1
assert_contains 'x-compatibility-floor (2) exceeds x-compatibility-level (1)'

begin_case "api compat fails a level or floor that goes down"
compat_spec 1 0
run_compat OASDIFF_REPORT="$compat_additive"
assert_rc 1
assert_contains 'x-compatibility-floor went down from 1 to 0'
compat_spec 0 0
run_compat OASDIFF_REPORT="$compat_additive"
assert_rc 1
assert_contains 'x-compatibility-level went down from 1 to 0'

begin_case "api compat fails when oasdiff fails or reports an unexpected shape"
compat_spec 1 1
run_compat OASDIFF_RC=102
assert_rc 1
assert_contains 'oasdiff failed'
run_compat OASDIFF_REPORT='[{"id":"x","text":"y","level":"error"}]'
assert_rc 1
assert_contains 'oasdiff level is not a number'

begin_case "api compat reads a base with no compatibility lines as level 0, floor 0"
compat_spec 0 0
run_compat OASDIFF_REPORT="$compat_additive" -- --base "$compat_pre"
assert_rc 0
assert_contains 'level 0 (base 0), floor 0 (base 0)'

begin_case "api compat fails without origin/main instead of passing"
compat_git update-ref -d refs/remotes/origin/main
compat_spec 1 1
run_compat OASDIFF_REPORT="$compat_additive"
assert_rc 1
assert_contains 'origin/main is not available'

lint_root_a=$TMP/lint-a
lint_root_b=$TMP/lint\ b
lint_cache_home=$TMP/cache\ home
for lint_root in "$lint_root_a" "$lint_root_b"; do
  mkdir -p "$lint_root/scripts" "$lint_root/daemon"
  cp "$CHECK" "$lint_root/scripts/check.sh"
done
lint_stub=$TMP/golangci-lint
cat >"$lint_stub" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "cache-set=${GOLANGCI_LINT_CACHE+yes}" \
  "cache=${GOLANGCI_LINT_CACHE-}" "cppflags=${CGO_CPPFLAGS-unset}" \
  "pwd=$PWD" "argc=$#" "$@" >"$LINT_RECORD"
exit "${LINT_RC:-0}"
STUB
chmod +x "$lint_stub"

run_lint_check() { # <fixture-root> <env-args...>; sets OUT and RC
  local root=$1
  shift
  set +e
  OUT=$(env "$@" GOLANGCI_LINT="$lint_stub --fixture-argument" \
    LINT_RECORD="$TMP/lint.receipt" "$root/scripts/check.sh" daemon lint 2>&1)
  RC=$?
  set -e
}

checkout_macro() { # <root>; prints the CGO_CPPFLAGS macro that names it
  printf '%s' '-DFREESIDE_CHECKOUT='
  printf '%s' "$1" | od -An -v -tx1 | tr -d ' \n'
}

assert_lint_receipt() { # <fixture-root> <expected-cache> [caller-cppflags]
  local expected
  expected=$(printf '%s\n' 'cache-set=yes' "cache=$2" \
    "cppflags=${3:+$3 }$(checkout_macro "$1")" "pwd=$1/daemon" \
    'argc=2' '--fixture-argument' 'run')
  if [ "$(cat "$TMP/lint.receipt")" = "$expected" ]; then
    pass=$((pass + 1))
  else
    OUT=$(cat "$TMP/lint.receipt")
    report_failure "linter received unexpected environment, directory, or arguments"
  fi
}

begin_case "daemon lint defaults are distinct across checkouts"
for lint_root in "$lint_root_a" "$lint_root_b"; do
  run_lint_check "$lint_root" -u GOLANGCI_LINT_CACHE XDG_CACHE_HOME="$lint_cache_home"
  assert_rc 0
  assert_lint_receipt "$lint_root" "$lint_cache_home/freeside/golangci-lint$lint_root"
done

begin_case "daemon lint falls back to HOME when XDG_CACHE_HOME is unset"
run_lint_check "$lint_root_a" -u GOLANGCI_LINT_CACHE -u XDG_CACHE_HOME
assert_rc 0
assert_lint_receipt "$lint_root_a" "$HOME/.cache/freeside/golangci-lint$lint_root_a"

begin_case "daemon lint preserves an explicitly empty cache"
run_lint_check "$lint_root_a" XDG_CACHE_HOME="$lint_cache_home" GOLANGCI_LINT_CACHE=
assert_rc 0
assert_lint_receipt "$lint_root_a" ''

begin_case "daemon lint propagates the tool exit code"
run_lint_check "$lint_root_b" -u GOLANGCI_LINT_CACHE \
  XDG_CACHE_HOME="$lint_cache_home" LINT_RC=7
assert_rc 7
case $OUT in
  *'PASS: daemon'*) report_failure "PASS printed after a failed lint step" ;;
  *) pass=$((pass + 1)) ;;
esac

# Each stand-in appends the GOFLAGS and CGO_CPPFLAGS it inherits, so the
# receipt shows what every go invocation and the linter saw. uname reports Linux so the test
# step keeps PATH's git instead of resolving xcrun's.
mkdir "$TMP/goflags-tools"
printf '#!/bin/bash\necho Linux\n' >"$TMP/goflags-tools/uname"
cat >"$TMP/goflags-tools/go" <<'STUB'
#!/bin/bash
printf 'go %s|%s|%s\n' "$1" "${GOFLAGS-unset}" "${CGO_CPPFLAGS-unset}" >>"$GOFLAGS_RECORD"
STUB
cat >"$TMP/goflags-tools/golangci-lint" <<'STUB'
#!/bin/bash
printf 'lint|%s|%s\n' "${GOFLAGS-unset}" "${CGO_CPPFLAGS-unset}" >>"$GOFLAGS_RECORD"
STUB
chmod +x "$TMP/goflags-tools/"*
goflags_root_a=$TMP/goflags-a
goflags_root_b=$TMP/goflags\ b
for goflags_root in "$goflags_root_a" "$goflags_root_b"; do
  mkdir -p "$goflags_root/scripts" "$goflags_root/daemon"
  cp "$CHECK" "$goflags_root/scripts/check.sh"
done
run_goflags_check() { # <fixture-root> <env-args...>; sets OUT and RC
  local root=$1
  shift
  rm -f "$TMP/goflags.receipt"
  set +e
  OUT=$(env "$@" PATH="$TMP/goflags-tools:$PATH" \
    GOLANGCI_LINT="$TMP/goflags-tools/golangci-lint" \
    GOFLAGS_RECORD="$TMP/goflags.receipt" \
    "$root/scripts/check.sh" daemon build test vet lint 2>&1)
  RC=$?
  set -e
}
assert_goflags() { # <fixture-root> <expected-goflags> [caller-cppflags]
  local expected flags="$2|${3-unset}" checked
  checked="$2|${3:+$3 }$(checkout_macro "$1")"
  expected=$(printf 'go %s|%s\n' build "$flags" build "$flags" build "$flags" \
    test "$flags" vet "$checked")
  expected+=$'\n'"lint|$checked"
  if [ "$(cat "$TMP/goflags.receipt")" = "$expected" ]; then
    pass=$((pass + 1))
  else
    # Keep check.sh's output, and survive a receipt no stand-in wrote.
    OUT+=$'\n'"receipt: $(cat "$TMP/goflags.receipt" 2>/dev/null || echo missing)"
    report_failure "a daemon step received unexpected GOFLAGS or CGO_CPPFLAGS"
  fi
}

begin_case "daemon steps append -trimpath to a caller's GOFLAGS"
run_goflags_check "$goflags_root_a" GOFLAGS=-p=2
assert_rc 0
assert_goflags "$goflags_root_a" '-p=2 -trimpath'

begin_case "only daemon vet and lint name the checkout in CGO_CPPFLAGS"
for goflags_root in "$goflags_root_a" "$goflags_root_b"; do
  run_goflags_check "$goflags_root" -u GOFLAGS
  assert_rc 0
  assert_goflags "$goflags_root" '-trimpath'
  run_goflags_check "$goflags_root" -u GOFLAGS CGO_CPPFLAGS='-DFIRST -DSECOND'
  assert_rc 0
  assert_goflags "$goflags_root" '-trimpath' '-DFIRST -DSECOND'
done

pinned_bin=$TMP/pinned-bin
mkdir "$pinned_bin"
ln -s "$BASH" "$pinned_bin/bash"
for name in awk basename cat dirname env od sed tr; do
  ln -s "$(command -v "$name")" "$pinned_bin/$name"
done
pinned_root=$TMP/pinned\ root
mkdir -p "$pinned_root/scripts" "$pinned_root/app/scripts" "$pinned_root/.githooks" "$pinned_root/daemon"
cp "$CHECK" "$pinned_root/scripts/check.sh"
cat >"$pinned_bin/go" <<'STUB'
#!/bin/bash
echo "go $1" >>"$TOOL_RECORD"
STUB
chmod +x "$pinned_bin/go"
cat >"$pinned_root/scripts/api-contract-digest.sh" <<'STUB'
echo digest >>"$TOOL_RECORD"
STUB
touch "$pinned_root/app/scripts/app.sh" "$pinned_root/.githooks/hook"
printf 'module x\n\ngo 1.27.4\n' >"$pinned_root/daemon/go.mod"
write_pins() {
  printf '[tools]\nshellcheck = "0.11.0"\ngolangci-lint = "2.15.0"\nvacuum = "0.29.9"\n' >"$pinned_root/mise.toml"
}
write_pins
write_tool() {
  local dir=$1 tool=$2 version=$3 built=${4:-go1.27.4} runs_in=$pinned_root
  [[ $tool != golangci-lint ]] || runs_in+=/daemon
  mkdir -p "$dir"
  cat >"$dir/$tool" <<STUB
#!/bin/bash
[[ \$PWD == "$runs_in" ]] || exit 6
case \$1 in
  --version | version)
    [[ \${MISE_AUTO_INSTALL:-} == 0 ]] || exit 5
    echo "$tool $version asked" >>"\$TOOL_RECORD"
    ;;
  *) echo "$tool $version ran" >>"\$TOOL_RECORD" && exit 0 ;;
esac
case $tool in
  shellcheck) printf 'ShellCheck - shell script analysis tool\nversion: %s\n' "$version" ;;
  vacuum) echo "$version" ;;
  golangci-lint) echo "golangci-lint has version $version built with $built from abc1234 on 2026-10-16T10:51:54Z" ;;
esac
STUB
  chmod +x "$dir/$tool"
}
write_mise() {
  local dir=$1 tools=$2
  mkdir -p "$dir"
  cat >"$dir/mise" <<STUB
#!/bin/bash
echo "mise \$*" >>"\$TOOL_RECORD"
[[ \$PWD == "$pinned_root" ]] || exit 3
case \$1 in
  install) [[ \${MISE_LOCKED:-} == 1 && -z \${MISE_INSTALL_FAILS:-} ]] ;;
  which) [[ -z \${MISE_LOCKED:-} ]] && printf '%s\n' "$tools/\$2" ;;
  *) exit 4 ;;
esac
STUB
  chmod +x "$dir/mise"
}
run_pinned_check() {
  local first_on_path=$1 settings=()
  shift
  while [[ $1 != -- ]]; do settings+=("$1"); shift; done
  shift
  rm -f "$TMP/tool.record"
  set +e
  OUT=$(env -u SHELLCHECK -u GOLANGCI_LINT -u VACUUM -u MISE_LOCKED \
    PATH="${first_on_path:+$first_on_path:}$pinned_bin" TOOL_RECORD="$TMP/tool.record" \
    ${settings[@]+"${settings[@]}"} "$pinned_root/scripts/check.sh" "$@" 2>&1)
  RC=$?
  set -e
}
assert_tool_record() {
  local expected=$1
  if [[ $(cat "$TMP/tool.record" 2>/dev/null) == "$expected" ]]; then
    pass=$((pass + 1))
  else
    OUT+=$'\n'"record: $(cat "$TMP/tool.record" 2>/dev/null || echo missing)"
    report_failure "unexpected tool runs"
  fi
}
assert_no_step_ran() {
  if [[ $OUT != *'== '* ]]; then
    pass=$((pass + 1))
  else
    report_failure "a step ran before the tool check refused"
  fi
}
pinned_steps() {
  case $1 in
    shellcheck) echo scripts syntax shellcheck ;;
    vacuum) echo api digest lint ;;
    golangci-lint) echo daemon build lint ;;
  esac
}
steps_before() {
  case $1 in
    shellcheck) ;;
    vacuum) echo digest ;;
    golangci-lint) printf 'go build\ngo build\ngo build\n' ;;
  esac
}
for pinned in 'shellcheck 0.11.0 0.12.0' 'vacuum 0.29.9 0.30.0' 'golangci-lint 2.15.0 2.14.0'; do
  read -r tool pin other <<<"$pinned"
  write_tool "$TMP/mise tools" "$tool" "$pin"
  write_tool "$TMP/pinned-tools" "$tool" "$pin"
  write_tool "$TMP/other-tools" "$tool" "$other"
done
write_mise "$TMP/mise-bin" "$TMP/mise tools"

begin_case "a wrong shellcheck first on PATH leaves the linting to mise's pinned one"
run_pinned_check "$TMP/other-tools:$TMP/mise-bin" -- scripts shellcheck
assert_rc 0
assert_tool_record $'shellcheck 0.12.0 asked\nmise install shellcheck\nmise which shellcheck\nshellcheck 0.11.0 asked\nshellcheck 0.11.0 ran'

for pinned in 'shellcheck 0.11.0 0.12.0 SHELLCHECK' 'vacuum 0.29.9 0.30.0 VACUUM' \
  'golangci-lint 2.15.0 2.14.0 GOLANGCI_LINT'; do
  read -r tool pin other override <<<"$pinned"
  read -r -a steps <<<"$(pinned_steps "$tool")"
  before=$(steps_before "$tool")
  before+=${before:+$'\n'}

  begin_case "$tool at the pin on PATH runs without mise"
  run_pinned_check "$TMP/pinned-tools:$TMP/mise-bin" -- "${steps[@]}"
  assert_rc 0
  assert_tool_record "$tool $pin asked"$'\n'"$before$tool $pin ran"

  begin_case "mise supplies $tool when PATH has none"
  run_pinned_check "$TMP/mise-bin" -- "${steps[@]}"
  assert_rc 0
  assert_tool_record "mise install $tool"$'\n'"mise which $tool"$'\n'"$tool $pin asked"$'\n'"$before$tool $pin ran"

  begin_case "$tool at another version without mise stops the run before any step"
  run_pinned_check "$TMP/other-tools" -- "${steps[@]}"
  assert_rc 1
  assert_no_step_ran
  assert_tool_record "$tool $other asked"
  assert_contains "needs $tool $pin"
  assert_contains "it is version $other"
  assert_contains 'no mise on PATH'

  begin_case "no $tool and no mise stops the run before any step"
  run_pinned_check '' -- "${steps[@]}"
  assert_rc 1
  assert_no_step_ran
  assert_tool_record ''
  assert_contains "needs $tool $pin"
  assert_contains "no $tool on PATH"

  begin_case "a $override override runs unchecked"
  run_pinned_check "$TMP/mise-bin" "$override=$TMP/other-tools/$tool" -- "${steps[@]}"
  assert_rc 0
  assert_tool_record "$before$tool $other ran"
done

begin_case "a failed mise install stops the run before any step"
run_pinned_check "$TMP/other-tools:$TMP/mise-bin" MISE_INSTALL_FAILS=1 -- scripts syntax shellcheck
assert_rc 1
assert_no_step_ran
assert_tool_record $'shellcheck 0.12.0 asked\nmise install shellcheck'
assert_contains 'mise install shellcheck failed'

begin_case "a mise binary at another version stops the run before any step"
write_mise "$TMP/mise-other" "$TMP/other-tools"
run_pinned_check "$TMP/mise-other" -- scripts syntax shellcheck
assert_rc 1
assert_no_step_ran
assert_contains 'it is version 0.12.0'

begin_case "a mise.toml without the tool's pin stops the run before any step"
printf '[tools]\nvacuum = "0.29.9"\n' >"$pinned_root/mise.toml"
run_pinned_check "$TMP/pinned-tools:$TMP/mise-bin" -- scripts syntax shellcheck
assert_rc 1
assert_no_step_ran
assert_tool_record ''
assert_contains 'pins no shellcheck version'
write_pins

begin_case "daemon lint runs a PATH golangci-lint at the pin built with the module's Go"
for lint in '2.15.0 go1.27.2' 'v2.15.0 go1.27.4' '2.15.0 go1.28.1'; do
  read -r version built <<<"$lint"
  write_tool "$TMP/built-tools" golangci-lint "$version" "$built"
  run_pinned_check "$TMP/built-tools" -- daemon build lint
  assert_rc 0
  assert_tool_record "golangci-lint $version asked"$'\ngo build\ngo build\ngo build\n'"golangci-lint $version ran"
done

begin_case "golangci-lint built with an older Go stops daemon build lint before go build"
write_tool "$TMP/built-tools" golangci-lint 2.15.0 go1.26.5
write_mise "$TMP/mise-old-go" "$TMP/built-tools"
for old_go_path in "$TMP/built-tools" "$TMP/mise-old-go"; do
  run_pinned_check "$old_go_path" -- daemon build lint
  assert_rc 1
  assert_no_step_ran
  assert_contains 'it was built with Go 1.26'
done

begin_case "daemon build without lint skips the tool check"
run_pinned_check '' -- daemon build
assert_rc 0
assert_tool_record $'go build\ngo build\ngo build'

begin_case "mise.toml, mise.lock, and CI pin the same tool releases"
repo=$SCRIPT_DIR/..
workflow_value() { sed -n "s/^ *$2: \"\{0,1\}v\{0,1\}\([^\"]*\)\"\{0,1\}$/\1/p" "$repo/.github/workflows/$1"; }
lock_version() {
  awk -v section="[[tools.$1]]" '/^\[/ { found = $0 == section }
    found && $1 == "version" { gsub(/"/, "", $3); print $3 }' "$repo/mise.lock"
}
lock_sum() {
  awk -v section="[tools.$1.\"platforms.$2\"]" '/^\[/ { found = $0 == section }
    found && $1 == "checksum" { gsub(/"|sha256:/, "", $3); print $3 }' "$repo/mise.lock"
}
assert_same_pin() {
  local what=$1 value
  shift
  for value in "$@"; do
    if [[ -z $value || $value != "$1" ]]; then
      OUT=$(printf "'%s'\n" "$@")
      report_failure "the $what pins are missing or differ"
      return
    fi
  done
  pass=$((pass + 1))
}
for pinned in 'shellcheck scripts-ci.yml SHELLCHECK' 'vacuum api-ci.yml VACUUM' \
  'golangci-lint daemon-ci.yml GOLANGCI_LINT'; do
  read -r tool workflow ci_name <<<"$pinned"
  assert_same_pin "$tool version" "$(sed -n "s/^$tool = \"\(.*\)\"$/\1/p" "$repo/mise.toml")" \
    "$(lock_version "$tool")" "$(workflow_value "$workflow" "${ci_name}_VERSION")"
  if [[ $tool != golangci-lint ]]; then
    assert_same_pin "$tool linux-x64 sha256" "$(lock_sum "$tool" linux-x64)" \
      "$(workflow_value "$workflow" "${ci_name}_SHA256")"
  fi
  for platform in macos-arm64 linux-x64 linux-arm64; do
    if [[ $(lock_sum "$tool" "$platform") =~ ^[0-9a-f]{64}$ ]]; then
      pass=$((pass + 1))
    else
      OUT=$(lock_sum "$tool" "$platform")
      report_failure "mise.lock holds no sha256 for $tool on $platform"
    fi
  done
done

begin_case "daemon vet reads its own cgo file after the checkout that built it is gone"
# Needs a real Go with cgo on and a C compiler; a verification room may have
# no C compiler.
cgo_skip=''
if ! command -v go >/dev/null 2>&1; then
  cgo_skip='no go on PATH'
elif [ "$(go env CGO_ENABLED)" != 1 ]; then
  cgo_skip='cgo is off'
else
  read -r cgo_cc _ <<<"$(go env CC)" || true
  command -v "$cgo_cc" >/dev/null 2>&1 || cgo_skip="no C compiler ($cgo_cc)"
fi
if [ -n "$cgo_skip" ]; then
  echo "  skipped: $cgo_skip"
else
  cgo_root_a=$TMP/cgo-a
  cgo_root_b=$TMP/cgo\ b
  for cgo_root in "$cgo_root_a" "$cgo_root_b"; do
    mkdir -p "$cgo_root/scripts" "$cgo_root/daemon"
    cp "$CHECK" "$cgo_root/scripts/check.sh"
    printf 'module example.com/cgo\n\ngo 1.21\n' >"$cgo_root/daemon/go.mod"
    cat >"$cgo_root/daemon/three.go" <<'GO'
package three

// static int three(void) { return 3; }
import "C"

// Three calls into C.
func Three() int { return int(C.three()) }
GO
  done
  # Build, not vet, in the first checkout: a cached vet result would replay
  # in the second and hide the bug.
  set +e
  OUT=$(cd "$cgo_root_a/daemon" &&
    env GOCACHE="$TMP/cgo-cache" GOFLAGS=-trimpath go build ./... 2>&1)
  RC=$?
  set -e
  assert_rc 0
  mv "$cgo_root_a" "$TMP/cgo-moved"
  set +e
  OUT=$(env -u GOFLAGS GOCACHE="$TMP/cgo-cache" \
    "$cgo_root_b/scripts/check.sh" daemon vet 2>&1)
  RC=$?
  set -e
  assert_rc 0
  assert_contains 'PASS: daemon vet'
fi

begin_case "scripts shellcheck covers scripts, app scripts, and hooks"
stub=$(make_stub shellcheck 0)
SHELLCHECK=$stub run_check scripts shellcheck
assert_rc 0
assert_contains 'PASS: scripts shellcheck'
OUT=$(cat "$stub.args")
assert_contains '/scripts/check.sh'
assert_contains '/app/scripts/generate-api-client.sh'
assert_contains '/.githooks/commit-msg'

app_args_match() { # <stub> <expected>; compares the stub's recorded arguments
  if [ "$(cat "$1.args")" = "$2" ]; then
    pass=$((pass + 1))
  else
    OUT=$(cat "$1.args")
    report_failure "unexpected arguments from $(basename "$1")"
  fi
}
mkdir -p "$TMP/ordinary/scripts" "$TMP/ordinary/app/scripts"
app_root=$(cd "$TMP/ordinary" && pwd)
cp "$CHECK" "$app_root/scripts/check.sh"
cp "$SCRIPT_DIR/../app/scripts/swift-scratch.sh" "$app_root/app/scripts/swift-scratch.sh"
shipped_check=$CHECK
CHECK=$app_root/scripts/check.sh
app_job=$(dirname "$app_root")
xcode_base() {
  printf '%s\n' -project Freeside.xcodeproj -scheme "$1" -destination "$2" \
    -onlyUsePackageVersionsFromResolvedFile -skipPackageUpdates \
    -skipPackagePluginValidation
}
xcode_check_derived_data=$(printf '%s\n' -derivedDataPath "$app_root/app/DerivedData/check")
xcode_room_options=$(printf '%s\n' -derivedDataPath "$app_job/derived-data" \
  -clonedSourcePackagesDirPath "$app_job/source-packages" \
  -disablePackageRepositoryCache -scmProvider system -skipMacroValidation \
  -IDEPackageSupportDisableManifestSandbox=YES \
  -IDEPackageSupportDisablePluginExecutionSandbox=YES)
xcode_settings=$'CODE_SIGNING_ALLOWED=NO\nCOMPILER_INDEX_STORE_ENABLE=NO'
# shellcheck disable=SC2016 # $(inherited) is xcodebuild's, not the shell's
xcode_room_setting='OTHER_SWIFT_FLAGS=$(inherited) -disable-sandbox'
ios_settings=$'ARCHS=arm64\nONLY_ACTIVE_ARCH=YES\nDEBUG_INFORMATION_FORMAT=dwarf\nGCC_GENERATE_DEBUGGING_SYMBOLS=NO'
mac_settings=$'-configuration\nRelease\nARCHS=arm64\nONLY_ACTIVE_ARCH=YES\nSWIFT_OPTIMIZATION_LEVEL=-Onone\nSWIFT_WHOLE_MODULE_OPTIMIZATION=YES'

begin_case "app build-mac and build-ios use worktree DerivedData and app test adds nothing without APP_MACVERIFY"
swift_stub=$(make_stub swift 0)
xcode_stub=$(make_stub xcodebuild 0)
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app test
assert_rc 0
app_args_match "$swift_stub" $'test\n--only-use-versions-from-resolved-file'
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app build-mac
assert_rc 0
app_args_match "$xcode_stub" "$(xcode_base FreesideMac platform=macOS)
$xcode_check_derived_data
$xcode_settings
$mac_settings
build"
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app build-ios
assert_rc 0
app_args_match "$xcode_stub" "$(xcode_base FreesideIOS 'generic/platform=iOS Simulator')
$xcode_check_derived_data
$xcode_settings
$ios_settings
build"

begin_case "APP_MACVERIFY adds exactly the executor flags to app test, build-mac, and build-ios"
PATH="$TMP:$PATH" APP_MACVERIFY=1 run_check app test
assert_rc 0
app_args_match "$swift_stub" $'test\n--only-use-versions-from-resolved-file\n--disable-sandbox'
PATH="$TMP:$PATH" APP_MACVERIFY=1 run_check app build-mac
assert_rc 0
app_args_match "$xcode_stub" "$(xcode_base FreesideMac platform=macOS)
$xcode_room_options
$xcode_settings
$xcode_room_setting
$mac_settings
build"
PATH="$TMP:$PATH" APP_MACVERIFY=1 run_check app build-ios
assert_rc 0
app_args_match "$xcode_stub" "$(xcode_base FreesideIOS 'generic/platform=iOS Simulator')
$xcode_room_options
$xcode_settings
$xcode_room_setting
$ios_settings
build"

begin_case "cordoned worktree app build-mac and build-ios put DerivedData in run/tmp without APP_MACVERIFY"
mkdir -p "$TMP/cordon-runs/run-1/run/worktree/scripts" \
  "$TMP/cordon-runs/run-1/run/worktree/app/scripts" \
  "$TMP/cordon-runs/run-1/run/tmp"
cordon_run=$(cd -P "$TMP/cordon-runs/run-1/run" && pwd -P)
cp "$shipped_check" "$cordon_run/worktree/scripts/check.sh"
cp "$SCRIPT_DIR/../app/scripts/swift-scratch.sh" "$cordon_run/worktree/app/scripts/swift-scratch.sh"
CHECK=$cordon_run/worktree/scripts/check.sh
cordon_derived_data=$(printf '%s\n' -derivedDataPath "$cordon_run/tmp/swift-xcode-derived-data")
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app build-mac
assert_rc 0
app_args_match "$xcode_stub" "$(xcode_base FreesideMac platform=macOS)
$cordon_derived_data
$xcode_settings
$mac_settings
build"
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app build-ios
assert_rc 0
app_args_match "$xcode_stub" "$(xcode_base FreesideIOS 'generic/platform=iOS Simulator')
$cordon_derived_data
$xcode_settings
$ios_settings
build"
rmdir "$cordon_run/tmp"
rm -f "$xcode_stub.args"
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app build-mac
assert_rc 1
assert_contains "swift-scratch: $cordon_run/tmp must be a writable directory"
if [ ! -e "$xcode_stub.args" ]; then
  pass=$((pass + 1))
else
  report_failure "xcodebuild ran without a writable cordoned run/tmp"
fi
CHECK=$app_root/scripts/check.sh
rm -f "$swift_stub" "$swift_stub.args" "$xcode_stub" "$xcode_stub.args"

begin_case "app linux runs only the Linux suites in one swift test call"
swift_stub=$TMP/swift
printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$@" >>"%s.args"\n' "$swift_stub" >"$swift_stub"
chmod +x "$swift_stub"
PATH="$TMP:$PATH" APP_MACVERIFY='' run_check app linux
assert_rc 0
app_args_match "$swift_stub" $'test\n--only-use-versions-from-resolved-file\n--filter\nFreesideAPITests|FreesideModelTests'
rm -f "$swift_stub.args"
PATH="$TMP:$PATH" APP_MACVERIFY=1 run_check app linux
assert_rc 0
app_args_match "$swift_stub" $'test\n--only-use-versions-from-resolved-file\n--disable-sandbox\n--filter\nFreesideAPITests|FreesideModelTests'
rm -f "$swift_stub" "$swift_stub.args"
CHECK=$shipped_check

begin_case "app format covers hand-written Swift and excludes generated sources"
stub=$(make_stub xcrun 0)
PATH="$TMP:$PATH" run_check app format
assert_rc 0
OUT=$(cat "$stub.args")
assert_contains 'Package.swift'
assert_contains 'Sources/FreesideAPI/MockServer.swift'
assert_contains 'Tests/FreesideAPITests/'
assert_contains 'Apps/macOS/'
case $OUT in
  *GeneratedSources*|*--recursive*) report_failure "format includes generated sources or recursive roots" ;;
  *) pass=$((pass + 1)) ;;
esac

# These children use temporary state only, even when the real machine has
# daemon suites running. A deadline keeps failed fixtures from hanging CI.
mkdir "$TMP/local-tests"
{ echo '#!/bin/bash'; echo "$go_env_answer"; } >"$TMP/local-tests/go"
cat >>"$TMP/local-tests/go" <<'STUB'
touch "$RUN.started"
end=$((SECONDS + 30))
while [[ ! -e $RUN.release ]]; do
  ((SECONDS < end)) || exit 1
  sleep .1
done
exit "${GO_RC:-0}"
STUB
printf '#!/bin/bash\necho Linux\n' >"$TMP/local-tests/uname"
chmod +x "$TMP/local-tests/"*
test_path=$TMP/local-tests:$PATH
wait_for() { # <file> [content]; records a failed assertion on timeout
  local end=$((SECONDS + 30))
  until [[ -e $1 ]] && { [[ $# == 1 ]] || grep -q "$2" "$1"; }; do
    if ((SECONDS >= end)); then
      report_failure "timed out waiting for $*"
      return 1
    fi
    sleep .1
  done
}
start_run() { # <name> <limit> <state>; caller takes $! from background call
  exec env RUN="$TMP/$1" DAEMON_TEST_MAX_RUNS="$2" DAEMON_TEST_STATE_DIR="$3" PATH="$test_path" \
    python3 -c 'import os,sys; os.setsid(); os.execvp(sys.argv[1],sys.argv[1:])' \
    "$CHECK" daemon test >"$TMP/$1.log" 2>&1
}

begin_case "one slot queues a run, reports holders, and preserves its exit code"
start_run holder 1 "$TMP/queue" & holder=$!
wait_for "$TMP/holder.started"
GO_RC=42 start_run waiter 1 "$TMP/queue" & waiter=$!
wait_for "$TMP/waiter.log" 'waiting for a slot'
wait_for "$TMP/waiter.log" 'run PID'
[[ ! -e $TMP/waiter.started ]] || report_failure 'queued go started early'
touch "$TMP/holder.release" "$TMP/waiter.release"
wait "$holder"
set +e
wait "$waiter"
RC=$?
set -e
assert_rc 42

begin_case "SIGKILL frees a slot without cleanup"
start_run killed 1 "$TMP/killed-state" & holder=$!
wait_for "$TMP/killed.started"
start_run survivor 1 "$TMP/killed-state" & waiter=$!
wait_for "$TMP/survivor.log" 'waiting for a slot'
kill -KILL -- "-$holder"
wait "$holder" 2>/dev/null || :
wait_for "$TMP/survivor.started"
touch "$TMP/survivor.release"
wait "$waiter"

begin_case "killing the reported holder PID frees its slot"
start_run reported 1 "$TMP/reported-state" & holder=$!
wait_for "$TMP/reported.started"
read -r _ _ holder_pid _ <"$TMP/reported-state/slots/1"
kill -KILL "${holder_pid%:}"
wait "$holder" 2>/dev/null || :
start_run next 1 "$TMP/reported-state" & waiter=$!
wait_for "$TMP/next.started"
touch "$TMP/next.release"
wait "$waiter"
# The accepted single-shell kill leaves go running; end this fixture's group.
kill -KILL -- "-$holder" 2>/dev/null || :

begin_case "an explicit limit of two lets both runs start"
start_run first 2 "$TMP/two" & holder=$!
wait_for "$TMP/first.started"
start_run second 2 "$TMP/two" & waiter=$!
wait_for "$TMP/second.started"
touch "$TMP/first.release" "$TMP/second.release"
wait "$holder"
wait "$waiter"

begin_case "off and CI defaults create no state; local default takes a slot"
touch "$TMP/immediate.release"
RUN=$TMP/immediate PATH=$test_path DAEMON_TEST_STATE_DIR=$TMP/off run_check daemon test
assert_rc 0
[[ ! -e $TMP/off ]] || report_failure 'disabled limit created state'
set +e
OUT=$(env -u DAEMON_TEST_MAX_RUNS CI=true RUN="$TMP/immediate" PATH="$test_path" \
  DAEMON_TEST_STATE_DIR="$TMP/ci" "$CHECK" daemon test 2>&1)
RC=$?
set -e
assert_rc 0
[[ ! -e $TMP/ci ]] || report_failure 'CI default created state'
env -u CI -u DAEMON_TEST_MAX_RUNS RUN="$TMP/immediate" PATH="$test_path" \
  DAEMON_TEST_STATE_DIR="$TMP/default" "$CHECK" daemon test >"$TMP/default.log" 2>&1
[[ -e $TMP/default/slots/1 ]] || report_failure 'local default took no slot'
RUN=$TMP/immediate PATH=$test_path DAEMON_TEST_MAX_RUNS=9223372036854775808 \
  DAEMON_TEST_STATE_DIR=$TMP/large run_check daemon test
assert_rc 0
[[ -e $TMP/large/slots/1 ]] || report_failure 'large valid limit took no slot'

begin_case "the local default queues behind one active run"
start_run default-holder 1 "$TMP/default-limit" & holder=$!
wait_for "$TMP/default-holder.started"
env -u CI -u DAEMON_TEST_MAX_RUNS RUN="$TMP/default-waiter" PATH="$test_path" \
  DAEMON_TEST_STATE_DIR="$TMP/default-limit" "$CHECK" daemon test >"$TMP/default-waiter.log" 2>&1 & waiter=$!
wait_for "$TMP/default-waiter.log" 'waiting for a slot'
[[ ! -e $TMP/default-waiter.started ]] || report_failure 'default exceeded one run'
touch "$TMP/default-holder.release" "$TMP/default-waiter.release"
wait "$holder"
wait "$waiter"

begin_case "malformed limit is a usage error before go runs"
RUN=$TMP/invalid PATH=$test_path DAEMON_TEST_MAX_RUNS=abc run_check daemon test
assert_rc 2
assert_contains 'must be a non-negative integer'
[[ ! -e $TMP/invalid.started ]] || report_failure 'invalid limit ran go'
RUN=$TMP/invalid PATH=$test_path DAEMON_TEST_MAX_RUNS='' run_check daemon test
assert_rc 2

begin_case "unwritable state runs without the limit"
touch "$TMP/not-a-directory"
RUN=$TMP/immediate PATH=$test_path DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/not-a-directory/state run_check daemon test
assert_rc 0
assert_contains 'running without the limit'

begin_case "an orphaned test child does not keep the slot"
{ echo '#!/bin/bash'; echo "$go_env_answer"; } >"$TMP/local-tests/go"
cat >>"$TMP/local-tests/go" <<'STUB'
if [[ ! -e $RUN.child ]]; then
  sleep 30 &
  echo "$!" >"$RUN.child"
fi
STUB
RUN=$TMP/orphan PATH=$test_path DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/orphan-state "$CHECK" daemon test >"$TMP/orphan.log" 2>&1
RUN=$TMP/orphan PATH=$test_path DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/orphan-state "$CHECK" daemon test >"$TMP/orphan-second.log" 2>&1 & waiter=$!
wait_for "$TMP/orphan-second.log" 'PASS: daemon test'
kill "$(cat "$TMP/orphan.child")"
wait "$waiter"

mkdir "$TMP/decoy-tests"
printf '#!/bin/bash\necho Linux\n' >"$TMP/decoy-tests/uname"
printf '#!/bin/bash\necho 10\n' >"$TMP/decoy-tests/getconf"
{ echo '#!/bin/bash'; echo "$go_env_answer"; } >"$TMP/decoy-tests/go"
cat >>"$TMP/decoy-tests/go" <<'STUB'
printf '%s\n' "$@" >"$RUN.args"
printf '%s\n' "${GIT_DIR-unset}" >"$RUN.git-dir"
printf '%s\n' "${GOMAXPROCS-unset}" >"$RUN.gomaxprocs"
printf '%s\n' "${TMPDIR-unset}" >"$RUN.tmpdir"
printf '%s\n' "${HOME-unset}" >"$RUN.home"
printf '%s\n' "${GOCACHE-unset}" "${GOMODCACHE-unset}" "${GOPATH-unset}" "${GOENV-unset}" >"$RUN.go-env"
printf '%s\n' "${MISE_DATA_DIR-unset}" "${MISE_CONFIG_DIR-unset}" >"$RUN.mise"
for scratch in "${TMPDIR-}" "${HOME-}"; do
  [[ $scratch == *.tmp.noindex || $scratch == *.home.noindex ]] || continue
  [[ -d $scratch && -z $(ls -A "$scratch") ]] || exit 5
  # A test its timeout killed leaves read-only directories behind.
  [[ -z ${LEAVE_READ_ONLY:-} ]] ||
    { mkdir -p "$scratch/left/ro" && touch "$scratch/left/ro/f" && chmod 500 "$scratch/left/ro"; } || exit 6
done
# A test that replaced its HOME with a link must lose only the link. rmdir
# removes only the empty slot HOME the loop above checked, never a real one.
if [[ -n ${LINK_HOME:-} ]]; then
  [[ $HOME == */slots/1.home.noindex ]] || exit 7
  { rmdir "$HOME" && ln -s "$LINK_HOME" "$HOME"; } || exit 7
fi
# Go's version-control stamping in a test build runs git status.
git status --porcelain >/dev/null || exit 4
[[ -z ${DECOY_WRITE:-} ]] || git config freeside.decoy touched || exit 3
exit "${GO_RC:-0}"
STUB
chmod +x "$TMP/decoy-tests/"*
decoy_path=$TMP/decoy-tests:$PATH
env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git init -q "$TMP/ambient"
cp -R "$TMP/ambient/.git" "$TMP/ambient-before"
assert_ambient_unchanged() {
  if diff -r "$TMP/ambient-before" "$TMP/ambient/.git" >/dev/null; then
    pass=$((pass + 1))
  else
    report_failure 'the ambient repository changed'
  fi
}

begin_case "tests run under the held slot's decoy GIT_DIR, never the ambient one"
RUN=$TMP/decoy PATH=$decoy_path GIT_DIR=$TMP/ambient/.git DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/decoy-state run_check daemon test
assert_rc 0
[[ $(cat "$TMP/decoy.git-dir") == "$TMP/decoy-state/slots/1.decoy/repo/.git/worktrees/wt" ]] ||
  report_failure "GIT_DIR was $(cat "$TMP/decoy.git-dir")"
[[ ! -e $TMP/decoy-state/slots/1.decoy ]] || report_failure 'the decoy was left behind'
assert_ambient_unchanged

begin_case "global index caches and a relative state directory leave the guard intact"
printf '[core]\n\tuntrackedCache = true\n\tsplitIndex = true\n' >"$TMP/cache.gitconfig"
mkdir "$TMP/relative-cwd"
set +e
OUT=$(cd "$TMP/relative-cwd" && RUN=$TMP/decoy PATH=$decoy_path DAEMON_TEST_MAX_RUNS=1 \
  GIT_CONFIG_GLOBAL=$TMP/cache.gitconfig DAEMON_TEST_STATE_DIR=state "$CHECK" daemon test 2>&1)
RC=$?
set -e
assert_rc 0
[[ $(cat "$TMP/decoy.git-dir") == "$TMP/relative-cwd/state/slots/1.decoy/repo/.git/worktrees/wt" ]] ||
  report_failure "GIT_DIR was $(cat "$TMP/decoy.git-dir")"

begin_case "a write to the decoy fails a passing run and prints the change"
RUN=$TMP/decoy PATH=$decoy_path GIT_DIR=$TMP/ambient/.git DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/decoy-state DECOY_WRITE=1 run_check daemon test
assert_rc 1
assert_contains 'a test wrote to the decoy repository'
assert_contains 'decoy = touched'
assert_ambient_unchanged

begin_case "without a slot the decoy is temporary and a test failure keeps its code"
RUN=$TMP/decoy PATH=$decoy_path DAEMON_TEST_STATE_DIR=$TMP/decoy-off \
  DECOY_WRITE=1 GO_RC=42 run_check daemon test
assert_rc 42
assert_contains 'decoy = touched'
case $(cat "$TMP/decoy.git-dir") in
  */freeside-decoy.*/repo/.git/worktrees/wt) pass=$((pass + 1)) ;;
  *) report_failure "GIT_DIR was $(cat "$TMP/decoy.git-dir")" ;;
esac
[[ ! -e $TMP/decoy-off ]] || report_failure 'a run without a slot created state'

begin_case "without -- the test step still runs every package"
RUN=$TMP/full PATH=$decoy_path run_check daemon test
assert_rc 0
[[ $(cat "$TMP/full.args") == $'test\n-timeout\n30m\n./...' ]] ||
  report_failure "go received $(cat "$TMP/full.args")"
[[ $(tail -1 <<<"$OUT") == 'PASS: daemon test' ]] ||
  report_failure 'a full run named a selection'

begin_case "arguments after -- replace ./... under the held slot's decoy"
RUN=$TMP/narrow PATH=$decoy_path GIT_DIR=$TMP/ambient/.git DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/narrow-state run_check daemon test -- ./internal/domain/... -run 'Test A'
assert_rc 0
[[ $(cat "$TMP/narrow.args") == $'test\n-timeout\n30m\n./internal/domain/...\n-run\nTest A' ]] ||
  report_failure "go received $(cat "$TMP/narrow.args")"
[[ $(cat "$TMP/narrow.git-dir") == "$TMP/narrow-state/slots/1.decoy/repo/.git/worktrees/wt" ]] ||
  report_failure "GIT_DIR was $(cat "$TMP/narrow.git-dir")"
assert_contains 'PASS: daemon test -- ./internal/domain/... -run Test A'
assert_ambient_unchanged

begin_case "a held slot sizes GOMAXPROCS to its share of the cores"
for want in 1:unset 2:5 3:4 9223372036854775808:2; do
  limit=${want%%:*}
  rm -rf "$TMP/procs-state"
  RUN=$TMP/procs PATH=$decoy_path DAEMON_TEST_MAX_RUNS=$limit \
    DAEMON_TEST_STATE_DIR=$TMP/procs-state run_check daemon test
  assert_rc 0
  [[ $(cat "$TMP/procs.gomaxprocs") == "${want#*:}" ]] ||
    report_failure "limit $limit gave GOMAXPROCS $(cat "$TMP/procs.gomaxprocs")"
done
rm -rf "$TMP/procs-state"
RUN=$TMP/procs PATH=$decoy_path DAEMON_TEST_MAX_RUNS=3 GOMAXPROCS=7 \
  DAEMON_TEST_STATE_DIR=$TMP/procs-state run_check daemon test
assert_rc 0
[[ $(cat "$TMP/procs.gomaxprocs") == 7 ]] ||
  report_failure "a caller's GOMAXPROCS became $(cat "$TMP/procs.gomaxprocs")"
mkdir "$TMP/no-cores"
printf '#!/bin/bash\nexit 1\n' >"$TMP/no-cores/getconf"
chmod +x "$TMP/no-cores/getconf"
rm -rf "$TMP/procs-state"
RUN=$TMP/procs PATH=$TMP/no-cores:$decoy_path DAEMON_TEST_MAX_RUNS=2 \
  DAEMON_TEST_STATE_DIR=$TMP/procs-state run_check daemon test
assert_rc 0
[[ $(cat "$TMP/procs.gomaxprocs") == unset ]] ||
  report_failure "a failed core count gave GOMAXPROCS $(cat "$TMP/procs.gomaxprocs")"

begin_case "a held slot gives the tests a per-slot .noindex TMPDIR, removed afterwards"
RUN=$TMP/tmpdir PATH=$decoy_path DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/tmpdir-state run_check daemon test
assert_rc 0
[[ $(cat "$TMP/tmpdir.tmpdir") == "$TMP/tmpdir-state/slots/1.tmp.noindex" ]] ||
  report_failure "TMPDIR was $(cat "$TMP/tmpdir.tmpdir")"
[[ ! -e $TMP/tmpdir-state/slots/1.tmp.noindex ]] || report_failure 'the TMPDIR was left behind'
mkdir -p "$TMP/tmpdir-state/slots/1.tmp.noindex/stale/ro"
touch "$TMP/tmpdir-state/slots/1.tmp.noindex/stale/ro/f"
chmod 500 "$TMP/tmpdir-state/slots/1.tmp.noindex/stale/ro"
RUN=$TMP/tmpdir PATH=$decoy_path DAEMON_TEST_MAX_RUNS=1 LEAVE_READ_ONLY=1 \
  DAEMON_TEST_STATE_DIR=$TMP/tmpdir-state run_check daemon test
assert_rc 0
[[ ! -e $TMP/tmpdir-state/slots/1.tmp.noindex ]] || report_failure 'read-only leftovers survived'
mkdir -p "$TMP/caller-tmp"
RUN=$TMP/tmpdir PATH=$decoy_path TMPDIR=$TMP/caller-tmp DAEMON_TEST_MAX_RUNS=0 \
  DAEMON_TEST_STATE_DIR=$TMP/tmpdir-off run_check daemon test
assert_rc 0
[[ $(cat "$TMP/tmpdir.tmpdir") == "$TMP/caller-tmp" ]] ||
  report_failure "TMPDIR without a slot was $(cat "$TMP/tmpdir.tmpdir")"
[[ ! -e $TMP/tmpdir-off ]] || report_failure 'a run without a slot created state'

# The account home as the user database reports it, which a test that skips
# HOME (user.Current) would find.
case $(uname -s) in
  Darwin) account_home=$(dscl . -read "/Users/$(id -un)" NFSHomeDirectory 2>/dev/null | awk '{print $2}') ;;
  *) account_home=$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6) ;;
esac

begin_case "a held slot gives the tests a per-slot .noindex HOME, removed afterwards"
mkdir -p "$TMP/caller-home"
RUN=$TMP/home PATH=$decoy_path HOME=$TMP/caller-home DAEMON_TEST_MAX_RUNS=1 \
  DAEMON_TEST_STATE_DIR=$TMP/home-state run_check daemon test
assert_rc 0
[[ $(cat "$TMP/home.home") == "$TMP/home-state/slots/1.home.noindex" ]] ||
  report_failure "HOME was $(cat "$TMP/home.home")"
if [[ -z $account_home ]]; then
  report_failure 'neither dscl nor getent reported the account home'
elif [[ $(cat "$TMP/home.home") == "$account_home" ]]; then
  report_failure "HOME was the account home $account_home"
fi
[[ $(cat "$TMP/home.go-env") == "$(printf '%s\n' "$FAKE_GO_ENV/cache" "$FAKE_GO_ENV/modcache" "$FAKE_GO_ENV/path" "$FAKE_GO_ENV/env")" ]] ||
  report_failure "the tests got Go variables $(cat "$TMP/home.go-env")"
[[ $(cat "$TMP/home.mise") == "$(printf '%s\n' "$TMP/caller-home/.local/share/mise" "$TMP/caller-home/.config/mise")" ]] ||
  report_failure "the tests got mise directories $(cat "$TMP/home.mise")"
[[ ! -e $TMP/home-state/slots/1.home.noindex ]] || report_failure 'the HOME was left behind'
RUN=$TMP/home PATH=$decoy_path HOME=$TMP/caller-home DAEMON_TEST_MAX_RUNS=1 \
  XDG_DATA_HOME=$TMP/xdg-data MISE_CONFIG_DIR=$TMP/own-mise-config \
  DAEMON_TEST_STATE_DIR=$TMP/home-state run_check daemon test
assert_rc 0
[[ $(cat "$TMP/home.mise") == "$(printf '%s\n' "$TMP/xdg-data/mise" "$TMP/own-mise-config")" ]] ||
  report_failure "the caller's own mise settings gave $(cat "$TMP/home.mise")"
mkdir -p "$TMP/home-state/slots/1.home.noindex/stale/ro"
touch "$TMP/home-state/slots/1.home.noindex/stale/ro/f"
chmod 500 "$TMP/home-state/slots/1.home.noindex/stale/ro"
RUN=$TMP/home PATH=$decoy_path DAEMON_TEST_MAX_RUNS=1 LEAVE_READ_ONLY=1 \
  DAEMON_TEST_STATE_DIR=$TMP/home-state run_check daemon test
assert_rc 0
[[ ! -e $TMP/home-state/slots/1.home.noindex ]] || report_failure 'read-only leftovers survived'
mkdir -p "$TMP/outside-home/ro"
touch "$TMP/outside-home/ro/f"
chmod 500 "$TMP/outside-home/ro"
RUN=$TMP/home PATH=$decoy_path DAEMON_TEST_MAX_RUNS=1 LINK_HOME=$TMP/outside-home \
  DAEMON_TEST_STATE_DIR=$TMP/home-state run_check daemon test
assert_rc 0
[[ ! -L $TMP/home-state/slots/1.home.noindex && -e $TMP/outside-home/ro/f &&
   $(stat -c %a "$TMP/outside-home/ro" 2>/dev/null || stat -f %Lp "$TMP/outside-home/ro") == 500 ]] ||
  report_failure 'removing a HOME replaced by a link reached its target'
chmod 700 "$TMP/outside-home/ro"

begin_case "a run without a slot or with a live-suite variable keeps the caller's HOME"
RUN=$TMP/home PATH=$decoy_path HOME=$TMP/caller-home DAEMON_TEST_MAX_RUNS=0 \
  DAEMON_TEST_STATE_DIR=$TMP/home-off run_check daemon test
assert_rc 0
[[ $(cat "$TMP/home.home") == "$TMP/caller-home" ]] ||
  report_failure "HOME without a slot was $(cat "$TMP/home.home")"
[[ $(cat "$TMP/home.go-env") == $'unset\nunset\nunset\nunset' ]] ||
  report_failure "a run without a slot got Go variables $(cat "$TMP/home.go-env")"
[[ $(cat "$TMP/home.mise") == $'unset\nunset' ]] ||
  report_failure "a run without a slot got mise directories $(cat "$TMP/home.mise")"
RUN=$TMP/home PATH=$decoy_path HOME=$TMP/caller-home DAEMON_TEST_MAX_RUNS=1 \
  FREESIDE_PUBLISH_LIVE_TEST=1 DAEMON_TEST_STATE_DIR=$TMP/home-live run_check daemon test
assert_rc 0
[[ $(cat "$TMP/home.home") == "$TMP/caller-home" ]] ||
  report_failure "HOME under a live variable was $(cat "$TMP/home.home")"
[[ $(cat "$TMP/home.tmpdir") == "$TMP/home-live/slots/1.tmp.noindex" ]] ||
  report_failure "a live run lost the slot TMPDIR: $(cat "$TMP/home.tmpdir")"
[[ $(cat "$TMP/home.mise") == $'unset\nunset' ]] ||
  report_failure "a live run got mise directories $(cat "$TMP/home.mise")"
RUN=$TMP/home PATH=$decoy_path HOME=$TMP/caller-home DAEMON_TEST_MAX_RUNS=1 \
  FREESIDE_PUBLISH_LIVE_TEST='' DAEMON_TEST_STATE_DIR=$TMP/home-live run_check daemon test
assert_rc 0
[[ $(cat "$TMP/home.home") == "$TMP/home-live/slots/1.home.noindex" ]] ||
  report_failure "an empty live variable kept HOME $(cat "$TMP/home.home")"

begin_case "a failed go env fails a slot-holding run before the tests"
rm -f "$TMP/home.args"
RUN=$TMP/home PATH=$decoy_path DAEMON_TEST_MAX_RUNS=1 GO_ENV_FAIL=1 \
  DAEMON_TEST_STATE_DIR=$TMP/home-state run_check daemon test
assert_rc 1
assert_contains 'go env failed'
[[ ! -e $TMP/home.args ]] || report_failure 'go test ran after go env failed'

# The Darwin stand-ins report Darwin and record each sandbox-exec call's
# arguments, one call per line, before running the command after its -f and
# -D options. SANDBOX_FAIL=nested fails the way a nested sandbox does, and
# SANDBOX_FAIL=other fails another way. CI=true keeps the git shim out.
mkdir "$TMP/darwin-tests"
printf '#!/bin/bash\necho Darwin\n' >"$TMP/darwin-tests/uname"
cat >"$TMP/darwin-tests/sandbox-exec" <<'STUB'
#!/bin/bash
case ${SANDBOX_FAIL:-} in
  nested) echo 'sandbox-exec: sandbox_apply: Operation not permitted' >&2; exit 71 ;;
  other) echo 'sandbox-exec: profile parse error' >&2; exit 65 ;;
esac
printf '%s\n' "$*" >>"$RUN.sandbox"
while [[ $1 == -f || $1 == -D ]]; do shift 2; done
exec "$@"
STUB
chmod +x "$TMP/darwin-tests/"*
darwin_path=$TMP/darwin-tests:$decoy_path
run_darwin() { # <name> <env-args...>; a slot-holding test run on the Darwin stand-ins
  rm -f "$TMP/$1.sandbox" "$TMP/$1.args"
  set +e
  OUT=$(env CI=true RUN="$TMP/$1" PATH="$darwin_path" HOME="$TMP/caller-home" DAEMON_TEST_MAX_RUNS=1 \
    DAEMON_TEST_STATE_DIR="$TMP/$1-state" "${@:2}" "$CHECK" daemon test 2>&1)
  RC=$?
  set -e
}
assert_unsandboxed() { # <name>; go test ran, and not under sandbox-exec
  if [[ ! -e $TMP/$1.sandbox && $(cat "$TMP/$1.args" 2>/dev/null) == $'test\n-timeout\n30m\n./...' ]]; then
    pass=$((pass + 1))
  else
    report_failure "expected go test without the sandbox; sandbox calls: $(cat "$TMP/$1.sandbox" 2>/dev/null)"
  fi
}

begin_case "on macOS a slot run starts go test under the profile with resolved paths"
mkdir -p "$TMP/sandbox-real" "$TMP/caller-home"
ln -s "$TMP/sandbox-real" "$TMP/sandbox-link"
run_darwin sandbox DAEMON_TEST_STATE_DIR="$TMP/sandbox-link/state"
assert_rc 0
slots=$(cd "$TMP/sandbox-real" && pwd -P)/state/slots
resolved_env=$(cd "$FAKE_GO_ENV" && pwd -P)
prefix="-f $(dirname "$SCRIPT_DIR")/scripts/daemon-test.sb -D REAL_HOME=$(cd "$TMP/caller-home" && pwd -P)"
prefix+=" -D GOCACHE=$resolved_env/cache -D GOMODCACHE=$resolved_env/modcache"
prefix+=" -D SLOT_HOME=$slots/1.home.noindex -D SLOT_TMP=$slots/1.tmp.noindex -D SLOT_DECOY=$slots/1.decoy"
[[ $(cat "$TMP/sandbox.sandbox") == "$prefix /usr/bin/true"$'\n'"$prefix go test -timeout 30m ./..." ]] ||
  report_failure "sandbox-exec received: $(cat "$TMP/sandbox.sandbox")"
[[ $(cat "$TMP/sandbox.args") == $'test\n-timeout\n30m\n./...' ]] ||
  report_failure "go received $(cat "$TMP/sandbox.args")"
[[ $(cat "$TMP/sandbox.home") == "$TMP/sandbox-link/state/slots/1.home.noindex" ]] ||
  report_failure "HOME was $(cat "$TMP/sandbox.home")"

begin_case "Linux, no slot, and DAEMON_TEST_SANDBOX=0 run without the sandbox"
run_darwin sandbox-linux PATH="$decoy_path"
assert_rc 0
assert_unsandboxed sandbox-linux
run_darwin sandbox-off DAEMON_TEST_MAX_RUNS=0
assert_rc 0
assert_unsandboxed sandbox-off
run_darwin sandbox-zero DAEMON_TEST_SANDBOX=0
assert_rc 0
assert_unsandboxed sandbox-zero
[[ $(cat "$TMP/sandbox-zero.home") == "$TMP/sandbox-zero-state/slots/1.home.noindex" ]] ||
  report_failure "DAEMON_TEST_SANDBOX=0 changed HOME to $(cat "$TMP/sandbox-zero.home")"

begin_case "inside an enclosing sandbox the run goes on without check.sh's own"
run_darwin sandbox-nested SANDBOX_FAIL=nested
assert_rc 0
assert_contains "already inside a sandbox; running the tests without check.sh's own"
assert_unsandboxed sandbox-nested

begin_case "any other failure to apply the sandbox fails the step before the tests"
run_darwin sandbox-broken SANDBOX_FAIL=other
assert_rc 1
assert_contains 'cannot apply the test sandbox'
[[ ! -e $TMP/sandbox-broken.args ]] || report_failure 'go test ran after the sandbox failed'

begin_case "a DAEMON_TEST_SANDBOX other than 0 or 1 is a usage error before go runs"
for value in 2 ''; do
  run_darwin sandbox-usage DAEMON_TEST_SANDBOX="$value"
  assert_rc 2
  assert_contains 'DAEMON_TEST_SANDBOX must be 0 or 1'
  [[ ! -e $TMP/sandbox-usage.args ]] || report_failure "go ran with DAEMON_TEST_SANDBOX='$value'"
done

# One case applies the real profile: the test child must fail to create a
# file under the account home and succeed under its slot HOME.
if [[ $(uname -s) == Darwin && -n $account_home ]] &&
    sandbox-exec -p '(version 1) (allow default)' /usr/bin/true 2>/dev/null; then
  begin_case "the real sandbox refuses a write to the account home and allows the slot HOME"
  mkdir "$TMP/real-sandbox"
  { echo '#!/bin/bash'; echo "$go_env_answer"; } >"$TMP/real-sandbox/go"
  cat >>"$TMP/real-sandbox/go" <<'STUB'
if touch "$ACCOUNT_HOME/.freeside-sandbox-probe.$PROBE_ID" 2>/dev/null; then
  echo account-home-written >>"$RUN.real"
fi
touch "$HOME/probe" && echo slot-home-written >>"$RUN.real"
STUB
  chmod +x "$TMP/real-sandbox/go"
  rm -f "$TMP/real.real"
  # The caller's HOME is the account home here, so the profile's REAL_HOME
  # rule is the one under test, not only its broader /Users rule.
  RUN=$TMP/real PATH=$TMP/real-sandbox:$PATH CI=true ACCOUNT_HOME=$account_home PROBE_ID=$$ \
    HOME=$account_home DAEMON_TEST_MAX_RUNS=1 DAEMON_TEST_STATE_DIR=$TMP/real-state run_check daemon test
  # In case the sandbox didn't hold, take back the one file the probe names.
  rm -f "$account_home/.freeside-sandbox-probe.$$"
  assert_rc 0
  assert_contains 'sandbox-exec -f'
  [[ $(cat "$TMP/real.real" 2>/dev/null) == slot-home-written ]] ||
    report_failure "the real sandbox gave: $(cat "$TMP/real.real" 2>/dev/null)"
else
  echo 'skip: the real sandbox case needs macOS where sandbox-exec can be applied'
fi

begin_case "a misplaced or empty -- is a usage error before go runs"
for args in 'daemon test --' 'daemon build test -- ./x' \
    'daemon test build -- ./x' 'api lint -- ./x'; do
  rm -f "$TMP/usage.args"
  # shellcheck disable=SC2086 # deliberate word split of each argument list
  RUN=$TMP/usage PATH=$decoy_path run_check $args
  assert_rc 2
  assert_contains "'--' must follow 'daemon test'"
  [[ ! -e $TMP/usage.args ]] || report_failure "go ran for: $args"
done

if [[ -x /usr/bin/git ]]; then
  begin_case "macOS shim uses a stable git prefix and later steps keep PATH"
  mkdir -p "$TMP/git-tools" "$TMP/prefix/bin" "$TMP/prefix/libexec/git-core"
  # Only --exec-path is faked: the test step's decoy repository needs git.
  cat >"$TMP/prefix/bin/git" <<'STUB'
#!/bin/bash
[[ $1 == --exec-path ]] || exec /usr/bin/git "$@"
echo "${0%/bin/git}/libexec/git-core"
STUB
  cp "$TMP/prefix/bin/git" "$TMP/prefix/libexec/git-core/git"
  printf '#!/bin/bash\necho Darwin\n' >"$TMP/git-tools/uname"
  printf '#!/bin/bash\necho "%s/prefix/bin/git"\n' "$TMP" >"$TMP/git-tools/xcrun"
  # Its slot-holding case runs under a sandbox; Linux has no sandbox-exec.
  cat >"$TMP/git-tools/sandbox-exec" <<'STUB'
#!/bin/bash
while [[ $1 == -f || $1 == -D ]]; do shift 2; done
exec "$@"
STUB
  { echo '#!/bin/bash'; echo "$go_env_answer"; } >"$TMP/git-tools/go"
  cat >>"$TMP/git-tools/go" <<STUB
command -v git >>"$TMP/git-paths"
printf '%s\n' "\$PATH" >"$TMP/git-environment"
printf '%s\n' "\$GOFLAGS" "\$GOMAXPROCS" "\$GOGC" "\$GOMEMLIMIT" >"$TMP/go-limits"
printf '%s\n' "\$@" >"$TMP/git-args"
STUB
  chmod +x "$TMP/git-tools/"* "$TMP/prefix/bin/git" "$TMP/prefix/libexec/git-core/git"
  git_path=$TMP/git-tools:/usr/bin:/bin
  CI='' PATH=$git_path run_check daemon test vet
  assert_rc 0
  expected=$DAEMON_TEST_STATE_DIR/git$TMP/prefix/bin/git
  OUT=$(cat "$TMP/git-paths")
  [[ $OUT == "$expected"$'\n/usr/bin/git' ]] || report_failure 'git PATH leaked to vet'
  CI='' PATH=$git_path run_check daemon test
  assert_rc 0
  [[ $(tail -1 "$TMP/git-paths") == "$expected" ]] || report_failure 'git path changed across runs'

  begin_case "only the test step drops the cordon launch tools from PATH"
  mkdir -p "$TMP/run/tmp" "$TMP/run/tools" "$TMP/run/mise-state"
  cp "$TMP/git-tools/go" "$TMP/run/tools/freeside-commit-plan"
  launch_path=$TMP/run/tools:$git_path
  CI='' DAEMON_VERIFY=1 PATH=$launch_path TMPDIR=$TMP/run/tmp MISE_STATE_DIR=$TMP/run/mise-state run_check daemon test
  assert_rc 0
  [[ $(cat "$TMP/git-environment") == "${expected%/git}:$git_path" ]] || report_failure 'unstable test PATH'
  [[ $(head -3 "$TMP/go-limits") == $'-p=4 -trimpath\n8\n200' ]] || report_failure 'unexpected cordon limits'
  CI='' DAEMON_VERIFY=1 PATH=$launch_path TMPDIR=$TMP/run/tmp MISE_STATE_DIR=$TMP/run/mise-state run_check daemon vet
  assert_rc 0
  [[ $(cat "$TMP/git-environment") == "$launch_path" ]] || report_failure 'vet lost the launch tools'
  CI='' DAEMON_VERIFY=1 PATH=$launch_path TMPDIR=$TMP/run/tmp MISE_STATE_DIR=$TMP/unrelated run_check daemon test
  assert_rc 0
  [[ $(cat "$TMP/git-environment") == "${expected%/git}:$launch_path" ]] || report_failure 'removed unrelated tools'
  [[ $(head -1 "$TMP/go-limits") == '-p=2 -trimpath' && $(tail -1 "$TMP/go-limits") == 768MiB ]] ||
    report_failure 'lost container limits'

  begin_case "CI keeps the git shim and creates no default state"
  set +e
  OUT=$(env -u DAEMON_TEST_MAX_RUNS CI=true PATH="$git_path" \
    DAEMON_TEST_STATE_DIR="$TMP/ci-git" "$CHECK" daemon test 2>&1)
  RC=$?
  set -e
  assert_rc 0
  if [[ $(cat "$TMP/git-environment") == "$git_path" &&
      $(tail -1 "$TMP/git-paths") == /usr/bin/git ]]; then
    pass=$((pass + 1))
  else
    report_failure 'CI changed git PATH'
  fi
  if [[ $(cat "$TMP/git-args") == $'test\n-timeout\n30m\n./...' ]]; then
    pass=$((pass + 1))
  else
    report_failure 'CI changed the test command'
  fi
  if [[ ! -e $TMP/ci-git ]]; then
    pass=$((pass + 1))
  else
    report_failure 'CI git setup created state'
  fi
  CI=true PATH=$git_path DAEMON_TEST_MAX_RUNS=1 \
    DAEMON_TEST_STATE_DIR=$TMP/ci-git-limit run_check daemon test
  assert_rc 0
  if [[ -e $TMP/ci-git-limit/slots/1 && ! -e $TMP/ci-git-limit/git &&
      $(cat "$TMP/git-environment") == "$git_path" ]]; then
    pass=$((pass + 1))
  else
    report_failure 'explicit CI limit failed to preserve git PATH and take a slot'
  fi

  begin_case "another git first, Linux, and failed xcrun keep PATH"
  cp "$TMP/prefix/bin/git" "$TMP/git-tools/git"
  CI='' PATH=$git_path run_check daemon test
  assert_rc 0
  [[ $(tail -1 "$TMP/git-paths") == "$TMP/git-tools/git" ]] || report_failure 'other git replaced'
  rm "$TMP/git-tools/git"
  printf '#!/bin/bash\necho Linux\n' >"$TMP/git-tools/uname"
  CI='' PATH=$git_path run_check daemon test
  assert_rc 0
  [[ $(tail -1 "$TMP/git-paths") == /usr/bin/git ]] || report_failure 'Linux PATH changed'
  printf '#!/bin/bash\necho Darwin\n' >"$TMP/git-tools/uname"
  for response in 'exit 1' 'echo /missing/bin/git'; do
    printf '#!/bin/bash\n%s\n' "$response" >"$TMP/git-tools/xcrun"
    CI='' PATH=$git_path run_check daemon test
    assert_rc 0
    [[ $(tail -1 "$TMP/git-paths") == /usr/bin/git ]] || report_failure 'bad xcrun changed PATH'
  done
else
  echo 'skip: git PATH fixtures require /usr/bin/git'
fi

mkdir "$TMP/partition-tests"
printf '#!/bin/bash\necho Linux\n' >"$TMP/partition-tests/uname"
cat >"$TMP/partition-tests/go" <<'STUB'
#!/usr/bin/env python3
import json, os, signal, subprocess, sys, time
args = sys.argv[1:]
if args[:1] == ['env']:
    root = os.environ['FAKE_GO_ENV']
    print('\n'.join(root + '/' + name for name in ('cache', 'modcache', 'path', 'env')))
    sys.exit(0)
integration = 'module/internal/integration'
families = ['TestFixtureA', 'TestFixtureB', 'TestFixtureC', 'TestFixtureD']
with open(os.environ['RUN'] + '.record', 'a') as record:
    ignored = signal.getsignal(signal.SIGINT) == signal.SIG_IGN
    record.write('\t'.join([' '.join(args), os.environ.get('GIT_DIR', 'unset'),
                            os.environ.get('GOFLAGS', 'unset'),
                            'sigint-ignored' if ignored else 'sigint-default']) + '\n')
if args == ['list', './...']:
    print('\n'.join(['module/a', integration, 'module/b']))
    sys.exit(0)
if '-list' in args:
    if os.environ.get('PARTITION_LIST') == 'fail':
        print(json.dumps({'ImportPath': integration, 'Action': 'build-output',
                          'Output': 'integration_test.go:7: undefined: fixtureThing\n'}))
        sys.exit(1)
    for name in families:
        print(json.dumps({'Package': integration, 'Action': 'output', 'Output': name + '\n'}))
    print(json.dumps({'Package': integration, 'Action': 'pass'}))
    sys.exit(0)
# Go's version-control stamping in a test build runs git status. Only a test
# step runs under the decoy; a build step outside a checkout has no repository
# to stamp from (#3013).
if args[0] == 'test':
    subprocess.run(['git', 'status', '--porcelain'], stdout=subprocess.DEVNULL, check=True)
if '-run' not in args:
    print('ok\t' + ' '.join(args[1:]))
    sys.exit(int(os.environ.get('REST_RC', '0')))
pattern = args[args.index('-run') + 1]
time.sleep(float(os.environ.get('PARTITION_SLEEP', '0')))
if os.environ.get('DECOY_WRITE'):
    subprocess.run(['git', 'config', 'freeside.decoy', 'touched'], check=True)
print('partition output for ' + pattern)
if os.environ.get('PARTITION_FAIL', '-') in pattern:
    print('--- FAIL: ' + os.environ['PARTITION_FAIL'])
    sys.exit(42)
print('ok\t' + integration)
STUB
chmod +x "$TMP/partition-tests/"*
partition_path=$TMP/partition-tests:$PATH
run_partitioned() { # <name> <env-args...>; full run under one slot, default count
  rm -f "$TMP/$1.record"
  set +e
  OUT=$(env -u DAEMON_TEST_INTEGRATION_PARTITIONS RUN="$TMP/$1" PATH="$partition_path" \
    GIT_DIR="$TMP/ambient/.git" DAEMON_TEST_MAX_RUNS=1 \
    DAEMON_TEST_STATE_DIR="$TMP/$1-state" "${@:2}" "$CHECK" daemon test 2>&1)
  RC=$?
  set -e
}
record_count() { # <name> <grep-pattern>; prints how many recorded calls match
  grep -c -e "$2" "$TMP/$1.record" || true
}
assert_no_pass() {
  case $OUT in
    *'PASS: daemon'*) report_failure 'PASS printed after a failed run' ;;
    *) pass=$((pass + 1)) ;;
  esac
}

begin_case "a full run tests integration as three partitions beside the other packages"
run_partitioned partitioned
assert_rc 0
partition_decoy=$TMP/partitioned-state/slots/1.decoy/repo/.git/worktrees/wt
[[ $(record_count partitioned $'^test -timeout 30m module/a module/b\t') == 1 ]] ||
  report_failure 'the other packages did not run once together'
[[ $(record_count partitioned $'^test -timeout 30m -run ^(.*)$ module/internal/integration\t') == 3 ]] ||
  report_failure 'integration did not run as three partitions'
[[ $(cut -f1 "$TMP/partitioned.record" | grep -c '^test -timeout 30m -run' | tr -d ' ') == \
  $(cut -f1 "$TMP/partitioned.record" | grep '^test -timeout 30m -run' | sort -u | wc -l | tr -d ' ') ]] ||
  report_failure 'two partitions ran the same pattern'
[[ $(cut -f2 "$TMP/partitioned.record" | sort -u) == "$partition_decoy" ]] ||
  report_failure "a go call saw another GIT_DIR: $(cut -f2 "$TMP/partitioned.record" | sort -u)"
# Background commands start with SIGINT ignored; Ctrl-C must still end them.
# Discovery runs in the foreground and keeps whatever check.sh inherited.
[[ $(grep -e '^test -timeout 30m module/' -e '^test -timeout 30m -run' "$TMP/partitioned.record" | cut -f4 | sort -u) == sigint-default ]] ||
  report_failure 'a go call started with SIGINT ignored, so Ctrl-C would orphan it'
[[ $(grep '^== .* partition ' <<<"$OUT") == "$(printf '== module/internal/integration partition %s/3\n' 1 2 3)" ]] ||
  report_failure 'partition output was not printed in partition order'
assert_contains $'partition 1/3\npartition output for ^('
[[ $(tail -1 <<<"$OUT") == 'PASS: daemon test' ]] || report_failure 'a full run named a selection'
assert_ambient_unchanged

begin_case "a partitioned run hands every go call -trimpath, discovery included"
run_partitioned partitioned-flags GOFLAGS=-p=2
assert_rc 0
[[ $(cut -f3 "$TMP/partitioned-flags.record" | sort -u) == '-p=2 -trimpath' ]] ||
  report_failure "a go call saw GOFLAGS $(cut -f3 "$TMP/partitioned-flags.record" | sort -u)"
[[ $(record_count partitioned-flags $'^list ./...\t') == 1 &&
   $(record_count partitioned-flags $'^test -json -list . module/internal/integration\t') == 1 ]] ||
  report_failure 'discovery did not run once'

begin_case "a failing partition fails the step with its code and its whole output"
run_partitioned partition-fail PARTITION_FAIL=TestFixtureB
assert_rc 42
assert_contains '--- FAIL: TestFixtureB'
assert_no_pass
[[ $(record_count partition-fail $'^test -timeout 30m -run') == 3 ]] ||
  report_failure 'a failing partition stopped the others'

begin_case "the first failing invocation in launch order sets the code"
run_partitioned partition-first PARTITION_FAIL=TestFixtureB REST_RC=5
assert_rc 5

begin_case "a partition's write to the decoy fails the step after every invocation"
run_partitioned partition-decoy DECOY_WRITE=1
assert_rc 1
assert_contains 'a test wrote to the decoy repository'
assert_contains 'partition 3/3'
assert_no_pass
assert_ambient_unchanged

begin_case "a failed discovery prints Go's build output and tests nothing"
run_partitioned partition-list PARTITION_LIST=fail
assert_rc 1
assert_contains 'integration_test.go:7: undefined: fixtureThing'
assert_no_pass
[[ $(record_count partition-list '^test -json -list') == 1 &&
   $(record_count partition-list '^test -[rt]\|^test module') == 0 ]] ||
  report_failure 'a package was tested after discovery failed'

begin_case "a partition count that is not a positive integer fails before go runs"
for value in 0 abc '' -1 '1 2'; do
  run_partitioned partition-usage DAEMON_TEST_INTEGRATION_PARTITIONS="$value"
  assert_rc 2
  assert_contains 'DAEMON_TEST_INTEGRATION_PARTITIONS must be a positive integer'
  [[ ! -e $TMP/partition-usage.record ]] || report_failure "go ran with count '$value'"
done

begin_case "a bad partition count stops a full daemon check before go build runs"
rm -f "$TMP/partition-usage.record"
RUN=$TMP/partition-usage PATH=$partition_path DAEMON_TEST_INTEGRATION_PARTITIONS=abc \
  run_check daemon build test
assert_rc 2
assert_contains 'DAEMON_TEST_INTEGRATION_PARTITIONS must be a positive integer'
[[ ! -e $TMP/partition-usage.record ]] || report_failure 'go ran before the count was checked'
RUN=$TMP/partition-usage PATH=$partition_path DAEMON_TEST_INTEGRATION_PARTITIONS=abc \
  run_check daemon build
assert_rc 0
[[ $(cut -f1 "$TMP/partition-usage.record") == $'build ./...\nbuild -o /dev/null ./cmd/freeside-export\nbuild -o /dev/null ./cmd/freeside-commit-plan' ]] ||
  report_failure "a step without test checked the count: $(cut -f1 "$TMP/partition-usage.record")"

begin_case "DAEMON_BUILD_NATIVE_ONLY limits daemon build to this host's build"
for value in 1 ''; do
  rm -f "$TMP/native-only.record"
  RUN=$TMP/native-only PATH=$partition_path DAEMON_BUILD_NATIVE_ONLY=$value run_check daemon build
  assert_rc 0
  want='build ./...'
  [[ -n $value ]] || want+=$'\nbuild -o /dev/null ./cmd/freeside-export\nbuild -o /dev/null ./cmd/freeside-commit-plan'
  [[ $(cut -f1 "$TMP/native-only.record") == "$want" ]] ||
    report_failure "with '$value' go received $(cut -f1 "$TMP/native-only.record")"
done

begin_case "a partition count of 1 runs go test ./... whole without discovery"
run_partitioned partition-whole DAEMON_TEST_INTEGRATION_PARTITIONS=001
assert_rc 0
[[ $(cut -f1 "$TMP/partition-whole.record") == 'test -timeout 30m ./...' ]] ||
  report_failure "go received $(cut -f1 "$TMP/partition-whole.record")"

begin_case "a slot under a limit above 1 runs whole unless the count is set"
run_partitioned partition-share DAEMON_TEST_MAX_RUNS=2
assert_rc 0
[[ $(cut -f1 "$TMP/partition-share.record") == 'test -timeout 30m ./...' ]] ||
  report_failure "a shared slot sent go $(cut -f1 "$TMP/partition-share.record")"
run_partitioned partition-share-set DAEMON_TEST_MAX_RUNS=2 DAEMON_TEST_INTEGRATION_PARTITIONS=3
assert_rc 0
[[ $(record_count partition-share-set $'^test -timeout 30m -run ') == 3 ]] ||
  report_failure 'an explicit count under a shared slot did not partition'

begin_case "arguments after -- run whole under the default partition count"
rm -f "$TMP/partition-narrow.record"
RUN=$TMP/partition-narrow PATH=$partition_path DAEMON_TEST_INTEGRATION_PARTITIONS=abc \
  run_check daemon test -- ./internal/integration/...
assert_rc 0
[[ $(cut -f1 "$TMP/partition-narrow.record") == 'test -timeout 30m ./internal/integration/...' ]] ||
  report_failure "go received $(cut -f1 "$TMP/partition-narrow.record")"

mkdir "$TMP/heartbeat-tests"
{ echo '#!/bin/bash'; echo "$go_env_answer"; } >"$TMP/heartbeat-tests/go"
cat >>"$TMP/heartbeat-tests/go" <<'STUB'
sleep "$GO_SLEEP"
echo '--- FAIL: TestSilentPackage'
python3 -c 'import time; print(time.time())' >"$GO_END"
exit "${GO_RC:-0}"
STUB
printf '#!/bin/bash\necho Linux\n' >"$TMP/heartbeat-tests/uname"
chmod +x "$TMP/heartbeat-tests/"*

begin_case "a silent package gets a heartbeat, keeps its failure, and leaves no process behind"
set +e
env PATH="$TMP/heartbeat-tests:$PATH" DAEMON_TEST_HEARTBEAT_SECONDS=4 GO_SLEEP=4.5 GO_RC=42 \
  GO_END="$TMP/heartbeat.go-end" \
  python3 -c 'import os,sys; os.setsid(); os.execvp(sys.argv[1],sys.argv[1:])' \
  "$CHECK" daemon test >"$TMP/heartbeat.log" 2>&1 &
heartbeat_group=$!
wait "$heartbeat_group"
RC=$?
set -e
heartbeat_lag=$(python3 -c 'import sys, time; print(round(time.time() - float(open(sys.argv[1]).read()), 1))' \
  "$TMP/heartbeat.go-end") || heartbeat_lag=unknown
heartbeat_deadline=$((SECONDS + 2))
while kill -0 -- "-$heartbeat_group" 2>/dev/null && ((SECONDS < heartbeat_deadline)); do sleep .1; done
OUT=$(cat "$TMP/heartbeat.log")
assert_rc 42
assert_contains 'daemon test: still running after '
assert_contains '--- FAIL: TestSilentPackage'
assert_no_pass
python3 -c 'import sys; sys.exit(float(sys.argv[1]) >= 2)' "$heartbeat_lag" ||
  report_failure "the step ended ${heartbeat_lag}s after go test; the heartbeat held it open"
if kill -0 -- "-$heartbeat_group" 2>/dev/null; then
  report_failure 'a process of the step outlived it'
  kill -KILL -- "-$heartbeat_group" 2>/dev/null || :
fi

begin_case "a partitioned run prints a heartbeat while its partitions run"
run_partitioned partition-heartbeat PARTITION_SLEEP=2 DAEMON_TEST_HEARTBEAT_SECONDS=1
assert_rc 0
[[ $(grep -m1 -e '^daemon test: still running' -e '^== .* partition ' <<<"$OUT") == 'daemon test: still running'* ]] ||
  report_failure 'no heartbeat came before the partition output'
[[ $(grep '^== .* partition ' <<<"$OUT") == "$(printf '== module/internal/integration partition %s/3\n' 1 2 3)" ]] ||
  report_failure 'partition output was not printed in partition order'

begin_case "a heartbeat interval that is not a positive integer fails before go runs"
for value in 0 abc '' -1 '1 2'; do
  run_partitioned heartbeat-usage DAEMON_TEST_HEARTBEAT_SECONDS="$value"
  assert_rc 2
  assert_contains 'DAEMON_TEST_HEARTBEAT_SECONDS must be a positive integer'
  [[ ! -e $TMP/heartbeat-usage.record ]] || report_failure "go ran with interval '$value'"
done
rm -f "$TMP/heartbeat-usage.record"
RUN=$TMP/heartbeat-usage PATH=$partition_path DAEMON_TEST_HEARTBEAT_SECONDS=abc \
  run_check daemon build test
assert_rc 2
[[ ! -e $TMP/heartbeat-usage.record ]] || report_failure 'go build ran before the interval was checked'

begin_case "on macOS a partitioned run starts every go test under the profile, discovery outside"
run_partitioned sandbox-partitioned CI=true PATH="$TMP/darwin-tests:$partition_path"
assert_rc 0
[[ $(grep -c ' go test -timeout 30m ' "$TMP/sandbox-partitioned.sandbox") == 4 &&
   $(grep -c -e ' go list' -e ' go test -json' "$TMP/sandbox-partitioned.sandbox") == 0 ]] ||
  report_failure "sandbox-exec received: $(cat "$TMP/sandbox-partitioned.sandbox")"
[[ $(record_count sandbox-partitioned $'^list ./...\t') == 1 &&
   $(record_count sandbox-partitioned '^test -timeout 30m') == 4 ]] ||
  report_failure 'the partitioned run did not reach go'

begin_case "partial and empty shard configuration fail before go runs"
DAEMON_TEST_SHARD_KIND='' run_check daemon test
assert_rc 2
DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
assert_rc 2
DAEMON_TEST_SHARD_KIND=rest DAEMON_TEST_SHARD_INDEX=1 DAEMON_TEST_SHARD_COUNT=1 \
  DAEMON_TEST_INTEGRATION_SHARDS=0 DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
assert_rc 2
DAEMON_TEST_SHARD_KIND=macos DAEMON_TEST_SHARD_INDEX=1 DAEMON_TEST_SHARD_COUNT=1 \
  DAEMON_TEST_INTEGRATION_SHARDS=3 DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
assert_rc 2

begin_case "complete shard configuration dispatches through the existing wrapper"
stub=$(make_stub python3 0)
PATH="$TMP:$PATH" DAEMON_TEST_SHARD_KIND=integration DAEMON_TEST_SHARD_INDEX=2 \
  DAEMON_TEST_SHARD_COUNT=3 DAEMON_TEST_INTEGRATION_SHARDS=3 \
  DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
assert_rc 0
OUT=$(cat "$stub.args")
assert_contains $'scripts/daemon-test-shards.py\nrun\n--kind\nintegration\n--index\n2\n--count\n3'
assert_contains $'--integration-count\n3\n--evidence-dir'
case $OUT in
  *-timeout*) report_failure 'the shard wrapper received -timeout' ;;
  *) pass=$((pass + 1)) ;;
esac
PATH="$TMP:$PATH" DAEMON_TEST_SHARD_KIND=darwin DAEMON_TEST_SHARD_INDEX=1 \
  DAEMON_TEST_SHARD_COUNT=1 DAEMON_TEST_INTEGRATION_SHARDS=3 \
  DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
assert_rc 0
OUT=$(cat "$stub.args")
assert_contains $'scripts/daemon-test-shards.py\nrun\n--kind\ndarwin\n--index\n1\n--count\n1'
for kind in freesided store engine publish daemoncompose signet-cordon; do
  PATH="$TMP:$PATH" DAEMON_TEST_SHARD_KIND=$kind DAEMON_TEST_SHARD_INDEX=1 \
    DAEMON_TEST_SHARD_COUNT=1 DAEMON_TEST_INTEGRATION_SHARDS=3 \
    DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
  assert_rc 0
  OUT=$(cat "$stub.args")
  assert_contains $'scripts/daemon-test-shards.py\nrun\n--kind\n'"$kind"$'\n--index\n1\n--count\n1'
done

begin_case "shard runs ignore the integration partition count"
rm -f "$stub.args"
PATH="$TMP:$PATH" DAEMON_TEST_INTEGRATION_PARTITIONS=abc DAEMON_TEST_SHARD_KIND=rest \
  DAEMON_TEST_SHARD_INDEX=1 DAEMON_TEST_SHARD_COUNT=1 DAEMON_TEST_INTEGRATION_SHARDS=3 \
  DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test
assert_rc 0
OUT=$(cat "$stub.args")
assert_contains $'scripts/daemon-test-shards.py\nrun\n--kind\nrest'

begin_case "shard runs refuse arguments after -- before go or the wrapper runs"
rm -f "$stub.args" "$TMP/shard-args.args"
RUN=$TMP/shard-args PATH="$TMP:$decoy_path" DAEMON_TEST_SHARD_KIND=rest DAEMON_TEST_SHARD_INDEX=1 \
  DAEMON_TEST_SHARD_COUNT=1 DAEMON_TEST_INTEGRATION_SHARDS=3 \
  DAEMON_TEST_EVIDENCE_DIR=$TMP/evidence run_check daemon test -- ./internal/domain/...
assert_rc 2
assert_contains "don't apply in shard mode"
[[ ! -e $stub.args ]] || report_failure 'the shard wrapper ran'
[[ ! -e $TMP/shard-args.args ]] || report_failure 'go ran in shard mode'

# The trim stand-ins append every go call and every python3 call to one
# record, in order: go answers `env GOCACHE` with FAKE_GOCACHE, and python3
# records its arguments before running the real interpreter, so a case sees
# which cache, limit, and state the helper got and that it ran before the
# step. The limit is whole gigabytes, so these cases never delete anything;
# test-go-cache-trim.sh covers the helper itself.
mkdir "$TMP/trim-tools" "$TMP/trim-cache"
real_python3=$(command -v python3)
printf '#!/bin/bash\necho Linux\n' >"$TMP/trim-tools/uname"
cat >"$TMP/trim-tools/go" <<'STUB'
#!/bin/bash
if [ "$*" = 'env GOCACHE' ]; then
  echo 'go env GOCACHE' >>"$TRIM_RECORD"
  printf '%s\n' "$FAKE_GOCACHE"
  exit 0
fi
echo "go $1" >>"$TRIM_RECORD"
STUB
cat >"$TMP/trim-tools/python3" <<STUB
#!/bin/bash
echo "python3 \$*" >>"\$TRIM_RECORD"
exec "$real_python3" "\$@"
STUB
chmod +x "$TMP/trim-tools/"*
trim_path=$TMP/trim-tools:$PATH
trim_state=$TMP/trim-xdg/freeside/go-cache-trim
trim_line() { # <limit-bytes>; prints the python3 record of one trim
  printf 'python3 %s --cache %s --limit-bytes %s --state %s' \
    "$(dirname "$SCRIPT_DIR")/scripts/go-cache-trim.py" "$TMP/trim-cache" "$1" "$trim_state"
}
run_trim_check() { # <env assignments...> -- <check.sh args...>; sets OUT and RC
  local vars=()
  while [ "$1" != -- ]; do vars+=("$1"); shift; done
  shift
  rm -f "$TMP/trim.record" "$trim_state/last-walk"
  set +e
  OUT=$(env -u CI -u FREESIDE_GOCACHE_LIMIT_GB PATH="$trim_path" TRIM_RECORD="$TMP/trim.record" \
    FAKE_GOCACHE="$TMP/trim-cache" XDG_CACHE_HOME="$TMP/trim-xdg" ${vars[@]+"${vars[@]}"} "$CHECK" "$@" 2>&1)
  RC=$?
  set -e
}
assert_record() { # <expected record>
  if [ "$(cat "$TMP/trim.record" 2>/dev/null)" = "$1" ]; then
    pass=$((pass + 1))
  else
    OUT+=$'\n'"record: $(cat "$TMP/trim.record" 2>/dev/null || echo missing)"
    report_failure "unexpected go and python3 calls"
  fi
}
no_trim=$'go build\ngo build\ngo build'

begin_case "a daemon step trims the cache go env GOCACHE names, once, before the step"
run_trim_check -- daemon build
assert_rc 0
assert_record "go env GOCACHE"$'\n'"$(trim_line 40000000000)"$'\n'"$no_trim"
if [[ -e $trim_state/last-walk ]]; then pass=$((pass + 1)); else report_failure 'the trim wrote no stamp'; fi

begin_case "a limit of 0, or CI with the limit unset, turns the trim off"
run_trim_check FREESIDE_GOCACHE_LIMIT_GB=000 -- daemon build
assert_rc 0
assert_record "$no_trim"
run_trim_check CI=true -- daemon build
assert_rc 0
assert_record "$no_trim"
if [[ ! -e $trim_state/last-walk ]]; then pass=$((pass + 1)); else report_failure 'an off trim wrote a stamp'; fi

begin_case "an explicit limit under CI turns the trim on, without leading zeroes"
run_trim_check CI=true FREESIDE_GOCACHE_LIMIT_GB=007 -- daemon build
assert_rc 0
assert_record "go env GOCACHE"$'\n'"$(trim_line 7000000000)"$'\n'"$no_trim"

begin_case "a malformed limit is a usage error before any step runs"
for limit in abc -1 1.5 ''; do
  run_trim_check FREESIDE_GOCACHE_LIMIT_GB="$limit" -- daemon build
  assert_rc 2
  assert_contains 'FREESIDE_GOCACHE_LIMIT_GB must be a non-negative integer'
  assert_record ''
done

begin_case "no cache directory skips the trim and runs the step"
for cache in '' "$TMP/no-such-cache"; do
  run_trim_check FAKE_GOCACHE="$cache" -- daemon build
  assert_rc 0
  assert_contains 'skipping the trim'
  assert_record "go env GOCACHE"$'\n'"$no_trim"
done

begin_case "a failed trim prints a notice and runs the step"
touch "$TMP/trim-xdg-file"
run_trim_check XDG_CACHE_HOME="$TMP/trim-xdg-file" -- daemon build
assert_rc 0
assert_contains 'the Go cache trim failed; continuing'
assert_contains 'PASS: daemon build'

begin_case "another component doesn't run the trim"
run_trim_check -- scripts syntax
assert_rc 0
assert_record ''

suite_root=$TMP/suite-root
suite_record=$TMP/suite-record
mkdir -p "$suite_root/scripts"
cp "$CHECK" "$suite_root/scripts/check.sh"
real_suites=$(for t in "$SCRIPT_DIR"/test-*.sh; do basename "$t"; done | LC_ALL=C sort)
cat >"$TMP/suite-stand-in" <<'STUB'
printf '%s\n' "${BASH_SOURCE[0]##*/}" >>"$SUITE_RECORD"
STUB
while IFS= read -r name; do
  cp "$TMP/suite-stand-in" "$suite_root/scripts/$name"
done <<<"$real_suites"
run_suite_check() { # <env assignment or -u NAME>...; sets OUT and RC
  : >"$suite_record"
  set +e
  OUT=$(env "$@" SUITE_RECORD="$suite_record" bash "$suite_root/scripts/check.sh" scripts suites 2>&1)
  RC=$?
  set -e
}

begin_case "unset SCRIPTS_SUITE_SHARD runs every suite once, in name order, without timings"
run_suite_check -u SCRIPTS_SUITE_SHARD
assert_rc 0
assert_contains 'PASS: scripts suites'
case $OUT in
  *'(suites shard'*) report_failure "unsharded PASS line names a shard" ;;
  *) pass=$((pass + 1)) ;;
esac
glob_order=$(for t in "$suite_root"/scripts/test-*.sh; do basename "$t"; done)
if [ "$(cat "$suite_record")" = "$glob_order" ]; then
  pass=$((pass + 1))
else
  OUT=$(diff "$suite_record" <(printf '%s\n' "$glob_order") || true)
  report_failure "unsharded run did not run every suite once in name order"
fi

begin_case "missing or malformed suite timings fail before the first step"
timings=$suite_root/scripts/suite-timings.txt
for bad in missing 'first-shard-lint 28\ntest-x.sh 05' 'test-x.sh 5' \
    'first-shard-lint 28\nfirst-shard-lint 1' 'first-shard-lint 28\ntest-x:5.sh 1' \
    'first-shard-lint 28\ntest-x.sh 10 split\ntest-x.sh 8 split'; do
  if [ "$bad" != missing ]; then
    printf '%b\n' "$bad" >"$timings"
  fi
  run_suite_check SCRIPTS_SUITE_SHARD=1/1
  assert_rc 1
  assert_contains 'suite-timings.txt'
  assert_no_step_ran
  [ ! -s "$suite_record" ] || report_failure "invalid timings ran a suite: $bad"
done
cp "$SCRIPT_DIR/suite-timings.txt" "$timings"

begin_case "scripts suites shards 1/3..3/3 partition every suite once"
: >"$TMP/suite-union"
for shard in 1/3 2/3 3/3; do
  run_suite_check SCRIPTS_SUITE_SHARD="$shard"
  assert_rc 0
  assert_contains "PASS: scripts suites (suites shard $shard)"
  if [ -s "$suite_record" ]; then
    pass=$((pass + 1))
  else
    report_failure "shard $shard ran no suite"
  fi
  cat "$suite_record" >>"$TMP/suite-union"
done
repeated=$(LC_ALL=C sort "$TMP/suite-union" | uniq -d)
if [ -z "$repeated" ]; then
  pass=$((pass + 1))
else
  OUT=$repeated
  report_failure "suites ran in more than one shard"
fi
if [ "$(LC_ALL=C sort -u "$TMP/suite-union")" = "$real_suites" ]; then
  pass=$((pass + 1))
else
  OUT=$(diff <(LC_ALL=C sort -u "$TMP/suite-union") <(printf '%s\n' "$real_suites") || true)
  report_failure "the shards' union is not every scripts/test-*.sh"
fi

begin_case "suite-timings.txt lists every scripts/test-*.sh once and nothing else"
weighted_suites=$(awk '
  NR == 1 && /^first-shard-lint [1-9][0-9]*$/ { next }
  NR > 1 && /^test-[a-zA-Z0-9._-]+\.sh [1-9][0-9]*( split)?$/ { print $1; next }
  { print "invalid line " NR ": " $0 }
' "$SCRIPT_DIR/suite-timings.txt" | LC_ALL=C sort)
if [ "$weighted_suites" = "$real_suites" ]; then
  pass=$((pass + 1))
else
  OUT=$(diff <(printf '%s\n' "$weighted_suites") <(printf '%s\n' "$real_suites") || true)
  report_failure "suite-timings.txt needs one test-<name>.sh entry per suite"
fi

begin_case "malformed SCRIPTS_SUITE_SHARD is a usage error before any suite runs"
for shard in 0/3 4/3 3 a/3 1/0 01/3 1/3/1 ''; do
  run_suite_check SCRIPTS_SUITE_SHARD="$shard"
  assert_rc 2
  assert_contains "SCRIPTS_SUITE_SHARD must be i/n"
  if [ ! -s "$suite_record" ]; then
    pass=$((pass + 1))
  else
    report_failure "SCRIPTS_SUITE_SHARD='$shard' ran a suite"
  fi
done

begin_case "malformed SCRIPTS_SUITE_JOBS is a usage error on a sharded run before any suite runs"
for jobs in 0 01 -1 1.5 a 1000 ''; do
  run_suite_check SCRIPTS_SUITE_SHARD=1/3 SCRIPTS_SUITE_JOBS="$jobs"
  assert_rc 2
  assert_contains "SCRIPTS_SUITE_JOBS must be a whole number from 1 to 999"
  if [ ! -s "$suite_record" ]; then
    pass=$((pass + 1))
  else
    report_failure "SCRIPTS_SUITE_JOBS='$jobs' ran a suite"
  fi
done
run_suite_check -u SCRIPTS_SUITE_SHARD SCRIPTS_SUITE_JOBS=a
assert_rc 0

jobs_dir=$TMP/jobs
write_jobs_suites() { # <suite name>...; each stand-in runs the shell code on stdin
  local body
  body=$(cat)
  rm -rf "$jobs_dir"
  mkdir -p "$jobs_dir/root/scripts" "$jobs_dir/state"
  cp "$CHECK" "$SCRIPT_DIR/suite-timings.txt" "$jobs_dir/root/scripts/"
  for name in "$@"; do
    printf '%s\n' "name=\${BASH_SOURCE[0]##*/}" "$body" >"$jobs_dir/root/scripts/$name"
  done
}
run_jobs_check() { # <env assignment>...; sets OUT and RC
  set +e
  OUT=$(env "$@" STATE="$jobs_dir/state" SCRIPTS_SUITE_SHARD=1/1 \
    bash "$jobs_dir/root/scripts/check.sh" scripts suites 2>&1)
  RC=$?
  set -e
}
assert_holds() { # <failure message> <command...>
  local message=$1
  shift
  if "$@"; then pass=$((pass + 1)); else report_failure "$message"; fi
}

begin_case "a sharded run overlaps suites"
write_jobs_suites test-one.sh test-two.sh <<'STUB'
touch "$STATE/$name"
for ((i = 0; i < 1500; i++)); do
  [ ! -e "$STATE/test-one.sh" ] || [ ! -e "$STATE/test-two.sh" ] || exit 0
  sleep 0.02
done
echo "$name never saw the other suite"
exit 1
STUB
run_jobs_check SCRIPTS_SUITE_JOBS=2
assert_rc 0
assert_contains 'PASS: scripts suites (suites shard 1/1)'

begin_case "a sharded run never exceeds SCRIPTS_SUITE_JOBS, counting a split suite's workers"
write_jobs_suites test-{a,b,c,d,e,f,g}.sh test-install-mac-app.sh test-freeside-update.sh <<'STUB'
mkdir "$STATE/running-$name"
seen=("$STATE"/running-*)
echo "${#seen[@]} $FREESIDE_SUITE_WORKERS $FREESIDE_UPDATE_TEST_JOBS $name" >>"$STATE/seen"
sleep 0.1
rmdir "$STATE/running-$name"
STUB
run_jobs_check SCRIPTS_SUITE_JOBS=3
assert_rc 0
assert_holds "a split suite did not run alone with the whole limit" \
  test "$(sort "$jobs_dir/state/seen" | grep -E 'install-mac-app|freeside-update')" = \
  $'1 3 3 test-freeside-update.sh\n1 3 3 test-install-mac-app.sh'
assert_holds "an ordinary suite got more than one worker, or more than 3 suites ran at once" \
  test "$(grep -cE '^[123] 1 1 test-[a-g]\.sh$' "$jobs_dir/state/seen")" = 7
run_jobs_check SCRIPTS_SUITE_JOBS=1
assert_rc 0
assert_holds "a limit of 1 overlapped suites" \
  test "$(tail -n 9 "$jobs_dir/state/seen" | grep -c '^1 1 1 ')" = 9

begin_case "a sharded run finishes every suite after one fails, names each failure, and exits 1"
write_jobs_suites test-{a,b,c,d}.sh <<'STUB'
echo "$name" >>"$STATE/ran"
case $name in
  test-a.sh) exit 3 ;;
  test-c.sh) kill -KILL $$ ;;
esac
STUB
run_jobs_check SCRIPTS_SUITE_JOBS=1
assert_rc 1
assert_contains 'scripts suites failed: test-a.sh test-c.sh'
assert_holds "a failure stopped a later suite" test "$(wc -l <"$jobs_dir/state/ran" | tr -d ' ')" = 4
assert_holds "a failed sharded run printed PASS" test "${OUT/PASS:/}" = "$OUT"

begin_case "a sharded run fails when the shard's suites can't be selected"
write_jobs_suites test-a.sh <<'STUB'
touch "$STATE/ran"
STUB
mkdir "$jobs_dir/bin"
printf '#!/bin/sh\nexit 1\n' >"$jobs_dir/bin/awk"
chmod +x "$jobs_dir/bin/awk"
run_jobs_check PATH="$jobs_dir/bin:$PATH"
assert_holds "a failed selection exited 0" test "$RC" != 0
assert_holds "a failed selection printed PASS" test "${OUT/PASS:/}" = "$OUT"

begin_case "a signal reaches the running suites, starts no other, and waits for their cleanup"
for signal in HUP INT TERM; do
  write_jobs_suites test-{a,b,c}.sh <<'STUB'
trap 'sleep 0.3; touch "$STATE/cleaned-$name"; exit 1' HUP INT TERM
touch "$STATE/started-$name"
for ((i = 0; i < 300; i++)); do sleep 0.1; done
STUB
  set -m
  STATE="$jobs_dir/state" SCRIPTS_SUITE_SHARD=1/1 SCRIPTS_SUITE_JOBS=2 \
    python3 -c 'import os, signal, sys
signal.signal(signal.SIGINT, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])' \
    bash "$jobs_dir/root/scripts/check.sh" scripts suites >"$jobs_dir/signal-out" 2>&1 &
  signal_pid=$!
  set +m
  for ((i = 0; i < 500; i++)); do
    [ ! -e "$jobs_dir/state/started-test-a.sh" ] || [ ! -e "$jobs_dir/state/started-test-b.sh" ] || break
    sleep 0.02
  done
  kill "-$signal" -- "-$signal_pid"
  RC=0
  wait "$signal_pid" 2>/dev/null || RC=$?
  OUT=$(cat "$jobs_dir/signal-out")
  assert_holds "SIG$signal ended the run with 0" test "$RC" != 0
  assert_holds "SIG$signal ended the run before its suites cleaned up, or started another" \
    test "$(cd "$jobs_dir/state" && echo *)" = \
    'cleaned-test-a.sh cleaned-test-b.sh started-test-a.sh started-test-b.sh'
done

begin_case "a sharded run prints each suite's output whole, in name order"
write_jobs_suites test-{a,b,c}.sh <<'STUB'
echo "$name first line"
if [ "$name" = test-c.sh ]; then
  touch "$STATE/last-name-done"
else
  for ((i = 0; i < 1500; i++)); do
    [ ! -e "$STATE/last-name-done" ] || break
    sleep 0.02
  done
fi
echo "$name last line" >&2
STUB
run_jobs_check SCRIPTS_SUITE_JOBS=3
assert_rc 0
expected=$(for name in test-a.sh test-b.sh test-c.sh; do
  printf '%s\n' "+ bash scripts/$name" "$name first line" "$name last line" "$name took Ns"
done)
assert_contains 'check.sh: started test-c.sh'
assert_holds "suite output was interleaved or out of name order" \
  test "$(sed -n -E "/: started /d; s|^\+ bash .*/scripts/|+ bash scripts/|; s/took [0-9]+s\$/took Ns/; /test-[abc]/p" <<<"$OUT")" = "$expected"

target_root=$TMP/target-root
target_bin=$TMP/target-bin
target_record=$TMP/target-record
mkdir -p "$target_root/scripts" "$target_root/app/scripts" "$target_root/.githooks" "$target_bin"
cp "$CHECK" "$target_root/scripts/check.sh"
printf '#!/usr/bin/env bash\nexit 0\n' >"$target_root/app/scripts/noop.sh"
printf '#!/usr/bin/env bash\nexit 0\n' >"$target_root/.githooks/noop"
for check_name in vocabulary tier-a-paths skill-mirrors credential-literals; do
  cat >"$target_root/scripts/check-$check_name.sh" <<'STUB'
#!/usr/bin/env bash
name=${BASH_SOURCE[0]##*/}
name=${name#check-}
printf '%s\n' "${name%.sh}" >>"$TARGET_RECORD"
STUB
done
for suite_name in test-alpha.sh test-beta.sh test-gamma.sh; do
  cat >"$target_root/scripts/$suite_name" <<'STUB'
#!/usr/bin/env bash
printf 'suite:%s\n' "${BASH_SOURCE[0]##*/}" >>"$TARGET_RECORD"
STUB
done
cat >"$target_root/scripts/test-fail.sh" <<'STUB'
#!/usr/bin/env bash
printf 'suite:test-fail.sh\n' >>"$TARGET_RECORD"
exit 3
STUB
cat >"$target_bin/shellcheck" <<'STUB'
#!/usr/bin/env bash
printf 'shellcheck\n' >>"$TARGET_RECORD"
STUB
cat >"$target_bin/python3" <<'STUB'
#!/usr/bin/env bash
printf 'python3:%s\n' "$1" >>"$TARGET_RECORD"
STUB
cat >"$target_bin/go" <<'STUB'
#!/usr/bin/env bash
printf 'go:%s\n' "$*" >>"$TARGET_RECORD"
STUB
chmod +x "$target_bin/shellcheck" "$target_bin/python3" "$target_bin/go"

run_target_check() {
  local env_args=() cmd_env=() shellcheck_override=$target_bin/shellcheck
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    if [ "$1" = --no-shellcheck ]; then
      shellcheck_override=''
    else
      env_args+=("$1")
    fi
    shift
  done
  if [ "$#" -gt 0 ] && [ "$1" = -- ]; then
    shift
  fi
  cmd_env=(env -u SHELLCHECK "TARGET_RECORD=$target_record" "PATH=$target_bin:$PATH")
  if [ -n "$shellcheck_override" ]; then
    cmd_env+=("SHELLCHECK=$shellcheck_override")
  fi
  if [ "${#env_args[@]}" -gt 0 ]; then
    cmd_env+=("${env_args[@]}")
  fi
  : >"$target_record"
  set +e
  OUT=$("${cmd_env[@]}" bash "$target_root/scripts/check.sh" "$@" 2>&1)
  RC=$?
  set -e
}

assert_no_step_ran() {
  case $OUT in
    *'== '*) report_failure "a step started before usage error" ;;
    *) pass=$((pass + 1)) ;;
  esac
}

assert_target_record() {
  local expected=$1 actual
  actual=$(cat "$target_record")
  if [ "$actual" = "$expected" ]; then
    pass=$((pass + 1))
  else
    OUT="expected:"$'\n'"$expected"$'\n'"actual:"$'\n'"$actual"
    report_failure "unexpected target record"
  fi
}

begin_case "scripts suites -- normalizes, preserves order, and deduplicates suites"
run_target_check -- scripts suites -- \
  scripts/test-gamma.sh ./scripts/test-alpha.sh test-gamma.sh test-beta.sh ./scripts/test-alpha.sh
assert_rc 0
assert_contains 'PASS: scripts suites -- test-gamma.sh test-alpha.sh test-beta.sh'
case $OUT in
  *'(suites shard'*) report_failure "targeted PASS line names a shard" ;;
  *) pass=$((pass + 1)) ;;
esac
assert_target_record $'suite:test-gamma.sh\nsuite:test-alpha.sh\nsuite:test-beta.sh'

begin_case "scripts -- runs all 10 steps with suites filtered to named suites"
run_target_check -- scripts -- scripts/test-beta.sh
assert_rc 0
assert_contains '== scripts syntax'
assert_contains 'PASS: scripts syntax shellcheck suites vocabulary tier-a-paths skill-mirrors credential-literals recipe-selectors test-guards trackercollect -- test-beta.sh'
assert_target_record $'shellcheck\nsuite:test-beta.sh\nvocabulary\ntier-a-paths\nskill-mirrors\ncredential-literals\npython3:scripts/check-recipe-selectors.py\npython3:scripts/check-test-guards.py\ngo:-C scripts/trackercollect build ./...\ngo:-C scripts/trackercollect test ./...\ngo:-C scripts/trackercollect vet ./...'

begin_case "scripts <step...> -- runs only named steps and named suites"
run_target_check -- scripts syntax suites -- ./scripts/test-gamma.sh test-alpha.sh
assert_rc 0
assert_contains '== scripts syntax'
assert_contains 'PASS: scripts syntax suites -- test-gamma.sh test-alpha.sh'
assert_target_record $'suite:test-gamma.sh\nsuite:test-alpha.sh'

begin_case "failing targeted suite propagates exit code, stops early, and omits PASS"
run_target_check -- scripts suites -- test-alpha.sh test-fail.sh test-beta.sh
assert_rc 3
case $OUT in
  *'PASS:'*) report_failure "failing targeted run printed PASS" ;;
  *) pass=$((pass + 1)) ;;
esac
assert_target_record $'suite:test-alpha.sh\nsuite:test-fail.sh'

begin_case "empty -- after scripts is a usage error before any step or tool runs"
run_target_check --no-shellcheck -- scripts --
assert_rc 2
assert_contains "'--' after 'scripts' must precede at least one suite"
assert_no_step_ran
assert_target_record ''
run_target_check --no-shellcheck -- scripts suites --
assert_rc 2
assert_contains "'--' after 'scripts' must precede at least one suite"
assert_no_step_ran
assert_target_record ''
run_target_check --no-shellcheck -- scripts syntax suites --
assert_rc 2
assert_contains "'--' after 'scripts' must precede at least one suite"
assert_no_step_ran
assert_target_record ''

begin_case "scripts -- without suites step is a usage error before any step or tool runs"
run_target_check --no-shellcheck -- scripts syntax -- test-alpha.sh
assert_rc 2
assert_contains "'--' for scripts requires the 'suites' step"
assert_no_step_ran
assert_target_record ''
run_target_check --no-shellcheck -- scripts shellcheck -- test-alpha.sh
assert_rc 2
assert_contains "'--' for scripts requires the 'suites' step"
assert_no_step_ran
assert_target_record ''

begin_case "unknown or invalid scripts suite after -- is a usage error before any step or tool runs"
mkdir -p "$target_root/scripts/test-dir.sh"
for bad_suite in \
    test-nope.sh \
    test-ALPHA.sh \
    scripts/check.sh \
    check.sh \
    ../scripts/test-alpha.sh \
    scripts/scripts/test-alpha.sh \
    ./test-alpha.sh \
    --changed \
    '' \
    test-dir.sh; do
  run_target_check --no-shellcheck -- scripts -- "$bad_suite"
  assert_rc 2
  assert_contains "unknown scripts suite '$bad_suite' (expected scripts/test-*.sh)"
  assert_no_step_ran
  assert_target_record ''
done
rmdir "$target_root/scripts/test-dir.sh"
run_target_check --no-shellcheck -- scripts suites -- test-alpha.sh test-nope.sh
assert_rc 2
assert_contains "unknown scripts suite 'test-nope.sh' (expected scripts/test-*.sh)"
assert_no_step_ran
assert_target_record ''
run_target_check --no-shellcheck -- scripts -- -- test-alpha.sh
assert_rc 2
assert_contains "unknown scripts suite '--' (expected scripts/test-*.sh)"
assert_no_step_ran
assert_target_record ''

begin_case "SCRIPTS_SUITE_SHARD combined with scripts -- is a usage error before any step or tool runs"
run_target_check --no-shellcheck SCRIPTS_SUITE_SHARD=1/3 -- scripts suites -- test-alpha.sh
assert_rc 2
assert_contains "SCRIPTS_SUITE_SHARD cannot be combined with '--' suite selection"
assert_no_step_ran
assert_target_record ''
run_target_check --no-shellcheck SCRIPTS_SUITE_SHARD=1/3 -- scripts -- test-alpha.sh
assert_rc 2
assert_contains "SCRIPTS_SUITE_SHARD cannot be combined with '--' suite selection"
assert_no_step_ran
assert_target_record ''

echo "assertions: $pass passed, $fail failed"
if [ "$fail" -ne 0 ]; then
  exit 1
fi
