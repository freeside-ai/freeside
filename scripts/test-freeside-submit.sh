#!/usr/bin/env bash
# test-freeside-submit.sh — hermetic suite for the freeside-submit client.
#
# Runs skills/freeside-submit/scripts/freeside_submit.py with python3 -I
# against stand-ins only: a loopback stub Signet, a fake `gh` that answers
# from fixture files, and a fake `security` that logs its argv and stdin and
# keeps the keychain in a file. HOME and XDG_CONFIG_HOME point inside a
# temporary directory, and HTTP_PROXY points at a closed port so a client
# that honored it would fail. A launcher sets sys.platform before
# runpy.run_path, so the macOS keychain arm and the file arm both run on any
# host without a test switch in the client. It imports urllib.request first,
# under the host's real platform, because that module chooses its proxy
# reader by platform at import and the macOS one exists only on a Mac. No network, no real keychain,
# and nothing written outside the temporary directory.
#
# Exit code: 0 when every assertion passes, 1 otherwise.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
CLIENT=$SCRIPT_DIR/../skills/freeside-submit/scripts/freeside_submit.py

TMP=$(mktemp -d)
STUB_PID=''
cleanup() {
  if [ -n "$STUB_PID" ]; then
    kill "$STUB_PID" 2>/dev/null || true
    wait "$STUB_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP"
}
trap cleanup EXIT

TOKEN='fsd1.ZmFrZS1kZXZpY2U.fakeSecretForSubmitTests_0123'
CODE='483911'
REPO='Freeside-AI/Freeside'

pass=0
fail=0
case_number=0
CASE=''
OUT=''
RC=0

mkdir -p "$TMP/bin" "$TMP/gh" "$TMP/home"

cat >"$TMP/bin/gh" <<'SH'
#!/usr/bin/env bash
d=$FAKE_GH_DIR
printf '%s\n' "$*" >>"$d/argv.log"
f=''
case "$1 $2" in
  "repo view") f=$d/repo ;;
  "issue view") f=$d/issue-$3 ;;
  "api graphql")
    for a in "$@"; do
      case $a in number=*) f=$d/graphql-${a#number=} ;; esac
    done
    ;;
  "api --paginate")
    n=${3%/comments}
    f=$d/comments-${n##*/}
    ;;
esac
if [ -z "$f" ] || [ ! -f "$f" ]; then
  echo "fake gh: no fixture for: $*" >&2
  exit 1
fi
cat "$f"
SH

cat >"$TMP/bin/security" <<'SH'
#!/usr/bin/env bash
d=$FAKE_SECURITY_DIR
printf '%s\n' "$*" >>"$d/argv.log"
if [ "$1" = -i ]; then
  input=$(cat)
  printf '%s\n' "$input" >>"$d/stdin.log"
  item=$d/keychain
  case $input in *" -a pairing-probe "*) item=$d/probe ;; esac
  if [ -e "$d/locked" ] || { [ -e "$d/lock-after-probe" ] && [ "$item" = "$d/keychain" ]; }; then
    echo 'security: SecKeychainItemCreateFromContent (<default>): User interaction is not allowed.' >&2
    echo 'add-generic-password: returned 1' >&2
    exit 1
  fi
  printf '%s\n' "${input##* -w }" >"$item"
  exit 0
fi
if [ "$1" = delete-generic-password ]; then
  case " $* " in
    *" -a pairing-probe "*)
      if [ -f "$d/probe" ]; then
        rm -f "$d/probe"
        exit 0
      fi
      ;;
  esac
  echo 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.' >&2
  exit 44
fi
if [ "$1" = find-generic-password ]; then
  if [ -e "$d/locked" ]; then
    echo 'security: SecKeychainSearchCopyNext: User interaction is not allowed.' >&2
    exit 36
  fi
  if [ ! -f "$d/keychain" ]; then
    echo 'security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.' >&2
    exit 44
  fi
  cat "$d/keychain"
  exit 0
fi
echo "fake security: unexpected $*" >&2
exit 1
SH
chmod +x "$TMP/bin/gh" "$TMP/bin/security"

cat >"$TMP/launch.py" <<'PY'
import runpy
import sys
import urllib.request

sys.platform = sys.argv[1]
client = sys.argv[2]
sys.argv = [client] + sys.argv[3:]
runpy.run_path(client, run_name="__main__")
PY

cat >"$TMP/stub.py" <<'PY'
import http.server
import json
import os
import sys

state_dir = sys.argv[1]
scenario_path = os.path.join(state_dir, "scenario.json")
counts = {}
seen = {"text": None}


def respond_for(key):
    with open(scenario_path, encoding="utf-8") as handle:
        text = handle.read()
    if text != seen["text"]:
        seen["text"] = text
        counts.clear()
    responses = json.loads(text).get(key)
    if not responses:
        return {"status": 599, "body": {"message": "no scenario for " + key}}
    index = counts.get(key, 0)
    counts[key] = index + 1
    return responses[min(index, len(responses) - 1)]


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def handle_any(self, method):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        body = json.loads(raw) if raw else None
        key = method + " " + self.path
        if method == "POST" and self.path == "/commands" and isinstance(body, dict):
            key += "#" + body["payload"]["source"].rsplit("/", 1)[-1]
        with open(os.path.join(state_dir, "requests.jsonl"), "a", encoding="utf-8") as log:
            log.write(json.dumps({
                "method": method,
                "path": self.path,
                "authorization": self.headers.get("Authorization"),
                "body": body,
            }) + "\n")
        answer = respond_for(key)
        if "raw" in answer:
            self.wfile.write(answer["raw"].encode("utf-8"))
            return
        payload = json.dumps(answer.get("body")).encode("utf-8") if "body" in answer else b""
        self.send_response(answer["status"])
        for name, value in answer.get("headers", {}).items():
            self.send_header(name, value)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def do_GET(self):
        self.handle_any("GET")

    def do_POST(self):
        self.handle_any("POST")


server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(os.path.join(state_dir, "port.tmp"), "w", encoding="utf-8") as handle:
    handle.write(str(server.server_address[1]))
os.rename(os.path.join(state_dir, "port.tmp"), os.path.join(state_dir, "port"))
server.serve_forever()
PY

mkdir -p "$TMP/stub"
printf '{}\n' >"$TMP/stub/scenario.json"
python3 -I "$TMP/stub.py" "$TMP/stub" &
STUB_PID=$!
for _ in $(seq 1 100); do
  [ -f "$TMP/stub/port" ] && break
  sleep 0.1
done
[ -f "$TMP/stub/port" ] || {
  echo "stub Signet didn't start" >&2
  exit 1
}
PORT=$(cat "$TMP/stub/port")
BASE=http://127.0.0.1:$PORT
CLOSED=http://127.0.0.1:9

report_failure() {
  fail=$((fail + 1))
  echo "FAIL [$CASE]: $*"
  printf '%s\n' "$OUT" | sed 's/^/    | /'
}

assert_rc() {
  if [ "$RC" -eq "$1" ]; then
    pass=$((pass + 1))
  else
    report_failure "expected exit $1, got $RC"
  fi
}

assert_contains() {
  if printf '%s\n' "$OUT" | grep -qF -- "$1"; then
    pass=$((pass + 1))
  else
    report_failure "expected output to contain: $1"
  fi
}

assert_not_contains() {
  if printf '%s\n' "$OUT" | grep -qF -- "$1"; then
    report_failure "expected output not to contain: $1"
  else
    pass=$((pass + 1))
  fi
}

assert_true() {
  local message=$1
  shift
  if "$@"; then
    pass=$((pass + 1))
  else
    report_failure "$message"
  fi
}

assert_absent() {
  local message=$1 needle=$2
  shift 2
  if grep -rqF -- "$needle" "$@"; then
    report_failure "$message"
  else
    pass=$((pass + 1))
  fi
}

assert_py() {
  local message=$1 program=$2
  shift 2
  if python3 -I -c "$program" "$@" >"$TMP/py.out" 2>&1; then
    pass=$((pass + 1))
  else
    report_failure "$message: $(cat "$TMP/py.out")"
  fi
}

keep_security_argv() {
  if [ -f "$TMP/security/argv.log" ]; then
    cat "$TMP/security/argv.log" >>"$TMP/all-security-argv.log"
  fi
}

begin_case() {
  case_number=$((case_number + 1))
  CASE=$(printf '%02d %s' "$case_number" "$1")
  echo "case: $CASE"
  keep_security_argv
  rm -rf "${TMP:?}/home" "${TMP:?}/gh" "${TMP:?}/security"
  mkdir -p "$TMP/home/.config" "$TMP/gh" "$TMP/security"
  rm -f "$TMP/stub/requests.jsonl"
  touch "$TMP/stub/requests.jsonl"
  printf '%s\n' "$REPO" >"$TMP/gh/repo"
}

scenario() {
  python3 -I -c 'import json, sys; d = json.loads(sys.argv[2]); d["case"] = sys.argv[1]; print(json.dumps(d))' \
    "$case_number" "$1" >"$TMP/stub/scenario.json"
}

run_client() {
  local platform=$1 input=$2
  shift 2
  set +e
  OUT=$(printf '%s' "$input" | env -i \
    PATH="$TMP/bin:/usr/bin:/bin" \
    HOME="$TMP/home" \
    XDG_CONFIG_HOME="$TMP/home/.config" \
    HTTP_PROXY=http://127.0.0.1:9 \
    HTTPS_PROXY=http://127.0.0.1:9 \
    http_proxy=http://127.0.0.1:9 \
    FAKE_GH_DIR="$TMP/gh" \
    FAKE_SECURITY_DIR="$TMP/security" \
    python3 -I "$TMP/launch.py" "$platform" "$CLIENT" "$@" 2>&1)
  RC=$?
  set -e
  printf '%s\n' "$OUT" >>"$TMP/all-output.log"
}

pair_config() {
  mkdir -p "$TMP/home/.config/freeside-submit"
  printf '{"base_url": "%s", "device_id": "device-7"}\n' "$1" >"$TMP/home/.config/freeside-submit/config.json"
  printf '%s\n' "$TOKEN" >"$TMP/security/keychain"
}

grant() {
  printf '{"POST /pairing": [{"status": 201, "body": {"device_token": "%s", "device": {"as_of_revision": 1, "entity_version": 1, "device": {"id": "device-7", "display_name": "x", "status": "active", "scope": "%s"}}, "ntfy_subscription": {"server_url": "https://ntfy.invalid", "topic": "t"}, "facts": {"host_display_name": "h", "code_expires_at": "2026-01-01T00:00:00Z", "connection_mode": "tailnet", "granted_scope": "%s"}}}]}' \
    "$TOKEN" "$1" "$1"
}

open_revision() {
  printf '{"GET /health": [{"status": 200, "body": {}}], "GET /sync/revision": [{"status": 200, "body": {"sync_epoch": "e", "revision": 1, "lineup_revision": null, "unattended_operation": {"admission": "open", "stops": []}, "projects": [{"project_id": "other", "display_name": {"text": "x/y", "source": "name"}, "repo": "x/y"}, {"project_id": "freeside", "display_name": {"text": "freeside-ai/freeside", "source": "name"}, "repo": "freeside-ai/freeside"}]}}]%s}' "$1"
}

open_issue() {
  printf '{"data": {"repository": {"issue": {"state": "OPEN", "closedByPullRequestsReferences": {"nodes": []}, "timelineItems": {"nodes": []}}}}}\n' >"$TMP/gh/graphql-$1"
  : >"$TMP/gh/comments-$1"
}

future=$(python3 -I -c 'import datetime as d; print((d.datetime.now(d.timezone.utc) + d.timedelta(hours=5)).strftime("%Y-%m-%dT%H:%MZ"))')
past=$(python3 -I -c 'import datetime as d; print((d.datetime.now(d.timezone.utc) - d.timedelta(hours=5)).strftime("%Y-%m-%dT%H:%MZ"))')
recent=$(python3 -I -c 'import datetime as d; print((d.datetime.now(d.timezone.utc) - d.timedelta(hours=2)).strftime("%Y-%m-%dT%H:%M:%SZ"))')
stale=$(python3 -I -c 'import datetime as d; print((d.datetime.now(d.timezone.utc) - d.timedelta(hours=49)).strftime("%Y-%m-%dT%H:%M:%SZ"))')

begin_case "the client compiles on this python3"
set +e
OUT=$(python3 -I -c 'import py_compile, sys; py_compile.compile(sys.argv[1], cfile=sys.argv[2], doraise=True)' \
  "$CLIENT" "$TMP/client.pyc" 2>&1)
RC=$?
set -e
assert_rc 0

begin_case "pairing on a Mac reads the code from stdin and keeps the token in the keychain only"
scenario "$(grant submit_only)"
run_client darwin "$CODE"$'\n' pair --url "$BASE/"
assert_rc 0
assert_contains 'Paired as device device-7 (submit_only)'
assert_not_contains "$CODE"
assert_true "the keychain holds the token" grep -qxF "$TOKEN" "$TMP/security/keychain"
assert_true "the token went to security -i on stdin" grep -qF -- "-w $TOKEN" "$TMP/security/stdin.log"
assert_true "the probe item was removed" test ! -e "$TMP/security/probe"
assert_true "the probe item was deleted by account" grep -qE -- '^delete-generic-password .*-a pairing-probe' "$TMP/security/argv.log"
assert_absent "no file under the config directory holds the token" "$TOKEN" "$TMP/home/.config/freeside-submit"
assert_true "no token file on a Mac" test ! -e "$TMP/home/.config/freeside-submit/token"
assert_py "the config is private and names the base URL and device" '
import json, os, stat, sys
d = sys.argv[1]
assert stat.S_IMODE(os.stat(d).st_mode) == 0o700, oct(os.stat(d).st_mode)
p = os.path.join(d, "config.json")
assert stat.S_IMODE(os.stat(p).st_mode) == 0o600, oct(os.stat(p).st_mode)
assert json.load(open(p)) == {"base_url": sys.argv[2], "device_id": "device-7"}
' "$TMP/home/.config/freeside-submit" "$BASE"
assert_py "the pairing request carried the code and a display name" '
import json, sys
r = [json.loads(l) for l in open(sys.argv[1])]
assert [(x["method"], x["path"]) for x in r] == [("POST", "/pairing")], r
assert r[0]["body"]["pairing_code"] == sys.argv[2], r[0]
assert r[0]["body"]["display_name"].startswith("freeside-submit on "), r[0]
assert r[0]["authorization"] is None
' "$TMP/stub/requests.jsonl" "$CODE"

begin_case "pairing refuses a grant that isn't submit_only"
scenario "$(grant operator)"
run_client darwin "$CODE"$'\n' pair --url "$BASE"
assert_rc 3
assert_contains "scope 'operator', not submit_only"
assert_contains "Revoke device 'device-7'"
assert_true "nothing reached the keychain" test ! -e "$TMP/security/keychain"
assert_true "no config was written" test ! -e "$TMP/home/.config/freeside-submit/config.json"

begin_case "pairing refuses a used or expired code"
scenario '{"POST /pairing": [{"status": 403, "body": {"message": "pairing refused"}}]}'
run_client darwin "$CODE"$'\n' pair --url "$BASE"
assert_rc 3
assert_contains 'unknown, expired, or already used'
assert_not_contains "$CODE"

begin_case "pairing on a locked Mac keychain stops before it redeems the code"
scenario "$(grant submit_only)"
touch "$TMP/security/locked"
run_client darwin "$CODE"$'\n' pair --url "$BASE"
assert_rc 3
assert_contains 'login keychain is locked'
assert_contains 'security unlock-keychain'
assert_not_contains 'already enrolled device'
assert_true "no request reached Signet" test ! -s "$TMP/stub/requests.jsonl"
assert_true "no file under the config directory" test -z "$(ls -A "$TMP/home/.config/freeside-submit" 2>/dev/null)"

begin_case "a keychain that locks after the probe names the enrolled device to revoke"
scenario "$(grant submit_only)"
touch "$TMP/security/lock-after-probe"
run_client darwin "$CODE"$'\n' pair --url "$BASE"
assert_rc 3
assert_contains 'login keychain is locked'
assert_contains 'already enrolled device device-7; revoke it from an operator device'
assert_true "no file under the config directory" test -z "$(ls -A "$TMP/home/.config/freeside-submit" 2>/dev/null)"

begin_case "pairing elsewhere keeps the token in a private file"
scenario "$(grant submit_only)"
run_client linux "$CODE"$'\n' pair --url "$BASE"
assert_rc 0
assert_true "security never ran" test ! -e "$TMP/security/argv.log"
assert_py "the token file is 0600 and holds the token" '
import os, stat, sys
p = os.path.join(sys.argv[1], "token")
assert stat.S_IMODE(os.stat(p).st_mode) == 0o600, oct(os.stat(p).st_mode)
assert open(p).read().strip() == sys.argv[2]
' "$TMP/home/.config/freeside-submit" "$TOKEN"

begin_case "pairing refuses a URL with a path or credentials"
run_client darwin "$CODE"$'\n' pair --url "$BASE/api"
assert_rc 2
assert_contains 'no path, query, or credentials'
run_client darwin "$CODE"$'\n' pair --url "http://user:pw@127.0.0.1:$PORT"
assert_rc 2

begin_case "submitting unpaired prints the pairing steps"
run_client darwin '' submit 1
assert_rc 2
assert_contains 'pairing-code -state-dir'
assert_contains '-scope submit_only'
assert_contains 'pair --url <api_url>'

begin_case "an unreachable daemon fails fast"
pair_config "$CLOSED"
run_client darwin '' submit 1
assert_rc 3
assert_contains "can't reach Signet at $CLOSED"

begin_case "a malformed HTTP answer fails fast"
pair_config "$BASE"
scenario '{"GET /health": [{"raw": "not http at all\r\n\r\n"}]}'
run_client darwin '' submit 1
assert_rc 3
assert_contains "can't reach Signet at $BASE"
assert_not_contains 'Traceback'

begin_case "a refused token fails fast"
pair_config "$BASE"
scenario '{"GET /health": [{"status": 200, "body": {}}], "GET /sync/revision": [{"status": 401, "body": {"message": "unauthorized"}}]}'
run_client darwin '' submit 1
assert_rc 3
assert_contains 'refused the stored token (401)'
assert_contains 'pairing-code -state-dir'
assert_py "the revision read carried the bearer token" '
import json, sys
r = [json.loads(l) for l in open(sys.argv[1])]
assert r[-1]["path"] == "/sync/revision" and r[-1]["authorization"] == "Bearer " + sys.argv[2], r
assert r[0]["path"] == "/health" and r[0]["authorization"] is None, r
' "$TMP/stub/requests.jsonl" "$TOKEN"

begin_case "a daemon without the project list fails fast"
pair_config "$BASE"
scenario '{"GET /health": [{"status": 200, "body": {}}], "GET /sync/revision": [{"status": 200, "body": {"unattended_operation": {"admission": "open", "stops": []}}}]}'
run_client darwin '' submit 1
assert_rc 3
assert_contains 'predates #4496'

begin_case "closed admission fails fast and names each stop"
pair_config "$BASE"
scenario '{"GET /health": [{"status": 200, "body": {}}], "GET /sync/revision": [{"status": 200, "body": {"projects": [], "unattended_operation": {"admission": "stopped", "stops": [{"kind": "operator_stop"}, {"kind": "update_drain"}]}}}]}'
run_client darwin '' submit 1
assert_rc 3
assert_contains 'admission: stopped; stops: operator_stop, update_drain'

begin_case "a repository the daemon doesn't serve fails fast"
pair_config "$BASE"
scenario "$(open_revision '')"
printf 'someone/else\n' >"$TMP/gh/repo"
run_client darwin '' submit 1
assert_rc 3
assert_contains 'serves no project for someone/else (it serves: freeside-ai/freeside, x/y)'

begin_case "a redirect is refused, not followed"
pair_config "$BASE"
scenario "{\"GET /health\": [{\"status\": 200, \"body\": {}}], \"GET /sync/revision\": [{\"status\": 307, \"headers\": {\"Location\": \"$BASE/elsewhere\"}}]}"
run_client darwin '' submit 1
assert_rc 3
assert_contains 'answered a redirect (307); refused'
assert_absent "nothing requested the redirect target" /elsewhere "$TMP/stub/requests.jsonl"

begin_case "submission skips ineligible issues and submits the rest"
pair_config "$BASE"
scenario "$(open_revision ', "POST /commands#4": [{"status": 200, "body": {"record": {"kind": "submit_task", "task_id": "task-4"}, "revision": 9}}], "POST /commands#7": [{"status": 409, "body": {"message": "dup", "reason": "unfinished_duplicate", "task_id": "task-old"}}], "POST /commands#8": [{"status": 200, "body": {"record": {"kind": "submit_task", "task_id": "task-8"}, "revision": 10}}], "POST /commands#9": [{"status": 200, "body": {"record": {"kind": "submit_task", "task_id": "task-9"}, "revision": 11}}], "POST /commands#11": [{"status": 200, "body": {"record": {"kind": "submit_task", "task_id": "task-11"}, "revision": 12}}]')"
for n in 1 2 3 4 5 6 7 8 9 10 11; do open_issue "$n"; done
printf '{"data": {"repository": {"issue": {"state": "CLOSED", "closedByPullRequestsReferences": {"nodes": []}}}}}\n' >"$TMP/gh/graphql-1"
printf '{"data": {"repository": {"issue": {"state": "OPEN", "closedByPullRequestsReferences": {"nodes": [{"number": 90, "state": "OPEN"}]}}}}}\n' >"$TMP/gh/graphql-2"
python3 -I - "$TMP/gh" "$future" "$past" "$recent" "$stale" <<'PY'
import json, os, sys
d, future, past, recent, stale = sys.argv[1:]
def claim(expires, claim="a session, branch `feat/x`"):
    return "<!-- work-claim:v1 -->\n\n**Claim:** " + claim + "\n**Expires:** " + expires
def write(n, comments):
    with open(os.path.join(d, "comments-" + n), "w") as f:
        for c in comments:
            f.write(json.dumps(c) + "\n")
write("3", [{"body": claim(future), "created_at": recent, "author_association": "MEMBER", "user_type": "User"}])
write("4", [{"body": claim(past), "created_at": stale, "author_association": "OWNER", "user_type": "User"}])
write("5", [{"body": claim("none", "freeside-task-abc"), "created_at": recent, "author_association": "NONE", "user_type": "Bot"}])
write("6", [{"body": "<!-- freeside-planning-reservation:v1 -->\nPlan: #6", "created_at": recent, "author_association": "COLLABORATOR", "user_type": "User"}])
write("7", [{"body": "<!-- freeside-planning-reservation:v1 -->\nPlan: #7", "created_at": stale, "author_association": "MEMBER", "user_type": "User"}])
write("8", [{"body": claim(future), "created_at": recent, "author_association": "NONE", "user_type": "User"}])
quoted = "A claim starts `<!-- work-claim:v1 -->`, like this:\n\n```markdown\n" + claim(future) + "\n```\n"
write("9", [{"body": quoted, "created_at": recent, "author_association": "MEMBER", "user_type": "User"}])
def timeline(n, pulls):
    nodes = [{"source": {"number": num, "state": state, "body": body, "repository": {"nameWithOwner": repo}}}
             for num, state, body, repo in pulls]
    nodes.append({})
    issue = {"state": "OPEN", "closedByPullRequestsReferences": {"nodes": []}, "timelineItems": {"nodes": nodes}}
    with open(os.path.join(d, "graphql-" + n), "w") as f:
        f.write(json.dumps({"data": {"repository": {"issue": issue}}}) + "\n")
timeline("10", [(92, "OPEN", "Refs #10", "freeside-ai/freeside"),
                (91, "OPEN", "Stacked on #80.\n\nresolves: #10", "freeside-ai/freeside")])
timeline("11", [(93, "OPEN", "Refs #11", "freeside-ai/freeside"),
                (94, "CLOSED", "Closes #11", "freeside-ai/freeside"),
                (95, "OPEN", "Fixes #110", "freeside-ai/freeside"),
                (96, "OPEN", "Fixes #11", "someone/else")])
PY
run_client darwin '' submit 1 '#2' 3 4 5 6 7 "https://github.com/freeside-ai/freeside/issues/8" 9 10 11 \
  --task-line implementer=enr-1/claude-opus-5-5/high --task-line reviewer=enr-2/gpt-6/medium
assert_rc 0
assert_contains '#1     skipped         closed'
assert_contains '#2     skipped         open PR #90 closes it'
assert_contains "#3     skipped         claimed until $future"
assert_contains '#4     submitted       task-4'
assert_contains '#5     skipped         claimed by Freeside task freeside-task-abc'
assert_contains '#6     skipped         planning reservation active'
assert_contains '#7     already active  task-old'
assert_contains '#8     submitted       task-8'
assert_contains '#9     submitted       task-9'
assert_contains '#10    skipped         open PR #91 closes it'
assert_contains '#11    submitted       task-11'
assert_true "gh sends owner and name as strings and the number as an integer" \
  grep -qF -- "-f owner=Freeside-AI -f name=Freeside -F number=11" "$TMP/gh/argv.log"
assert_py "each submission is one well-formed submit_task" '
import json, sys
r = [json.loads(l) for l in open(sys.argv[1])]
posts = [x for x in r if x["path"] == "/commands"]
assert [p["body"]["payload"]["source"] for p in posts] == [
    "https://github.com/Freeside-AI/Freeside/issues/" + n for n in ("4", "7", "8", "9", "11")], posts
ids = set()
for p in posts:
    assert p["authorization"] == "Bearer " + sys.argv[2]
    b = p["body"]
    assert set(b) == {"command_id", "device_id", "payload"}, b
    assert b["device_id"] == "device-7"
    ids.add(b["command_id"])
    assert b["payload"] == {
        "kind": "submit_task",
        "project_id": "freeside",
        "source": b["payload"]["source"],
        "refuse_unfinished_duplicate": True,
        "task_lines": [
            {"role": "implementer", "selection": {"enrollment_id": "enr-1", "model_id": "claude-opus-5-5", "effort": "high"}},
            {"role": "reviewer", "selection": {"enrollment_id": "enr-2", "model_id": "gpt-6", "effort": "medium"}},
        ],
    }, b
assert len(ids) == 5, ids
' "$TMP/stub/requests.jsonl" "$TOKEN"

begin_case "a retried submission reuses its command id, and a refusal fails the run"
pair_config "$BASE"
scenario "$(open_revision ', "POST /commands#1": [{"status": 500, "body": {"message": "maybe"}}, {"status": 200, "body": {"record": {"kind": "submit_task", "task_id": "task-1"}, "revision": 3}}], "POST /commands#2": [{"status": 400, "body": {"message": "task_lines: unserved\nselection"}}]')"
open_issue 1
open_issue 2
run_client darwin '' submit 1 2
assert_rc 1
assert_contains '#1     submitted  task-1'
assert_contains '#2     failed     HTTP 400: task_lines: unserved selection'
assert_py "the retry kept the command id" '
import json, sys
r = [json.loads(l) for l in open(sys.argv[1])]
first = [x["body"]["command_id"] for x in r if x["path"] == "/commands" and x["body"]["payload"]["source"].endswith("/1")]
assert len(first) == 2 and first[0] == first[1], first
' "$TMP/stub/requests.jsonl"

begin_case "a tracker submits its Startable now units"
pair_config "$BASE"
scenario "$(open_revision ', "POST /commands#11": [{"status": 200, "body": {"record": {"task_id": "task-11"}}}], "POST /commands#12": [{"status": 200, "body": {"record": {"task_id": "task-12"}}}]')"
printf '## Units\n\n- **Startable now:** #11 (lane, contract), #12 (after #99, #98).\n- **Owner:** nothing.\n' >"$TMP/gh/issue-50"
open_issue 11
open_issue 12
run_client darwin '' submit --tracker 50
assert_rc 0
assert_contains '#11    submitted  task-11'
assert_contains '#12    submitted  task-12'
assert_not_contains '#99'
assert_not_contains '#98'

begin_case "a tracker whose Startable now bullet lists no unit submits nothing"
pair_config "$BASE"
scenario "$(open_revision '')"
printf -- '- **Startable now:** every open unit waits on #4496.\n' >"$TMP/gh/issue-51"
run_client darwin '' submit --tracker 51
assert_rc 0
assert_contains 'lists no startable unit: every open unit waits on #4496.'
assert_absent "no command was sent" /commands "$TMP/stub/requests.jsonl"

begin_case "an issue URL from another repository is a usage error"
pair_config "$BASE"
scenario "$(open_revision '')"
run_client darwin '' submit https://github.com/x/y/issues/3
assert_rc 2
assert_contains "can't read 'https://github.com/x/y/issues/3' as an issue of $REPO"

begin_case "a locked keychain stops submission"
pair_config "$BASE"
touch "$TMP/security/locked"
run_client darwin '' submit 1
assert_rc 3
assert_contains 'login keychain is locked'

begin_case "a token file others can read is refused"
pair_config "$BASE"
rm -f "$TMP/security/keychain"
printf '%s\n' "$TOKEN" >"$TMP/home/.config/freeside-submit/token"
chmod 0644 "$TMP/home/.config/freeside-submit/token"
run_client linux '' submit 1
assert_rc 3
assert_contains 'readable by group or others; refusing to read it'
assert_true "no request was sent" test ! -s "$TMP/stub/requests.jsonl"

CASE='token exposure'
OUT=''
keep_security_argv
assert_true "security ran in this suite" test -s "$TMP/all-security-argv.log"
assert_absent "the token appears in no security argv" "$TOKEN" "$TMP/all-security-argv.log"
assert_absent "the token appears in no client output" "$TOKEN" "$TMP/all-output.log"
assert_absent "the pairing code appears in no client output" "$CODE" "$TMP/all-output.log"

echo
echo "passed $pass assertion(s), failed $fail"
[ "$fail" -eq 0 ]
