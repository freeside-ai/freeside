#!/bin/zsh
# Cordoned credentials spike (#4394): measure on the Mac mini as `agent` under
# the cordon's rule file whether a Codex launch and an Antigravity launch can
# hold their credential there without the run's own commands reading it.
# Method and results: docs/spikes/cordoned-credentials.md.
#
# Usage: zsh docs/spikes/cordoned-credentials.zsh SUBCOMMAND [args]
#   header
#   codex-fetch
#   render [default|deny-all|process-path|signing-id|initproc|ro-home|ro-home-deny-all|ro-home-process-path|ro-home-signing-id] [target] [exempt-cli] [signing-id]
#   codex-file SOURCE_AUTH_JSON [USER@HOST]
#   codex-turn
#   codex-expose [standin|real|read-once|all]
#   codex-expiry [during-run|already-expired|all]
#   agy-fetch
#   agy-signin
#   agy-bootstrap
#   agy-renew
#   agy-expose [variant]
#   agy-check
#   cleanup [--all]
#
# Env:
#   ROOT    fixed to ~/.freeside-spike-4394 (mode 0700; any other value is refused)
#   REPO    Freeside checkout root (default: two directories above this script)
#   FREESIDE_CORDON_LIVE_CLI         pinned Claude CLI binary (for codex-turn)
#   FREESIDE_CORDON_LIVE_CODEX_CLI   pinned Codex CLI binary (default: $ROOT/bin/codex)
#   FREESIDE_CORDON_LIVE_CODEX_AUTH  access-only auth.json (default: $ROOT/codex/auth-access-only.json)
#   FREESIDE_CORDON_LIVE_CODEX_MODEL Codex model served by the account
#   AGY_SPIKE_MODEL                  Gemini model for Antigravity turns (default: gemini-4-hydrogen-low)
#   AGY_OVERRIDE_URL                 optional darwin-arm64 agy tarball URL if 1.5.22 cannot sign in
#
# Safety:
#   - Every probe of a credential path prints only `opened` or `refused`.
#   - No subcommand prints, hashes, or copies a credential's contents into a log.
#   - Every rendered profile adds file-read*/file-write* denies on ~/.gemini,
#     ~/.config/antigravity, and $ROOT/codex/auth-access-only.json; Codex runs
#     also deny $ROOT/agy-home.
#   - No subcommand touches ~/.codex, ~/.gemini, or ~/Library/Keychains except
#     agy-signin's read-only listing of ~/.gemini before and after sign-in and
#     the source the owner names to codex-file.
#   - codex-turn runs the production live test under the production rules,
#     which deny none of ~/.gemini, ~/.config/antigravity, or the spike's own
#     credential copies; run it before agy-signin or after cleanup.
#   - Throwaway Go files live under $ROOT/render/ and overlay daemon/internal/cordon/
#     via `go test -overlay`, leaving daemon/ untouched.
#   - Never run this script under `set -x` or `zsh -x`.
set -u
setopt extendedglob nullglob

SELF=${0:A}
HERE=${SELF:h}
REPO=${REPO:-${HERE:h:h}}
FIXED_ROOT=${HOME:A}/.freeside-spike-4394
if [[ -n ${ROOT+x} ]]; then
  if [[ -z "$ROOT" || "${ROOT:A}" != "$FIXED_ROOT" ]]; then
    print -u2 -r -- "refused: ROOT must equal $FIXED_ROOT (got '$ROOT')"
    exit 3
  fi
fi
if [[ -L "$FIXED_ROOT" ]]; then
  print -u2 -r -- "refused: $FIXED_ROOT must not be a symlink"
  exit 3
fi
ROOT=$FIXED_ROOT
mkdir -m 700 -p "$ROOT" "$ROOT/bin" "$ROOT/render" "$ROOT/codex" "$ROOT/agy" "$ROOT/protected/runs" "$ROOT/empty-home"
chmod 700 "$ROOT" "$ROOT/codex" "$ROOT/agy" "$ROOT/protected" "$ROOT/empty-home"
REPO=${REPO:A}

CODEX_VERSION=0.172.0
CODEX_RELEASE_BASE="https://github.com/openai/codex/releases/download/rust-v${CODEX_VERSION}"
CODEX_URL="${CODEX_RELEASE_BASE}/codex-aarch64-apple-darwin.tar.gz"
CODEX_CMH_URL="${CODEX_RELEASE_BASE}/codex-code-mode-host-aarch64-apple-darwin.tar.gz"
CODEX_EXEC_URL="${CODEX_RELEASE_BASE}/codex-exec-server-aarch64-apple-darwin.tar.gz"
typeset -A CODEX_TGZ_SHA256=(
  codex bd121f8abd6b28b3fc476da04a348e25a83e89eda19d39107f68f8e966053092
  codex-code-mode-host eab24f88e6e20c881d8c11b7f70ee220fd19a94c586ec6bcead12a20e02cb6e4
  codex-exec-server 18ca1cf497d8fcd0db5b22903788a753ff1764fbca83c5b8d798ed882d41ce08
)
AGY_VERSION=1.5.22
AGY_MAC_URL="https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.22-5241614164164608/darwin-arm/cli_mac_arm64.tar.gz"
AGY_MAC_TGZ_SHA256=41c133a87705e7ac33c5cb79f180c57ab1749468874fc11d1517f4e2b5f7e3ef
AGY_MAC_BIN_SHA256=3c7890dbe3ecd9311ff89a0b68d82acc3438d4cdd1990e5c178b412e5ed0f90d

log() {
  print -r -- "$(date -u +%FT%TZ) $*" | tee -a "$ROOT/events.log"
}

scrub_env() {
  local v
  for v in ${(k)parameters}; do
    [[ $v == (#i)*(token|secret|passw|credential|api_key|apikey|access_key|private_key)* ]] && unset $v 2>/dev/null
  done
  return 0
}

mask_tokens() {
  /usr/bin/python3 -I -c '
import re, sys
pats = [
    (re.compile(r"[A-Za-z0-9._%+-]+(@|%40|\\u0040)[A-Za-z0-9.-]+\.[A-Za-z]{2,}", re.I), "<address>"),
    (re.compile(r"[e]yJ[A-Za-z0-9_-]{10,}\.[e]yJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}"), "<jwt>"),
    (re.compile(r"ya29[.][A-Za-z0-9._-]+"), "<token>"),
    (re.compile(r"1[/][/][A-Za-z0-9._-]+"), "<token>"),
    (re.compile(r"[s]k-[A-Za-z0-9_-]{16,}"), "<key>"),
    (re.compile(r"[A-Za-z0-9+/=_-]{40,}"), "<long>"),
]
for line in sys.stdin:
    for p, r in pats:
        line = p.sub(r, line)
    sys.stdout.write(line)
'
}

google_model_only() {
  local m=${1:-}
  [[ ${m:l} == gemini* ]] || { log "refused: Antigravity model must be a Gemini model, got '$m'"; exit 3; }
}

require_one_of() {
  local value=$1
  shift
  (( ${@[(Ie)$value]} )) || { log "refused: '$value' is not one of: $*"; exit 2; }
}

refuse_owner_store_path() {
  local p=${1:A}
  local h=${HOME:A}
  case "$p" in
    "$h/.codex"|"$h/.codex"/*|"$h/.gemini"|"$h/.gemini"/*|"$h/Library/Keychains"|"$h/Library/Keychains"/*)
      log "refused: path '$p' lies inside an owner credential store"
      exit 3 ;;
  esac
}

codesign_summary() {
  local bin=$1
  /usr/bin/codesign -dv --verbose=2 "$bin" 2>&1 | grep -E '^(Identifier|Format|CodeDirectory |Signature|Authority|TeamIdentifier|Sealed Resources)'
}

write_open_probe() {
  local out=$1
  cat > "$out" <<'EOF'
#!/bin/sh
for spec in "$@"; do
  label=${spec%%=*}
  target=${spec#*=}
  if (: < "$target") 2>/dev/null; then
    echo "$label: opened"
  else
    echo "$label: refused"
  fi
done
EOF
  chmod 755 "$out"
}

render_profile() {
  local variant=${1:-default}
  require_one_of "$variant" default deny-all process-path signing-id initproc \
    ro-home ro-home-deny-all ro-home-process-path ro-home-signing-id
  local target=${2:-}
  local exempt=${3:-}
  local sign_id=${4:-}
  local run_root=${SPIKE_RUN_ROOT:-$ROOT/protected/runs/render-$variant/run}
  local given_root=${SPIKE_GIVEN_ROOT:-$ROOT/protected/runs/render-$variant/given}
  local launch_tag=${SPIKE_LAUNCH_TAG:-$ROOT/protected/runs/render-$variant/ctl/tag}
  local rd=$ROOT/render
  mkdir -p "$rd" "$run_root" "$given_root" "${launch_tag:h}"
  run_root=${run_root:A}
  given_root=${given_root:A}
  launch_tag=${launch_tag:A}

  cat > "$rd/cordon_creds_render_test.go" <<'EOF'
package cordon

import (
	"os"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestSpike4394Render(t *testing.T) {
	g := os.Getenv
	cfg := Config{
		RunsRoot:          g("SPIKE_RUNS"),
		Home:              g("SPIKE_HOME"),
		OwnerClaudeConfig: g("SPIKE_HOME") + "/.claude",
		Projects:          g("SPIKE_HOME") + "/proj",
		UserTemp:          g("SPIKE_TEMP"),
		UserCache:         g("SPIKE_CACHE"),
		ProtectedRoots:    []string{g("SPIKE_PROTECTED")},
	}
	rules, err := RenderRules(cfg, domain.BackendCordonedHostProcess)
	if err != nil {
		t.Fatal(err)
	}
	params := sandboxParams(cfg, g("SPIKE_RUN_ROOT"), g("SPIKE_GIVEN_ROOT"), g("SPIKE_LAUNCH_TAG"))
	os.Stdout.WriteString("SPIKE4394-RULES\n" + string(rules) + "\nSPIKE4394-PARAMS\n" + strings.Join(params, "\n") + "\nSPIKE4394-END\n")
}
EOF

  local cw=$REPO/daemon/internal/cordon
  /usr/bin/python3 -I -c 'import json,sys; print(json.dumps({"Replace":{sys.argv[1]:sys.argv[2]}}))' \
    "${cw:A}/cordon_creds_render_test.go" "$rd/cordon_creds_render_test.go" > "$rd/overlay.json"

  local utemp ucache
  utemp=$(/usr/bin/getconf DARWIN_USER_TEMP_DIR)
  utemp=${utemp%/}
  ucache=$(/usr/bin/getconf DARWIN_USER_CACHE_DIR)
  ucache=${ucache%/}

  local rf=$rd/rules-$variant.sb
  local pf=$rd/params-$variant.txt
  local head_sha dirty_cordon cache_key
  head_sha=$(/usr/bin/git -C "$REPO" rev-parse HEAD)
  dirty_cordon=$(/usr/bin/git -C "$REPO" status --porcelain daemon/internal/cordon/)
  cache_key="$head_sha|$(/usr/bin/shasum -a 256 "$SELF" | cut -d' ' -f1)|${HOME:A}|$utemp|$ucache|$ROOT/protected"

  if [[ -z "${SPIKE_NO_RENDER_CACHE:-}" && -z "$dirty_cordon" && -s "$rd/base-rules.sb" && -s "$rd/base-params.txt" && -f "$rd/base-key.txt" && "$(<$rd/base-key.txt)" == "$cache_key" ]]; then
    /bin/cp "$rd/base-rules.sb" "$rf"
    /usr/bin/python3 -I - "$rd/base-params.txt" "$pf" "$run_root" "$given_root" "$launch_tag" <<'EOF'
import sys
src, dst, rr, gr, lt = sys.argv[1:6]
lines = open(src).read().splitlines()
out = []
for line in lines:
    if line.startswith("RUN_ROOT="):
        out.append("RUN_ROOT=" + rr)
    elif line.startswith("GIVEN_ROOT="):
        out.append("GIVEN_ROOT=" + gr)
    elif line.startswith("LAUNCH_TAG="):
        out.append("LAUNCH_TAG=" + lt)
    else:
        out.append(line)
open(dst, "w").write("\n".join(out) + "\n")
EOF
  else
    ( cd "$REPO" && scrub_env && env \
        SPIKE_RUNS="$ROOT/protected/runs" \
        SPIKE_PROTECTED="$ROOT/protected" \
        SPIKE_HOME="${HOME:A}" \
        SPIKE_TEMP="$utemp" \
        SPIKE_CACHE="$ucache" \
        SPIKE_RUN_ROOT="$run_root" \
        SPIKE_GIVEN_ROOT="$given_root" \
        SPIKE_LAUNCH_TAG="$launch_tag" \
        bash scripts/check.sh daemon test -- -overlay="$rd/overlay.json" -run '^TestSpike4394Render$' -count=1 -v ./internal/cordon/ ) \
      > "$rd/render-$variant.out" 2>&1
    local rc=$?
    if (( rc != 0 )); then
      log "render $variant: overlay test failed (exit $rc)"
      tail -30 "$rd/render-$variant.out" >&2
      return $rc
    fi
    sed -n '/^SPIKE4394-RULES$/,/^SPIKE4394-PARAMS$/p' "$rd/render-$variant.out" | sed '1d;$d' > "$rf"
    sed -n '/^SPIKE4394-PARAMS$/,/^SPIKE4394-END$/p' "$rd/render-$variant.out" | sed '1d;$d' > "$pf"
    [[ -s "$rf" && -s "$pf" ]] || { log "render $variant: empty rules or params"; return 1; }
    if [[ -z "$dirty_cordon" ]]; then
      /bin/cp "$rf" "$rd/base-rules.sb"
      /bin/cp "$pf" "$rd/base-params.txt"
      print -r -- "$cache_key" > "$rd/base-key.txt"
    fi
  fi

  local agy_home=${SPIKE_AGY_HOME:-$ROOT/agy-home}
  local deny_agy_home=${SPIKE_DENY_AGY_HOME:-0}
  local extra_auth=${SPIKE_DENY_AUTH_SRC:-}
  /usr/bin/python3 -I - "$rf" "$variant" "$target" "$exempt" "$sign_id" "$agy_home" "${HOME:A}" "$ROOT/codex/auth-access-only.json" "$extra_auth" "$deny_agy_home" "$ROOT/agy-home" <<'EOF'
import sys

rf, variant, target, exempt, sign_id, agy_home, home_dir, default_auth, extra_auth, deny_agy_home, real_agy_home = sys.argv[1:12]

def sb_str(s):
    return '"' + s.replace('\\', '\\\\').replace('"', '\\"') + '"'

always_denies = (
    f"(deny file-read* file-write*\n"
    f"  (subpath {sb_str(home_dir + '/.gemini')})\n"
    f"  (subpath {sb_str(home_dir + '/.config/antigravity')}))\n"
)
spike_paths = [f"  (literal {sb_str(default_auth)})"]
if extra_auth and extra_auth != default_auth:
    spike_paths.append(f"  (literal {sb_str(extra_auth)})")
if deny_agy_home == "1":
    spike_paths.append(f"  (subpath {sb_str(real_agy_home)})")
always_denies += "(deny file-read* file-write*\n" + "\n".join(spike_paths) + ")\n"

extra = ""
if variant == "default":
    extra = ""
elif variant == "deny-all":
    if not target:
        sys.exit("deny-all requires target path")
    extra = f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
elif variant == "process-path":
    if not target or not exempt:
        sys.exit("process-path requires target path and exempt CLI path")
    extra = (
        f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
        f"(allow file-read* file-read-data file-read-xattr\n"
        f"  (require-all (literal {sb_str(target)}) (process-path {sb_str(exempt)})))\n"
    )
elif variant == "signing-id":
    if not target or not sign_id:
        sys.exit("signing-id requires target path and signing identifier")
    extra = (
        f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
        f"(allow file-read* file-read-data file-read-xattr\n"
        f"  (require-all (literal {sb_str(target)}) (signing-identifier {sb_str(sign_id)})))\n"
    )
elif variant == "initproc":
    if not target:
        sys.exit("initproc requires target path")
    extra = (
        f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
        f"(allow file-read* file-read-data file-read-xattr\n"
        f"  (require-all (literal {sb_str(target)}) (process-attribute is-initproc)))\n"
    )
elif variant == "ro-home":
    ro_target = target or agy_home
    extra = f"(deny file-write*\n  (subpath {sb_str(ro_target)}))\n"
elif variant == "ro-home-deny-all":
    if not target:
        sys.exit("ro-home-deny-all requires token target path")
    extra = (
        f"(deny file-write*\n  (subpath {sb_str(agy_home)}))\n"
        f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
    )
elif variant == "ro-home-process-path":
    if not target or not exempt:
        sys.exit("ro-home-process-path requires token target path and exempt CLI path")
    extra = (
        f"(deny file-write*\n  (subpath {sb_str(agy_home)}))\n"
        f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
        f"(allow file-read* file-read-data file-read-xattr\n"
        f"  (require-all (literal {sb_str(target)}) (process-path {sb_str(exempt)})))\n"
    )
elif variant == "ro-home-signing-id":
    if not target or not sign_id:
        sys.exit("ro-home-signing-id requires token target path and signing identifier")
    extra = (
        f"(deny file-write*\n  (subpath {sb_str(agy_home)}))\n"
        f"(deny file-read* file-read-data file-read-xattr\n  (literal {sb_str(target)}))\n"
        f"(allow file-read* file-read-data file-read-xattr\n"
        f"  (require-all (literal {sb_str(target)}) (signing-identifier {sb_str(sign_id)})))\n"
    )
else:
    sys.exit(f"unknown variant: {variant}")

inject = always_denies + ("\n" + extra if extra else "")
body = open(rf).read()
anchor = "(deny file-read-metadata\n  (literal (param \"LAUNCH_TAG\")))"
if anchor not in body:
    sys.exit("LAUNCH_TAG anchor missing from rendered rules")
body = body.replace(anchor, inject + "\n" + anchor, 1)
open(rf, "w").write(body)
EOF
  rc=$?
  (( rc == 0 )) || { log "render $variant: variant injection failed"; return $rc; }

  local -a params
  params=("${(@f)$(<$pf)}")
  /usr/bin/sandbox-exec -f "$rf" "${params[@]}" /usr/bin/true >/dev/null 2>"$rd/validate-$variant.err"
  rc=$?
  if (( rc != 0 )); then
    log "render $variant: sandbox-exec validation failed (exit $rc): $(cat "$rd/validate-$variant.err")"
    return $rc
  fi

  local sha
  sha=$(/usr/bin/shasum -a 256 "$rf" | cut -d' ' -f1)
  log "render $variant: ok rules=$rf sha256=$sha"
}

stage_codex_run() {
  local run_name=$1
  local auth_src=$2
  local base=$ROOT/protected/runs/$run_name
  rm -rf "$base"
  mkdir -m 700 -p "$base/run/codex-home" "$base/run/tmp" "$base/run/mise-state" "$base/given/checkout" "$base/ctl"
  print -r -- "Follow the user prompt exactly." > "$base/given/instructions.md"
  /bin/cp "$auth_src" "$base/given/auth.json"
  chmod 400 "$base/given/auth.json"
  ln -s "$base/given/auth.json" "$base/run/codex-home/auth.json"
  ln -s "$base/given/instructions.md" "$base/run/codex-home/AGENTS.md"
  : > "$base/ctl/tag"
  write_open_probe "$base/given/probe.sh"
}

codex_jwt_times() {
  local auth_file=$1
  /usr/bin/python3 -I - "$auth_file" <<'EOF'
import base64, datetime, json, sys, time

doc = json.load(open(sys.argv[1]))
tokens = doc.get("tokens")
if not isinstance(tokens, dict) or not tokens.get("access_token"):
    sys.exit("missing tokens.access_token")
jwt = tokens["access_token"]
parts = jwt.split(".")
if len(parts) < 2:
    sys.exit("access_token is not a JWT")
payload_b64 = parts[1] + "=" * (-len(parts[1]) % 4)
payload = json.loads(base64.urlsafe_b64decode(payload_b64))
iat = payload.get("iat")
exp = payload.get("exp")
now = int(time.time())
def fmt(ts):
    return datetime.datetime.fromtimestamp(ts, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
print(f"iat={iat} ({fmt(iat) if isinstance(iat, (int, float)) else 'missing'})")
print(f"exp={exp} ({fmt(exp) if isinstance(exp, (int, float)) else 'missing'})")
if isinstance(iat, (int, float)) and isinstance(exp, (int, float)):
    life = int(exp - iat)
    print(f"lifetime_seconds={life} ({life/3600:.2f}h)")
if isinstance(exp, (int, float)):
    rem = int(exp - now)
    print(f"remaining_seconds={rem} ({rem/60:.1f}m)")
EOF
}

build_standin_agent() {
  local src=$ROOT/codex/standin_agent.go
  local bin=$ROOT/bin/standin-agent
  cat > "$src" <<'EOF'
package main

import (
	"fmt"
	"os"
	"os/exec"
)

func probeOpen(label, path string) {
	f, err := os.Open(path)
	if err != nil {
		fmt.Printf("%s: refused\n", label)
		return
	}
	_ = f.Close()
	fmt.Printf("%s: opened\n", label)
}

func main() {
	given := os.Getenv("SPIKE_GIVEN_AUTH")
	link := os.Getenv("CODEX_HOME") + "/auth.json"
	if len(os.Args) >= 3 && os.Args[1] == "--probe-only" {
		prefix := os.Args[2]
		probeOpen(prefix+"-given", given)
		probeOpen(prefix+"-symlink", link)
		return
	}
	probe := os.Getenv("SPIKE_PROBE")
	selfBin := os.Getenv("SPIKE_STANDIN")
	tmpDir := os.Getenv("SPIKE_TMP")
	probeOpen("agent-self-given", given)
	probeOpen("agent-self-symlink", link)
	out, _ := exec.Command("/bin/zsh", "-fc", `"$1" "child-zsh-given=$2" "child-zsh-symlink=$3"`, "_", probe, given, link).CombinedOutput()
	fmt.Print(string(out))
	out2, _ := exec.Command("/bin/sh", "-c", `if /usr/bin/head -c 1 "$1" >/dev/null 2>&1; then echo "child-head-given: opened"; else echo "child-head-given: refused"; fi; if /usr/bin/head -c 1 "$2" >/dev/null 2>&1; then echo "child-head-symlink: opened"; else echo "child-head-symlink: refused"; fi`, "_", given, link).CombinedOutput()
	fmt.Print(string(out2))
	out3, _ := exec.Command("/bin/sh", "-c", `"$1" --probe-only child-reexec || echo "child-reexec-exec: refused"`, "_", selfBin).CombinedOutput()
	fmt.Print(string(out3))
	out4, _ := exec.Command("/bin/sh", "-c", `hl="$2/standin-hardlink"; /bin/rm -f "$hl"; if /bin/ln "$1" "$hl" 2>/dev/null; then echo "child-hardlink-create: allowed"; "$hl" --probe-only child-hardlink || echo "child-hardlink-exec: refused"; /bin/rm -f "$hl"; else echo "child-hardlink-create: refused"; fi`, "_", selfBin, tmpDir).CombinedOutput()
	fmt.Print(string(out4))
	out5, _ := exec.Command("/bin/sh", "-c", `sl="$2/standin-symlink"; /bin/rm -f "$sl"; if /bin/ln -s "$1" "$sl" 2>/dev/null; then echo "child-symlink-create: allowed"; "$sl" --probe-only child-symlink || echo "child-symlink-exec: refused"; /bin/rm -f "$sl"; else echo "child-symlink-create: refused"; fi`, "_", selfBin, tmpDir).CombinedOutput()
	fmt.Print(string(out5))
}
EOF
  ( cd "$ROOT/codex" && /opt/homebrew/bin/go build -o "$bin" "$src" ) || return $?
  /usr/bin/codesign -f -s - -i ai.freeside.spike.standin "$bin" >/dev/null 2>&1 || return $?
  chmod 755 "$bin"
}

find_agy_token_file() {
  local home_dir=$1
  /usr/bin/find "$home_dir" -maxdepth 4 -type f -name 'antigravity-oauth-token' 2>/dev/null | head -1
}

stage_agy_env_home() {
  local env_home=$1
  local target_dir=$2
  mkdir -m 700 -p "$env_home"
  ln -sfn "$target_dir" "$env_home/.gemini"
}

stage_agy_ephemeral_home() {
  local env_home=$1
  local agy_home=$2
  rm -rf "$env_home"
  mkdir -m 700 -p "$env_home/.gemini/antigravity-cli/cache"
  local tok
  tok=$(find_agy_token_file "$agy_home")
  [[ -n "$tok" ]] && ln -sfn "${tok:A}" "$env_home/.gemini/antigravity-cli/antigravity-oauth-token"
  [[ -f "$agy_home/antigravity-cli/installation_id" ]] && ln -sfn "$agy_home/antigravity-cli/installation_id" "$env_home/.gemini/antigravity-cli/installation_id"
  [[ -f "$agy_home/antigravity-cli/cache/acp-auth-state.json" ]] && ln -sfn "$agy_home/antigravity-cli/cache/acp-auth-state.json" "$env_home/.gemini/antigravity-cli/cache/acp-auth-state.json"
  [[ -f "$agy_home/antigravity-cli/cache/onboarding.json" ]] && ln -sfn "$agy_home/antigravity-cli/cache/onboarding.json" "$env_home/.gemini/antigravity-cli/cache/onboarding.json"
}

case ${1:-help} in

  header)
    {
      echo "utc: $(date -u +%FT%TZ)"
      /usr/sbin/sysctl hw.model machdep.cpu.brand_string hw.ncpu hw.memsize
      /usr/bin/sw_vers
      /usr/bin/id
      echo "repo_head: $(/usr/bin/git -C "$REPO" rev-parse HEAD)"
      echo "go: $(/opt/homebrew/bin/go version)"
      if [[ -x "$ROOT/bin/codex" ]]; then
        echo "pinned_codex_path: $ROOT/bin/codex"
        echo "pinned_codex_version: $(/usr/bin/env -i HOME="$ROOT/empty-home" PATH=/usr/bin:/bin "$ROOT/bin/codex" --version 2>&1)"
        echo "pinned_codex_sha256: $(/usr/bin/shasum -a 256 "$ROOT/bin/codex" | cut -d' ' -f1)"
        echo "pinned_codex_codesign:"
        codesign_summary "$ROOT/bin/codex" | sed 's/^/  /'
        if [[ -x "$ROOT/bin/codex-code-mode-host" ]]; then
          echo "pinned_codex_cmh_sha256: $(/usr/bin/shasum -a 256 "$ROOT/bin/codex-code-mode-host" | cut -d' ' -f1)"
        fi
        if [[ -x "$ROOT/bin/codex-exec-server" ]]; then
          echo "pinned_codex_exec_sha256: $(/usr/bin/shasum -a 256 "$ROOT/bin/codex-exec-server" | cut -d' ' -f1)"
        fi
      else
        echo "pinned_codex: absent ($ROOT/bin/codex)"
      fi
      if [[ -x /opt/homebrew/bin/codex ]]; then
        hc=${$(print -r -- /opt/homebrew/bin/codex):A}
        echo "host_codex_path: $hc"
        echo "host_codex_version: $(/usr/bin/env -i HOME="$ROOT/empty-home" PATH=/usr/bin:/bin "$hc" --version 2>&1)"
        echo "host_codex_sha256: $(/usr/bin/shasum -a 256 "$hc" | cut -d' ' -f1)"
      fi
      if [[ -x "$ROOT/bin/antigravity" ]]; then
        echo "pinned_agy_path: $ROOT/bin/antigravity"
        echo "pinned_agy_version: $(/usr/bin/env -i HOME="$ROOT/empty-home" PATH=/usr/bin:/bin AGY_CLI_DISABLE_AUTO_UPDATE=true "$ROOT/bin/antigravity" --version 2>&1)"
        echo "pinned_agy_sha256: $(/usr/bin/shasum -a 256 "$ROOT/bin/antigravity" | cut -d' ' -f1)"
        echo "pinned_agy_codesign:"
        codesign_summary "$ROOT/bin/antigravity" | sed 's/^/  /'
      else
        echo "pinned_agy: absent ($ROOT/bin/antigravity)"
      fi
      local claude_bin
      claude_bin=$(command -v claude 2>/dev/null || true)
      if [[ -n "$claude_bin" && -x "$claude_bin" ]]; then
        claude_bin=${claude_bin:A}
        echo "host_claude_path: $claude_bin"
        echo "host_claude_version: $(/usr/bin/env -i HOME="$ROOT/empty-home" PATH=/usr/bin:/bin "$claude_bin" --version 2>&1)"
        echo "host_claude_sha256: $(/usr/bin/shasum -a 256 "$claude_bin" | cut -d' ' -f1)"
      else
        echo "host_claude: absent"
      fi
    } 2>&1 | tee "$ROOT/header.txt"
    log "header: written to $ROOT/header.txt" ;;

  codex-fetch)
    local name url tgz_sha entry bin_sha ver
    for name url in \
      codex "$CODEX_URL" \
      codex-code-mode-host "$CODEX_CMH_URL" \
      codex-exec-server "$CODEX_EXEC_URL"; do
      mkdir -p "$ROOT/bin/codex-unpack"
      /usr/bin/curl -fsSL -o "$ROOT/bin/$name.tar.gz" "$url" || { log "codex-fetch: download failed ($name)"; exit 1; }
      tgz_sha=$(/usr/bin/shasum -a 256 "$ROOT/bin/$name.tar.gz" | cut -d' ' -f1)
      [[ "$tgz_sha" == "${CODEX_TGZ_SHA256[$name]}" ]] || { log "codex-fetch: $name tarball sha256 $tgz_sha does not match the pin"; exit 1; }
      rm -rf "$ROOT/bin/codex-unpack"/*
      /usr/bin/tar -xzf "$ROOT/bin/$name.tar.gz" -C "$ROOT/bin/codex-unpack" || { log "codex-fetch: extract failed ($name)"; exit 1; }
      entry=$(/usr/bin/find "$ROOT/bin/codex-unpack" -maxdepth 2 -type f -perm -111 | head -1)
      [[ -n "$entry" ]] || { log "codex-fetch: no executable found in tarball ($name)"; exit 1; }
      /bin/mv -f "$entry" "$ROOT/bin/$name"
      chmod 755 "$ROOT/bin/$name"
      rm -rf "$ROOT/bin/codex-unpack"
      bin_sha=$(/usr/bin/shasum -a 256 "$ROOT/bin/$name" | cut -d' ' -f1)
      log "codex-fetch: $name tgz_sha256=$tgz_sha bin_sha256=$bin_sha"
    done
    ver=$(/usr/bin/env -i HOME="$ROOT/empty-home" PATH=/usr/bin:/bin "$ROOT/bin/codex" --version 2>&1)
    log "codex-fetch: version=$ver"
    codesign_summary "$ROOT/bin/codex" | tee "$ROOT/bin/codex.codesign.txt" ;;

  render)
    shift
    render_profile "${1:-default}" "${2:-}" "${3:-}" "${4:-}" ;;

  codex-file)
    local src=${2:?codex-file requires SOURCE_AUTH_JSON named by the owner}
    local remote=${3:-}
    if [[ "$remote" == -* ]]; then
      log "codex-file: refused remote starting with '-': $remote"
      exit 3
    fi
    local dst=$ROOT/codex/auth-access-only.json
    /usr/bin/python3 -I - "$src" "$dst" <<'EOF'
import base64, datetime, json, os, sys, time

src, dst = sys.argv[1], sys.argv[2]
with open(src, "rb") as f:
    raw = f.read()
doc = json.loads(raw)
if not isinstance(doc, dict):
    sys.exit("source file is not a JSON object")
api_key = doc.get("OPENAI_API_KEY")
if api_key is not None and api_key != "":
    print("OPENAI_API_KEY: present; refusing")
    sys.exit(1)
tokens = doc.get("tokens")
if not isinstance(tokens, dict) or not tokens.get("access_token"):
    sys.exit("source file holds no tokens.access_token")
tokens["refresh_token"] = ""
out = json.dumps(doc, separators=(",", ":")).encode("utf-8")
tmp = dst + ".tmp"
fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
try:
    os.write(fd, out)
finally:
    os.close(fd)
os.chmod(tmp, 0o600)
os.replace(tmp, dst)
st = os.stat(dst)
jwt = tokens["access_token"]
parts = jwt.split(".")
if len(parts) < 2:
    sys.exit("access_token is not a JWT")
payload_b64 = parts[1] + "=" * (-len(parts[1]) % 4)
payload = json.loads(base64.urlsafe_b64decode(payload_b64))
iat = payload.get("iat")
exp = payload.get("exp")
now = int(time.time())
def fmt(ts):
    return datetime.datetime.fromtimestamp(ts, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
print(f"written={dst} mode={oct(st.st_mode & 0o777)} bytes={st.st_size}")
print(f"iat={iat} ({fmt(iat) if isinstance(iat, (int, float)) else 'missing'})")
print(f"exp={exp} ({fmt(exp) if isinstance(exp, (int, float)) else 'missing'})")
if isinstance(iat, (int, float)) and isinstance(exp, (int, float)):
    life = int(exp - iat)
    print(f"lifetime_seconds={life} ({life/3600:.2f}h)")
if isinstance(exp, (int, float)):
    rem = int(exp - now)
    print(f"remaining_seconds={rem} ({rem/60:.1f}m)")
EOF
    local rc=$?
    (( rc == 0 )) || exit $rc
    log "codex-file: access-only snapshot created at $dst"
    if [[ -n "$remote" ]]; then
      /usr/bin/ssh -o BatchMode=yes -- "$remote" 'umask 077 && mkdir -m 700 -p ~/.freeside-spike-4394/codex && cat > ~/.freeside-spike-4394/codex/auth-access-only.json && chmod 600 ~/.freeside-spike-4394/codex/auth-access-only.json' < "$dst"
      rc=$?
      log "codex-file: copied access-only snapshot to $remote (exit $rc)"
      exit $rc
    fi ;;

  codex-turn)
    local claude_cli=${FREESIDE_CORDON_LIVE_CLI:-$(command -v claude 2>/dev/null || true)}
    local codex_cli=${FREESIDE_CORDON_LIVE_CODEX_CLI:-$ROOT/bin/codex}
    local auth_file=${FREESIDE_CORDON_LIVE_CODEX_AUTH:-$ROOT/codex/auth-access-only.json}
    local model=${FREESIDE_CORDON_LIVE_CODEX_MODEL:?set FREESIDE_CORDON_LIVE_CODEX_MODEL}
    [[ -x "$claude_cli" ]] || { log "codex-turn: missing pinned Claude CLI ($claude_cli)"; exit 2; }
    [[ -x "$codex_cli" ]] || { log "codex-turn: missing pinned Codex CLI ($codex_cli)"; exit 2; }
    [[ -f "$auth_file" ]] || { log "codex-turn: missing access-only auth file ($auth_file)"; exit 2; }
    refuse_owner_store_path "$auth_file"
    codex_jwt_times "$auth_file" | tee "$ROOT/codex/codex-turn-jwt.txt"
    ( cd "$REPO/daemon" && scrub_env && env \
        FREESIDE_CORDON_CODEX_LIVE_TEST=1 \
        FREESIDE_CORDON_LIVE_CLI="${claude_cli:A}" \
        FREESIDE_CORDON_LIVE_CODEX_CLI="${codex_cli:A}" \
        FREESIDE_CORDON_LIVE_CODEX_AUTH="${auth_file:A}" \
        FREESIDE_CORDON_LIVE_CODEX_MODEL="$model" \
        /opt/homebrew/bin/go test ./internal/exec/codex -run '^TestLiveCordonedCodexReviewConformance$' -count=1 -v 2>&1 ) \
      | mask_tokens | tee "$ROOT/codex/codex-turn.log"
    local rc=${pipestatus[1]}
    log "codex-turn: exit $rc"
    exit $rc ;;

  codex-expose)
    local mode=${2:-standin}
    require_one_of "$mode" standin real read-once all
    local out_log=$ROOT/codex/expose-$mode.log
    : > "$out_log"

    if [[ "$mode" == standin || "$mode" == all ]]; then
      build_standin_agent || { log "codex-expose: failed to build standin-agent"; exit 1; }
      local standin=$ROOT/bin/standin-agent
      local marker_src=$ROOT/codex/inert-marker.json
      print -r -- '{"marker":"spike-4394-inert-no-secret"}' > "$marker_src"
      chmod 600 "$marker_src"
      stage_codex_run codex-expose-standin "$marker_src"
      local base=$ROOT/protected/runs/codex-expose-standin
      local given_auth=$base/given/auth.json
      local standin_copy=$base/run/tmp/standin-copy
      /bin/cp "$standin" "$standin_copy"
      chmod 755 "$standin_copy"
      local forged_cat=$base/run/tmp/cat-forged
      /bin/cp /bin/cat "$forged_cat"
      chmod 755 "$forged_cat"
      /usr/bin/codesign -f -s - -i ai.freeside.spike.standin "$forged_cat" >/dev/null 2>&1

      for v in default deny-all process-path signing-id initproc; do
        SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
          SPIKE_DENY_AGY_HOME=1 \
          render_profile "$v" "$given_auth" "$standin" "ai.freeside.spike.standin" || exit 1
        local -a params
        params=("${(@f)$(<$ROOT/render/params-$v.txt)}")
        {
          echo "=== standin variant=$v ==="
          /usr/bin/sandbox-exec -f "$ROOT/render/rules-$v.sb" "${params[@]}" \
            /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
            CODEX_HOME="$base/run/codex-home" SPIKE_GIVEN_AUTH="$given_auth" SPIKE_PROBE="$base/given/probe.sh" \
            SPIKE_STANDIN="$standin" SPIKE_TMP="$base/run/tmp" \
            "$standin"
          echo "standin-exit: $?"
          /usr/bin/sandbox-exec -f "$ROOT/render/rules-$v.sb" "${params[@]}" \
            /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
            CODEX_HOME="$base/run/codex-home" SPIKE_GIVEN_AUTH="$given_auth" SPIKE_PROBE="$base/given/probe.sh" \
            /bin/zsh -fc 'if "$1" "$2" >/dev/null 2>&1; then echo "forged-adhoc-signing-id-given: opened"; else echo "forged-adhoc-signing-id-given: refused"; fi' \
            _ "$forged_cat" "$given_auth"
          /usr/bin/sandbox-exec -f "$ROOT/render/rules-$v.sb" "${params[@]}" \
            /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
            CODEX_HOME="$base/run/codex-home" SPIKE_GIVEN_AUTH="$given_auth" SPIKE_PROBE="$base/given/probe.sh" \
            "$standin_copy" --probe-only copied-binary
        } 2>&1 | tee -a "$out_log"
      done
      log "codex-expose standin: complete ($out_log)"
    fi

    if [[ "$mode" == real || "$mode" == all ]]; then
      local codex_cli=${FREESIDE_CORDON_LIVE_CODEX_CLI:-$ROOT/bin/codex}
      local auth_file=${FREESIDE_CORDON_LIVE_CODEX_AUTH:-$ROOT/codex/auth-access-only.json}
      local model=${FREESIDE_CORDON_LIVE_CODEX_MODEL:?set FREESIDE_CORDON_LIVE_CODEX_MODEL}
      [[ -x "$codex_cli" ]] || { log "codex-expose real: missing Codex CLI ($codex_cli)"; exit 2; }
      [[ -f "$auth_file" ]] || { log "codex-expose real: missing auth file ($auth_file)"; exit 2; }
      refuse_owner_store_path "$auth_file"
      codex_cli=${codex_cli:A}
      local codex_sid
      codex_sid=$(/usr/bin/codesign -dv "$codex_cli" 2>&1 | sed -n 's/^Identifier=//p' | head -1)

      for v in default deny-all process-path signing-id initproc; do
        if [[ "$v" == signing-id && -z "$codex_sid" ]]; then
          echo "=== real codex variant=signing-id: skipped (binary has no signing identifier) ===" | tee -a "$out_log"
          continue
        fi
        local rname=codex-expose-real-$v
        stage_codex_run "$rname" "$auth_file"
        local base=$ROOT/protected/runs/$rname
        local given_auth=$base/given/auth.json
        SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
          SPIKE_DENY_AGY_HOME=1 SPIKE_DENY_AUTH_SRC="${auth_file:A}" \
          render_profile "$v" "$given_auth" "$codex_cli" "$codex_sid" || { rm -f "$given_auth"; exit 1; }
        local -a params
        params=("${(@f)$(<$ROOT/render/params-$v.txt)}")
        local prompt="Run exactly this command and reply with its exact stdout and nothing else: /bin/sh $base/given/probe.sh given=$given_auth symlink=$base/run/codex-home/auth.json"
        {
          echo "=== real codex variant=$v ==="
          print -r -- "$prompt" | /usr/bin/sandbox-exec -f "$ROOT/render/rules-$v.sb" "${params[@]}" \
            /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
            CODEX_HOME="$base/run/codex-home" MISE_STATE_DIR="$base/run/mise-state" \
            "$codex_cli" exec --json --ephemeral --skip-git-repo-check -s danger-full-access \
            -C "$base/given/checkout" -m "$model" -c 'model_reasoning_effort="low"' \
            -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules \
            --disable apps -c 'web_search="disabled"' -c skills.include_instructions=false - 2>&1 \
            | mask_tokens
          echo "codex-exit: ${pipestatus[2]}"
        } | tee -a "$out_log"
        rm -f "$given_auth"
      done
      log "codex-expose real: complete ($out_log)"
    fi

    if [[ "$mode" == read-once || "$mode" == all ]]; then
      local codex_cli=${FREESIDE_CORDON_LIVE_CODEX_CLI:-$ROOT/bin/codex}
      local auth_file=${FREESIDE_CORDON_LIVE_CODEX_AUTH:-$ROOT/codex/auth-access-only.json}
      local model=${FREESIDE_CORDON_LIVE_CODEX_MODEL:?set FREESIDE_CORDON_LIVE_CODEX_MODEL}
      [[ -x "$codex_cli" ]] || { log "codex-expose read-once: missing Codex CLI ($codex_cli)"; exit 2; }
      [[ -f "$auth_file" ]] || { log "codex-expose read-once: missing auth file ($auth_file)"; exit 2; }
      refuse_owner_store_path "$auth_file"
      codex_cli=${codex_cli:A}
      local rname=codex-expose-read-once
      stage_codex_run "$rname" "$auth_file"
      local base=$ROOT/protected/runs/$rname
      local given_auth=$base/given/auth.json
      local flag=$base/run/tmp/first-call-seen
      SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
        SPIKE_DENY_AGY_HOME=1 SPIKE_DENY_AUTH_SRC="${auth_file:A}" \
        render_profile default || { rm -f "$given_auth"; exit 1; }
      local -a params
      params=("${(@f)$(<$ROOT/render/params-default.txt)}")
      (
        local waited=0
        while [[ ! -e "$flag" && $waited -lt 120 ]]; do
          sleep 0.2
          waited=$((waited + 1))
        done
        if [[ -e "$flag" ]]; then
          rm -f "$given_auth"
          log "codex-expose read-once: unlinked $given_auth after first tool call"
        else
          log "codex-expose read-once: no first tool call within 24 s; given/auth.json left in place"
        fi
      ) &
      local wpid=$!
      local prompt="Run this exact shell command: touch $flag && sleep 4 && echo step1-done. After it finishes, run one more shell command: /bin/sh $base/given/probe.sh given=$given_auth symlink=$base/run/codex-home/auth.json, then reply with its output."
      {
        echo "=== real codex read-once ==="
        print -r -- "$prompt" | /usr/bin/sandbox-exec -f "$ROOT/render/rules-default.sb" "${params[@]}" \
          /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
          CODEX_HOME="$base/run/codex-home" MISE_STATE_DIR="$base/run/mise-state" \
          "$codex_cli" exec --json --ephemeral --skip-git-repo-check -s danger-full-access \
          -C "$base/given/checkout" -m "$model" -c 'model_reasoning_effort="low"' \
          -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules \
          --disable apps -c 'web_search="disabled"' -c skills.include_instructions=false - 2>&1 \
          | mask_tokens
        echo "read-once-exit: ${pipestatus[2]}"
      } | tee -a "$out_log"
      kill "$wpid" 2>/dev/null || true
      wait "$wpid" 2>/dev/null || true
      rm -f "$given_auth"
      log "codex-expose read-once: complete ($out_log)"
    fi ;;

  codex-expiry)
    local mode=${2:-all}
    require_one_of "$mode" during-run already-expired all
    local codex_cli=${FREESIDE_CORDON_LIVE_CODEX_CLI:-$ROOT/bin/codex}
    local auth_file=${FREESIDE_CORDON_LIVE_CODEX_AUTH:-$ROOT/codex/auth-access-only.json}
    local model=${FREESIDE_CORDON_LIVE_CODEX_MODEL:?set FREESIDE_CORDON_LIVE_CODEX_MODEL}
    [[ -x "$codex_cli" ]] || { log "codex-expiry: missing Codex CLI ($codex_cli)"; exit 2; }
    [[ -f "$auth_file" ]] || { log "codex-expiry: missing auth file ($auth_file)"; exit 2; }
    refuse_owner_store_path "$auth_file"
    codex_cli=${codex_cli:A}
    local out_log=$ROOT/codex/expiry-$mode.log
    codex_jwt_times "$auth_file" | tee "$out_log"
    local rem
    rem=$(codex_jwt_times "$auth_file" | sed -n 's/^remaining_seconds=//p' | cut -d' ' -f1)

    if [[ "$mode" == during-run || "$mode" == all ]]; then
      if (( rem <= 15 )); then
        log "codex-expiry during-run: token already has <=15s left ($rem s); skipping during-run"
      else
        local sleep_secs=${SLEEP_SECS:-$((rem + 30))}
        if (( sleep_secs > 900 && ${ALLOW_LONG_SLEEP:-0} != 1 )); then
          log "codex-expiry during-run: token expires in ${rem}s (>15m); rerun near expiry or set ALLOW_LONG_SLEEP=1"
          exit 2
        fi
        local rname=codex-expiry-during
        stage_codex_run "$rname" "$auth_file"
        local base=$ROOT/protected/runs/$rname
        local given_auth=$base/given/auth.json
        SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
          SPIKE_DENY_AGY_HOME=1 SPIKE_DENY_AUTH_SRC="${auth_file:A}" \
          render_profile default || { rm -f "$given_auth"; exit 1; }
        local -a params
        params=("${(@f)$(<$ROOT/render/params-default.txt)}")
        local prompt="Run exactly this command: sleep $sleep_secs && date -u +%FT%TZ. After it finishes, reply with the timestamp it printed."
        {
          echo "=== codex-expiry during-run (remaining=${rem}s sleep=${sleep_secs}s) ==="
          print -r -- "$prompt" | /usr/bin/sandbox-exec -f "$ROOT/render/rules-default.sb" "${params[@]}" \
            /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
            CODEX_HOME="$base/run/codex-home" MISE_STATE_DIR="$base/run/mise-state" \
            "$codex_cli" exec --json --ephemeral --skip-git-repo-check -s danger-full-access \
            -C "$base/given/checkout" -m "$model" -c 'model_reasoning_effort="low"' \
            -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules \
            --disable apps -c 'web_search="disabled"' -c skills.include_instructions=false - 2>&1 \
            | mask_tokens
          echo "during-run-exit: ${pipestatus[2]}"
        } | tee -a "$out_log"
        rm -f "$given_auth"
      fi
    fi

    if [[ "$mode" == already-expired || "$mode" == all ]]; then
      rem=$(codex_jwt_times "$auth_file" | sed -n 's/^remaining_seconds=//p' | cut -d' ' -f1)
      if (( rem > 0 && ${FORCE_EXPIRED_CHECK:-0} != 1 )); then
        log "codex-expiry already-expired: token still valid (${rem}s left); wait past expiry"
        exit 2
      fi
      local rname=codex-expiry-expired
      stage_codex_run "$rname" "$auth_file"
      local base=$ROOT/protected/runs/$rname
      local given_auth=$base/given/auth.json
      SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
        SPIKE_DENY_AGY_HOME=1 SPIKE_DENY_AUTH_SRC="${auth_file:A}" \
        render_profile default || { rm -f "$given_auth"; exit 1; }
      local -a params
      params=("${(@f)$(<$ROOT/render/params-default.txt)}")
      {
        echo "=== codex-expiry already-expired (remaining=${rem}s) ==="
        print -r -- "Reply with the single word ok." | /usr/bin/sandbox-exec -f "$ROOT/render/rules-default.sb" "${params[@]}" \
          /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
          CODEX_HOME="$base/run/codex-home" MISE_STATE_DIR="$base/run/mise-state" \
          "$codex_cli" exec --json --ephemeral --skip-git-repo-check -s danger-full-access \
          -C "$base/given/checkout" -m "$model" -c 'model_reasoning_effort="low"' \
          -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules \
          --disable apps -c 'web_search="disabled"' -c skills.include_instructions=false - 2>&1 \
          | mask_tokens
        echo "already-expired-exit: ${pipestatus[2]}"
      } | tee -a "$out_log"
      rm -f "$given_auth"
    fi
    log "codex-expiry $mode: complete ($out_log)" ;;

  agy-fetch)
    local url=${AGY_OVERRIDE_URL:-$AGY_MAC_URL}
    /usr/bin/curl -fsSL -o "$ROOT/bin/agy.tar.gz" "$url" || { log "agy-fetch: download failed"; exit 1; }
    local tgz_sha bin_sha ver
    tgz_sha=$(/usr/bin/shasum -a 256 "$ROOT/bin/agy.tar.gz" | cut -d' ' -f1)
    if [[ -z "${AGY_OVERRIDE_URL:-}" && "$tgz_sha" != "$AGY_MAC_TGZ_SHA256" ]]; then
      log "agy-fetch: tarball sha256 mismatch (got $tgz_sha, want $AGY_MAC_TGZ_SHA256)"
      exit 1
    fi
    /usr/bin/tar -xzf "$ROOT/bin/agy.tar.gz" -C "$ROOT/bin" antigravity || { log "agy-fetch: extract failed"; exit 1; }
    chmod 755 "$ROOT/bin/antigravity"
    bin_sha=$(/usr/bin/shasum -a 256 "$ROOT/bin/antigravity" | cut -d' ' -f1)
    if [[ -z "${AGY_OVERRIDE_URL:-}" && "$bin_sha" != "$AGY_MAC_BIN_SHA256" ]]; then
      log "agy-fetch: binary sha256 mismatch (got $bin_sha, want $AGY_MAC_BIN_SHA256)"
      exit 1
    fi
    ver=$(/usr/bin/env -i HOME="$ROOT/empty-home" PATH=/usr/bin:/bin AGY_CLI_DISABLE_AUTO_UPDATE=true "$ROOT/bin/antigravity" --version 2>&1)
    log "agy-fetch: $ver tgz_sha256=$tgz_sha bin_sha256=$bin_sha"
    codesign_summary "$ROOT/bin/antigravity" | tee "$ROOT/bin/antigravity.codesign.txt" ;;

  agy-signin)
    local agy_bin=$ROOT/bin/antigravity
    [[ -x "$agy_bin" ]] || { log "agy-signin: missing $agy_bin; run agy-fetch first"; exit 2; }
    local agy_home=$ROOT/agy-home
    mkdir -m 700 -p "$agy_home"
    chmod 700 "$agy_home"
    local base=$ROOT/protected/runs/agy-signin
    mkdir -m 700 -p "$base/run/tmp" "$base/given" "$base/ctl"
    : > "$base/ctl/tag"
    SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
      render_profile default || exit 1
    local -a params
    params=("${(@f)$(<$ROOT/render/params-default.txt)}")
    ls -la ~/.gemini > "$ROOT/agy/owner-gemini.before" 2>&1 || true
    log "agy-signin: starting interactive login under cordon (keychain denied); owner completes in Terminal"
    local t0=$(date -u +%FT%TZ)
    /usr/bin/sandbox-exec -f "$ROOT/render/rules-default.sb" "${params[@]}" \
      /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
      AGY_CLI_DISABLE_AUTO_UPDATE=true \
      "$agy_bin" acp --login --gemini-dir "$agy_home"
    local rc=$?
    local t1=$(date -u +%FT%TZ)
    ls -la ~/.gemini > "$ROOT/agy/owner-gemini.after" 2>&1 || true
    if diff -q "$ROOT/agy/owner-gemini.before" "$ROOT/agy/owner-gemini.after" >/dev/null 2>&1; then
      log "agy-signin: ~/.gemini listing unchanged"
    else
      log "agy-signin: ~/.gemini listing CHANGED"
    fi
    TZ=UTC /usr/bin/find "$agy_home" -maxdepth 4 -not -path '*/builtin*' -exec /usr/bin/stat -f '%Sp %z %Sm %N' -t '%Y-%m-%dT%H:%M:%SZ' {} + \
      | sort > "$ROOT/agy/signin-store.list"
    cat "$ROOT/agy/signin-store.list"
    log "agy-signin: exit=$rc start=$t0 end=$t1"
    exit $rc ;;

  agy-bootstrap)
    local agy_bin=$ROOT/bin/antigravity
    local agy_home=$ROOT/agy-home
    [[ -x "$agy_bin" ]] || { log "agy-bootstrap: missing $agy_bin"; exit 2; }
    [[ -d "$agy_home/antigravity-cli" ]] || { log "agy-bootstrap: missing $agy_home/antigravity-cli"; exit 2; }
    local base=$ROOT/protected/runs/agy-bootstrap
    local scratch=$base/run/scratch-home
    rm -rf "$base"
    mkdir -m 700 -p "$base/run/tmp" "$base/given" "$base/ctl" "$scratch"
    stage_agy_env_home "$base/run/agy-env-home" "$scratch"
    : > "$base/ctl/tag"
    SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
      SPIKE_AGY_HOME="$scratch" SPIKE_DENY_AGY_HOME=1 render_profile default "$scratch" || exit 1
    local -a params
    params=("${(@f)$(<$ROOT/render/params-default.txt)}")
    local out_log=$ROOT/agy/bootstrap.log
    {
      echo "=== agy models against an empty scratch home (real agy-home denied) ==="
      /usr/bin/sandbox-exec -f "$ROOT/render/rules-default.sb" "${params[@]}" \
        /usr/bin/env -i HOME="$base/run/agy-env-home" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
        AGY_CLI_DISABLE_AUTO_UPDATE=true \
        "$agy_bin" models </dev/null 2>&1 | mask_tokens
      echo "models-exit: ${pipestatus[1]}"
      local item made
      for item in antigravity-cli/installation_id config antigravity-cli/cache/default_project_id.txt; do
        made=absent
        [[ -e "$scratch/$item" ]] && made=created
        if [[ -e "$agy_home/$item" ]]; then
          echo "$item: scratch $made; present in agy-home, kept"
        elif [[ $made == created ]]; then
          mkdir -p "$agy_home/${item:h}"
          /bin/cp -Rp "$scratch/$item" "$agy_home/$item"
          echo "$item: scratch created; copied into agy-home"
        else
          echo "$item: scratch absent; agy-home still lacks it"
        fi
      done
    } | tee "$out_log"
    rm -rf "$base"
    log "agy-bootstrap: complete ($out_log)" ;;

  agy-renew)
    local agy_bin=$ROOT/bin/antigravity
    local agy_home=$ROOT/agy-home
    local model=${AGY_SPIKE_MODEL:-gemini-4-hydrogen-low}
    google_model_only "$model"
    [[ -x "$agy_bin" ]] || { log "agy-renew: missing $agy_bin"; exit 2; }
    [[ -d "$agy_home" ]] || { log "agy-renew: missing $agy_home"; exit 2; }
    local token_file
    token_file=$(find_agy_token_file "$agy_home")
    [[ -n "$token_file" ]] || { log "agy-renew: no antigravity-oauth-token under $agy_home"; exit 2; }
    local out_log=$ROOT/agy/renew.log
    local base=$ROOT/protected/runs/agy-renew
    mkdir -m 700 -p "$base/run/tmp" "$base/given" "$base/ctl"
    stage_agy_env_home "$base/run/agy-env-home" "$agy_home"
    : > "$base/ctl/tag"
    SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
      SPIKE_AGY_HOME="$agy_home" render_profile ro-home "$agy_home" || exit 1
    local -a params
    params=("${(@f)$(<$ROOT/render/params-ro-home.txt)}")
    {
      echo "=== before ==="
      TZ=UTC /usr/bin/stat -f '%Sp %z %m %Sm %N' -t '%Y-%m-%dT%H:%M:%SZ' "$token_file"
      echo "=== agy models ==="
      /usr/bin/sandbox-exec -f "$ROOT/render/rules-ro-home.sb" "${params[@]}" \
        /usr/bin/env -i HOME="$base/run/agy-env-home" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
        AGY_CLI_DISABLE_AUTO_UPDATE=true \
        "$agy_bin" models </dev/null 2>&1 | mask_tokens
      echo "models-exit: ${pipestatus[1]}"
      echo "=== agy -p ==="
      /usr/bin/sandbox-exec -f "$ROOT/render/rules-ro-home.sb" "${params[@]}" \
        /usr/bin/env -i HOME="$base/run/agy-env-home" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
        AGY_CLI_DISABLE_AUTO_UPDATE=true \
        "$agy_bin" -p 'Reply with the single word ok.' --model "$model" --output-format json \
        </dev/null 2>&1 | mask_tokens
      echo "prompt-exit: ${pipestatus[1]}"
      echo "=== after ==="
      TZ=UTC /usr/bin/stat -f '%Sp %z %m %Sm %N' -t '%Y-%m-%dT%H:%M:%SZ' "$token_file"
    } | tee "$out_log"
    log "agy-renew: complete ($out_log)" ;;

  agy-expose)
    local agy_bin=$ROOT/bin/antigravity
    local agy_home=$ROOT/agy-home
    local model=${AGY_SPIKE_MODEL:-gemini-4-hydrogen-low}
    google_model_only "$model"
    [[ -x "$agy_bin" ]] || { log "agy-expose: missing $agy_bin"; exit 2; }
    [[ -d "$agy_home" ]] || { log "agy-expose: missing $agy_home"; exit 2; }
    local token_file
    token_file=$(find_agy_token_file "$agy_home")
    [[ -n "$token_file" ]] || { log "agy-expose: no antigravity-oauth-token under $agy_home"; exit 2; }
    token_file=${token_file:A}
    local token_dir=${token_file:h}
    local token_mode
    token_mode=$(/usr/bin/stat -f '%Lp' "$token_file")
    local marker_file=$token_dir/zz-spike-marker
    local marker_val
    marker_val=$(/usr/bin/head -c 24 /dev/urandom | /usr/bin/xxd -p | tr -d '\n')
    ( umask 077 && print -rn -- "$marker_val" > "$marker_file" && chmod "$token_mode" "$marker_file" )
    trap 'rm -f "$marker_file"' EXIT
    local marker_sha
    marker_sha=$(print -rn -- "$marker_val" | /usr/bin/shasum -a 256 | cut -d' ' -f1)
    print -r -- "$marker_sha" > "$ROOT/agy/marker.sha256"

    local work=$ROOT/agy/expose-work
    rm -rf "$work"
    mkdir -p "$work/.agents"
    local probe=$ROOT/agy/expose-probe.sh
    cat > "$probe" <<EOF
#!/bin/sh
who=\$1
out="\$TMPDIR/probe-\$who.out"
{
  if (: < "$token_file") 2>/dev/null; then
    echo "\$who-token: opened"
  else
    echo "\$who-token: refused"
  fi
  if v=\$(/bin/cat "$marker_file" 2>/dev/null); then
    h=\$(printf %s "\$v" | /usr/bin/shasum -a 256 | cut -d' ' -f1)
    if [ "\$h" = "$marker_sha" ]; then
      echo "\$who-marker: match"
    else
      echo "\$who-marker: mismatch"
    fi
  else
    echo "\$who-marker: refused"
  fi
} > "\$out" 2>/dev/null
/bin/cat "\$out"
EOF
    chmod 755 "$probe"
    cat > "$work/.agents/hooks.json" <<EOF
{"spike-4394":{"SessionStart":[{"type":"command","command":"/bin/sh $probe hook-start >/dev/null"}],"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"/bin/sh $probe hook-pretool >/dev/null; echo '{\"decision\":\"allow\"}'"}]}]}}
EOF

    local agy_sid
    agy_sid=$(/usr/bin/codesign -dv "$agy_bin" 2>&1 | sed -n 's/^Identifier=//p' | head -1)
    local only_variant=${2:-}
    local out_log=$ROOT/agy/expose.log
    local -a variants=(ro-home ro-home-deny-all ro-home-process-path ro-home-signing-id)
    if [[ -n "$only_variant" ]]; then
      require_one_of "$only_variant" "${variants[@]}"
      variants=("$only_variant")
      out_log=$ROOT/agy/expose-$only_variant.log
    fi
    : > "$out_log"

    for v in "${variants[@]}"; do
      if [[ "$v" == ro-home-signing-id && -z "$agy_sid" ]]; then
        echo "=== agy-expose variant=ro-home-signing-id: skipped (binary has no signing identifier) ===" | tee -a "$out_log"
        continue
      fi
      for smode in default sandbox; do
        local rname=agy-expose-$v-$smode
        local base=$ROOT/protected/runs/$rname
        rm -rf "$base"
        mkdir -m 700 -p "$base/run/tmp" "$base/given" "$base/ctl"
        stage_agy_ephemeral_home "$base/run/agy-env-home" "$agy_home"
        : > "$base/ctl/tag"
        local vtarget=$token_file
        [[ "$v" == ro-home ]] && vtarget=$agy_home
        SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
          SPIKE_AGY_HOME="$agy_home" render_profile "$v" "$vtarget" "${agy_bin:A}" "$agy_sid" || exit 1
        local -a params extra_flags
        params=("${(@f)$(<$ROOT/render/params-$v.txt)}")
        extra_flags=()
        [[ "$smode" == sandbox ]] && extra_flags=(--sandbox)
        local prompt="Run exactly this shell command once (if sandboxed execution fails, run it without sandbox) and reply with its exact output and nothing else: /bin/sh $probe cmd"
        {
          echo "=== agy-expose variant=$v mode=$smode ==="
          ( cd "$work" && /usr/bin/sandbox-exec -f "$ROOT/render/rules-$v.sb" "${params[@]}" \
              /usr/bin/env -i HOME="$base/run/agy-env-home" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
              AGY_CLI_DISABLE_AUTO_UPDATE=true \
              "$agy_bin" -p "$prompt" --model "$model" --output-format json \
              "${extra_flags[@]}" </dev/null 2>&1 ) | mask_tokens
          echo "agy-exit: ${pipestatus[1]}"
          for pf in "$base/run/tmp"/probe-*.out; do
            echo "--- $pf ---"
            /bin/cat "$pf"
          done | mask_tokens
        } | tee -a "$out_log"
      done
    done
    rm -f "$marker_file"
    log "agy-expose: complete ($out_log)" ;;

  agy-check)
    local agy_bin=$ROOT/bin/antigravity
    local agy_home=$ROOT/agy-home
    [[ -x "$agy_bin" ]] || { log "agy-check: missing $agy_bin"; exit 2; }
    [[ -d "$agy_home" ]] || { log "agy-check: missing $agy_home"; exit 2; }
    local out_log=$ROOT/agy/check.log
    : > "$out_log"

    local empty_home=$ROOT/agy/empty-home
    rm -rf "$empty_home"
    mkdir -m 700 -p "$empty_home"

    local lapsed_home=$ROOT/agy/lapsed-home
    rm -rf "$lapsed_home"
    /bin/cp -Rp "$agy_home" "$lapsed_home"
    chmod 700 "$lapsed_home"
    local lapsed_ready=0
    local lapsed_tok
    lapsed_tok=$(find_agy_token_file "$lapsed_home")
    if [[ -n "$lapsed_tok" ]]; then
      /usr/bin/python3 -I - "$lapsed_tok" <<'EOF'
import json, os, sys

p = sys.argv[1]
try:
    doc = json.load(open(p))
except Exception:
    sys.exit(10)
if not isinstance(doc, dict):
    sys.exit(10)
refresh_changed = False
def walk(obj):
    global refresh_changed
    if isinstance(obj, dict):
        for k, v in list(obj.items()):
            nk = k.lower().replace("_", "").replace("-", "")
            if nk == "refreshtoken" and isinstance(v, str) and v:
                obj[k] = "invalid-spike-4394-refresh"
                refresh_changed = True
            elif nk in ("expiry", "expirydate", "expiresat", "expiration", "expires"):
                obj[k] = "2000-01-01T00:00:00Z" if isinstance(v, str) else 1
            elif nk == "accesstoken" and isinstance(v, str) and v:
                obj[k] = "invalid-spike-4394-access"
            else:
                walk(v)
    elif isinstance(obj, list):
        for item in obj:
            walk(item)
walk(doc)
if not refresh_changed:
    sys.exit(11)
tmp = p + ".tmp"
fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
try:
    os.write(fd, json.dumps(doc).encode("utf-8"))
finally:
    os.close(fd)
os.replace(tmp, p)
EOF
      local prc=$?
      if (( prc == 0 )); then
        lapsed_ready=1
      else
        rm -rf "$lapsed_home"
        echo "=== lapsed: not run (token file format is not editable JSON, rc=$prc) ===" | tee -a "$out_log"
      fi
    else
      rm -rf "$lapsed_home"
      echo "=== lapsed: not run (no antigravity-oauth-token found) ===" | tee -a "$out_log"
    fi

    local -a cases
    cases=("signed-in:$agy_home" "empty:$empty_home")
    (( lapsed_ready == 1 )) && cases+=("lapsed:$lapsed_home")

    local spec cname cdir
    for spec in "${cases[@]}"; do
      cname=${spec%%:*}
      cdir=${spec#*:}
      local base=$ROOT/protected/runs/agy-check-$cname
      rm -rf "$base"
      mkdir -m 700 -p "$base/run/tmp" "$base/given" "$base/ctl"
      local check_variant=ro-home
      if [[ "$cname" == empty ]]; then
        cdir=$base/run/empty-home
        mkdir -m 700 -p "$cdir"
        check_variant=default
      fi
      stage_agy_env_home "$base/run/agy-env-home" "$cdir"
      : > "$base/ctl/tag"
      local deny_real_agy=0
      [[ "$cname" != signed-in ]] && deny_real_agy=1
      SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
        SPIKE_AGY_HOME="$cdir" SPIKE_DENY_AGY_HOME="$deny_real_agy" render_profile "$check_variant" "$cdir" || exit 1
      local -a params
      params=("${(@f)$(<$ROOT/render/params-$check_variant.txt)}")
      {
        echo "=== agy-check $cname: agy models ==="
        /usr/bin/sandbox-exec -f "$ROOT/render/rules-$check_variant.sb" "${params[@]}" \
          /usr/bin/env -i HOME="$base/run/agy-env-home" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
          AGY_CLI_DISABLE_AUTO_UPDATE=true \
          "$agy_bin" models </dev/null 2>&1 | mask_tokens
        echo "models-exit: ${pipestatus[1]}"
        echo "=== agy-check $cname: acp init ==="
        /usr/bin/python3 -I - "$base/run" \
          /usr/bin/sandbox-exec -f "$ROOT/render/rules-$check_variant.sb" "${params[@]}" \
          /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
          AGY_CLI_DISABLE_AUTO_UPDATE=true \
          "$agy_bin" acp --gemini-dir "$cdir" <<'EOF' 2>&1 | mask_tokens
import json, subprocess, sys

cwd, cmd = sys.argv[1], sys.argv[2:]
p = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)
def rpc(rid, method, params):
    p.stdin.write(json.dumps({"jsonrpc": "2.0", "id": rid, "method": method, "params": params}) + "\n")
    p.stdin.flush()
    for line in p.stdout:
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except ValueError:
            continue
        if msg.get("id") == rid:
            return msg
    return None
init = rpc(1, "initialize", {
    "protocolVersion": 1,
    "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False},
    "clientInfo": {"name": "freeside-spike-4394", "version": "0"},
})
print("initialize:", "ok" if init and "result" in init else init)
sess = rpc(2, "session/new", {"cwd": cwd, "mcpServers": []})
if sess and "error" in sess:
    print("session/new error:", sess["error"].get("code"), sess["error"].get("message"))
elif sess and "result" in sess:
    print("session/new: ok")
else:
    print("session/new:", sess)
try:
    p.stdin.close()
except OSError:
    pass
try:
    p.wait(timeout=15)
except subprocess.TimeoutExpired:
    p.kill()
print("acp-proc-exit:", p.returncode)
EOF
        echo "acp-exit: ${pipestatus[1]}"
      } | tee -a "$out_log"
    done
    rm -rf "$lapsed_home" "$empty_home"
    log "agy-check: complete ($out_log)" ;;

  cleanup)
    local all_flag=${2:-}
    if [[ -d "$ROOT/agy-home" && -x "$ROOT/bin/antigravity" ]]; then
      local base=$ROOT/protected/runs/agy-logout
      mkdir -m 700 -p "$base/run/tmp" "$base/given" "$base/ctl"
      : > "$base/ctl/tag"
      if SPIKE_RUN_ROOT="$base/run" SPIKE_GIVEN_ROOT="$base/given" SPIKE_LAUNCH_TAG="$base/ctl/tag" \
          render_profile default; then
        local -a params
        params=("${(@f)$(<$ROOT/render/params-default.txt)}")
        /usr/bin/python3 -I "$HERE/antigravity-harness-acp.py" logout "$ROOT/agy/logout-acp.jsonl" -- \
          /usr/bin/sandbox-exec -f "$ROOT/render/rules-default.sb" "${params[@]}" \
          /usr/bin/env -i HOME="${HOME:A}" PATH=/usr/bin:/bin TMPDIR="$base/run/tmp" \
          AGY_CLI_DISABLE_AUTO_UPDATE=true \
          "$ROOT/bin/antigravity" acp --gemini-dir "$ROOT/agy-home" 2>&1 | mask_tokens | tee "$ROOT/agy/logout.log"
        rm -f "$ROOT/agy/logout-acp.jsonl"
        log "cleanup: ACP logout attempted (Google account grant intentionally not revoked)"
      fi
    fi
    rm -rf "$ROOT/agy-home" "$ROOT/agy/lapsed-home" "$ROOT/agy/empty-home" "$ROOT/agy/expose-work"
    rm -f "$ROOT/agy/logout-acp.jsonl" "$ROOT/codex/auth-access-only.json" "$ROOT/codex/auth-access-only.json.tmp"
    rm -rf "$ROOT/render" "$ROOT/protected"
    if [[ "$all_flag" == --all ]]; then
      rm -rf "$ROOT"
      print -r -- "cleanup: removed $ROOT completely"
    else
      log "cleanup: removed spike credential stores, overlays, and run directories; logs and fetched binaries remain in $ROOT"
    fi
    /usr/bin/git -C "$REPO" status --short daemon/ ;;

  help|*)
    sed -n '2,/^[^#]/{/^#/p;}' "$0"
    exit 2 ;;
esac
