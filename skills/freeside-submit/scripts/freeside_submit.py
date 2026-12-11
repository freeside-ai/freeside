"""Submit GitHub issues to a Freeside daemon as a submit_only paired device.

`pair --url <base-url>` redeems a submit_only pairing code read from stdin or
a hidden prompt, never argv. `submit` checks the daemon, reads each issue's
eligibility through `gh`, sends one submit_task command per eligible issue,
prints one table, and exits. It never watches a task afterward.

The base URL and device id live in $XDG_CONFIG_HOME/freeside-submit/
config.json. The bearer token lives in the login keychain on macOS, written
through `security -i` on stdin so it never appears in any argv or
environment, and never in a file there. Elsewhere it lives in a 0600 file
beside the config that the client refuses to read when another user owns it
or group or others can read it.

Before it reads or sends a pairing code, `pair` on macOS proves the login
keychain takes a write: it adds a throwaway item (account pairing-probe, a
fixed non-secret value) through the same `security -i` call and deletes it.
A locked keychain then stops pairing before the daemon enrolls a device, and
the code still works until it expires.

The HTTP opener ignores proxy settings and refuses redirects, because urllib
would otherwise carry the Authorization header to wherever a redirect
points. Nothing here prints a token, a pairing code, or a raw response body.

Exit codes: 0 every issue was submitted, already active, or skipped; 1 some
issue failed or ended unknown; 2 usage error or no stored pairing; 3 a
pre-flight check failed.
"""

import argparse
import datetime
import getpass
import http.client
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

KEYCHAIN_SERVICE = "freeside-submit"
KEYCHAIN_ACCOUNT = "default"
KEYCHAIN_PROBE_ACCOUNT = "pairing-probe"
KEYCHAIN_PROBE_VALUE = "not-a-secret"
TOKEN_PATTERN = re.compile(r"^fsd1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$")
DEVICE_ID_PATTERN = re.compile(r"^[A-Za-z0-9._-]+$")
REPO_PATTERN = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
COUNTED_ASSOCIATIONS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})
WORK_CLAIM_MARKER = "<!-- work-claim:v1 -->"
RESERVATION_MARKER = "<!-- freeside-planning-reservation:v1 -->"
RESERVATION_LIFETIME = datetime.timedelta(hours=48)
FENCE_OPEN = re.compile(r"^[ \t]{0,3}(`{3,}|~{3,})")
EXPIRES_LINE = re.compile(r"^\*\*Expires:\*\*[ \t]*(.*?)[ \t]*$", re.M)
CLAIM_LINE = re.compile(r"^\*\*Claim:\*\*[ \t]*(.*?)[ \t]*$", re.M)
UTC_STAMP = re.compile(r"^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?Z$")
STARTABLE_LINE = re.compile(r"^[ \t]*[-*][ \t]+\*\*Startable now:\*\*[ \t]*(.*?)[ \t]*$", re.M)
STARTABLE_ITEM = r"#\d+(?: \([^()\n]*\))?"
STARTABLE_LIST = re.compile(r"^" + STARTABLE_ITEM + r"(?:, " + STARTABLE_ITEM + r")*\.?$")
STARTABLE_NOTE = re.compile(r" \([^()\n]*\)")
STARTABLE_NUMBER = re.compile(r"#(\d+)")
HTTP_TIMEOUT_SECONDS = 30
SUBMIT_ATTEMPTS = 3
RETRY_DELAY_SECONDS = 1
SUCCESS_STATUSES = frozenset({"submitted", "already active", "skipped"})
EXIT_ROW_FAILED = 1
EXIT_USAGE = 2
EXIT_PREFLIGHT = 3


class Failure(Exception):
    def __init__(self, message, code):
        super().__init__(message)
        self.code = code


class Unpaired(Exception):
    pass


class NeedsPairing(Failure):
    pass


class Unreachable(Exception):
    pass


class RedirectRefused(Exception):
    pass


class _RefuseRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


_OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}), _RefuseRedirect())


def http_json(base_url, method, path, token=None, body=None):
    headers = {"Accept": "application/json"}
    data = None
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    if token is not None:
        headers["Authorization"] = "Bearer " + token
    request = urllib.request.Request(base_url + path, data=data, headers=headers, method=method)
    try:
        with _OPENER.open(request, timeout=HTTP_TIMEOUT_SECONDS) as response:
            status, raw = response.status, response.read()
    except urllib.error.HTTPError as err:
        status, raw = err.code, err.read()
    except (http.client.HTTPException, OSError) as err:
        reason = str(getattr(err, "reason", err))
        raise Unreachable(reason or type(err).__name__) from None
    if 300 <= status < 400:
        raise RedirectRefused(status)
    try:
        parsed = json.loads(raw.decode("utf-8")) if raw else None
    except (UnicodeDecodeError, ValueError):
        parsed = None
    return status, parsed


def server_message(parsed):
    if isinstance(parsed, dict) and isinstance(parsed.get("message"), str):
        return " ".join(parsed["message"].split())[:200]
    return ""


def normalize_base_url(value):
    parts = urllib.parse.urlsplit(value.strip())
    if (
        parts.scheme not in ("http", "https")
        or not parts.hostname
        or parts.username is not None
        or parts.password is not None
        or parts.path not in ("", "/")
        or parts.query
        or parts.fragment
    ):
        raise Failure(
            "--url must be an http or https base URL with a host and no path, query, or credentials,"
            " such as http://100.64.0.1:8787",
            EXIT_USAGE,
        )
    try:
        parts.port
    except ValueError:
        raise Failure("--url has an invalid port", EXIT_USAGE) from None
    return parts.scheme + "://" + parts.netloc


def config_dir():
    base = os.environ.get("XDG_CONFIG_HOME", "")
    if not os.path.isabs(base):
        base = os.path.join(os.path.expanduser("~"), ".config")
    return os.path.join(base, "freeside-submit")


def config_path():
    return os.path.join(config_dir(), "config.json")


def token_path():
    return os.path.join(config_dir(), "token")


def ensure_private_dir(path):
    os.makedirs(path, mode=0o700, exist_ok=True)
    os.chmod(path, 0o700)


def write_private_file(path, text):
    directory = os.path.dirname(path)
    ensure_private_dir(directory)
    fd, temp = tempfile.mkstemp(dir=directory, prefix=".tmp-")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(text)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temp, path)
    except BaseException:
        if os.path.exists(temp):
            os.unlink(temp)
        raise


def load_config():
    try:
        with open(config_path(), encoding="utf-8") as handle:
            config = json.load(handle)
    except FileNotFoundError:
        raise Unpaired() from None
    except ValueError:
        raise NeedsPairing(config_path() + " is not valid JSON; pair again", EXIT_PREFLIGHT) from None
    base_url = config.get("base_url") if isinstance(config, dict) else None
    device_id = config.get("device_id") if isinstance(config, dict) else None
    if not isinstance(base_url, str) or not isinstance(device_id, str) or not DEVICE_ID_PATTERN.match(device_id):
        raise NeedsPairing(config_path() + " lacks a base_url or device_id; pair again", EXIT_PREFLIGHT)
    return normalize_base_url(base_url), device_id


def uses_keychain():
    return sys.platform == "darwin"


def keychain_failure(stderr, verb):
    if "interaction is not allowed" in stderr.lower():
        return Failure(
            "the login keychain is locked, so the token can't be " + verb + ". Unlock it in this session"
            " with `security unlock-keychain`, or run this from a logged-in desktop session, then retry.",
            EXIT_PREFLIGHT,
        )
    return Failure(
        "`security` failed, so the token can't be " + verb + " in the login keychain; no file was written",
        EXIT_PREFLIGHT,
    )


def store_token(token):
    if not TOKEN_PATTERN.match(token):
        raise Failure("the daemon returned a device token of an unexpected shape; nothing was stored", EXIT_PREFLIGHT)
    if not uses_keychain():
        write_private_file(token_path(), token + "\n")
        return
    command = "add-generic-password -U -s {} -a {} -w {}\n".format(KEYCHAIN_SERVICE, KEYCHAIN_ACCOUNT, token)
    result = subprocess.run(
        ["security", "-i"], input=command, capture_output=True, text=True, check=False
    )
    if result.returncode != 0:
        raise keychain_failure(result.stderr, "stored")
    if read_keychain_token() != token:
        raise Failure("the login keychain didn't return the token just stored; pair again", EXIT_PREFLIGHT)


def check_keychain_writable():
    unsent = " The pairing code wasn't sent, so it still works until it expires."
    command = "add-generic-password -U -s {} -a {} -w {}\n".format(
        KEYCHAIN_SERVICE, KEYCHAIN_PROBE_ACCOUNT, KEYCHAIN_PROBE_VALUE
    )
    result = subprocess.run(["security", "-i"], input=command, capture_output=True, text=True, check=False)
    if result.returncode != 0:
        err = keychain_failure(result.stderr, "stored")
        raise Failure(str(err) + unsent, err.code)
    result = subprocess.run(
        ["security", "delete-generic-password", "-s", KEYCHAIN_SERVICE, "-a", KEYCHAIN_PROBE_ACCOUNT],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode != 0:
        raise Failure("`security` couldn't remove its probe item from the login keychain." + unsent, EXIT_PREFLIGHT)


def read_keychain_token():
    result = subprocess.run(
        ["security", "find-generic-password", "-s", KEYCHAIN_SERVICE, "-a", KEYCHAIN_ACCOUNT, "-w"],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode != 0:
        if "could not be found" in result.stderr.lower():
            raise Unpaired()
        raise keychain_failure(result.stderr, "read")
    return result.stdout.strip()


def read_file_token():
    path = token_path()
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0))
    except FileNotFoundError:
        raise Unpaired() from None
    except OSError as err:
        raise Failure("can't open " + path + ": " + err.strerror, EXIT_PREFLIGHT) from None
    with os.fdopen(fd, encoding="utf-8") as handle:
        info = os.fstat(handle.fileno())
        if info.st_uid != os.getuid():
            raise Failure(path + " belongs to another user; refusing to read it", EXIT_PREFLIGHT)
        if info.st_mode & 0o077:
            raise NeedsPairing(path + " is readable by group or others; refusing to read it. Pair again.", EXIT_PREFLIGHT)
        return handle.read().strip()


def load_token():
    token = read_keychain_token() if uses_keychain() else read_file_token()
    if not TOKEN_PATTERN.match(token):
        raise NeedsPairing("the stored token has an unexpected shape; pair again", EXIT_PREFLIGHT)
    return token


def script_command():
    return "python3 -I " + os.path.abspath(__file__)


def pairing_steps():
    return "\n".join(
        [
            "Pair freeside-submit with a Freeside daemon in two steps:",
            "  1. On the daemon host, as the daemon's user, mint a submit_only code:",
            '       freesided pairing-code -state-dir "$HOME/Library/Application Support/Freeside/daemon"'
            " -scope submit_only",
            "     It prints api_url, pairing_code, and expires_at. The code is private and expires in ten minutes.",
            "  2. In your own terminal on this machine, not through an agent, run:",
            "       " + script_command() + " pair --url <api_url>",
            "     and type the code at the hidden prompt. From another machine, use the daemon's",
            "     Tailscale address in place of a loopback api_url.",
        ]
    )


def read_pairing_code():
    if sys.stdin.isatty():
        code = getpass.getpass("Pairing code: ")
    else:
        code = sys.stdin.readline()
    code = code.strip()
    if not code:
        raise Failure("no pairing code on stdin", EXIT_USAGE)
    return code


def command_pair(args):
    base_url = normalize_base_url(args.url)
    if uses_keychain():
        check_keychain_writable()
    code = read_pairing_code()
    display_name = args.name or "freeside-submit on " + (socket.gethostname() or "unknown host")
    try:
        status, grant = http_json(
            base_url, "POST", "/pairing", body={"pairing_code": code, "display_name": display_name}
        )
    except Unreachable as err:
        raise Failure("can't reach Signet at " + base_url + ": " + str(err), EXIT_PREFLIGHT) from None
    except RedirectRefused as err:
        raise Failure("Signet at " + base_url + " answered a redirect (" + str(err) + "); refused", EXIT_PREFLIGHT) from None
    if status == 403:
        raise Failure("the daemon refused the pairing code: unknown, expired, or already used", EXIT_PREFLIGHT)
    if status != 201 or not isinstance(grant, dict):
        detail = server_message(grant)
        raise Failure("pairing failed with HTTP " + str(status) + (": " + detail if detail else ""), EXIT_PREFLIGHT)
    facts = grant.get("facts") if isinstance(grant.get("facts"), dict) else {}
    scope = facts.get("granted_scope")
    device = grant.get("device", {}).get("device", {}) if isinstance(grant.get("device"), dict) else {}
    device_id = device.get("id") if isinstance(device, dict) else None
    if scope != "submit_only":
        raise Failure(
            "the code granted scope " + repr(scope) + ", not submit_only, so the token was discarded."
            " Revoke device " + repr(device_id) + " from an operator device, then mint a code with -scope submit_only.",
            EXIT_PREFLIGHT,
        )
    token = grant.get("device_token")
    if not isinstance(device_id, str) or not DEVICE_ID_PATTERN.match(device_id) or not isinstance(token, str):
        raise Failure("the pairing grant lacks a usable device id or token; nothing was stored", EXIT_PREFLIGHT)
    try:
        store_token(token)
    except Failure as err:
        raise Failure(
            str(err) + " The daemon already enrolled device " + device_id + "; revoke it from an operator device"
            " before you pair again.",
            err.code,
        ) from None
    write_private_file(config_path(), json.dumps({"base_url": base_url, "device_id": device_id}, indent=2) + "\n")
    print("Paired as device " + device_id + " (submit_only) with " + base_url + ".")
    return 0


def run_gh(args):
    try:
        result = subprocess.run(["gh"] + args, capture_output=True, text=True, check=False)
    except FileNotFoundError:
        raise Failure("gh isn't on PATH; install the GitHub CLI and sign in", EXIT_PREFLIGHT) from None
    if result.returncode != 0:
        lines = result.stderr.strip().splitlines()
        return None, (lines[-1] if lines else "gh exited " + str(result.returncode))
    return result.stdout, None


def current_repo():
    out, err = run_gh(["repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner"])
    repo = (out or "").strip()
    if err or not REPO_PATTERN.match(repo):
        raise Failure("gh can't name this checkout's repository" + (": " + err if err else ""), EXIT_PREFLIGHT)
    return repo


def preflight(base_url, token):
    try:
        status, _ = http_json(base_url, "GET", "/health")
    except Unreachable as err:
        raise Failure("can't reach Signet at " + base_url + ": " + str(err), EXIT_PREFLIGHT) from None
    except RedirectRefused as err:
        raise Failure("Signet at " + base_url + " answered a redirect (" + str(err) + "); refused", EXIT_PREFLIGHT) from None
    if status != 200:
        raise Failure("Signet at " + base_url + " answered /health with HTTP " + str(status), EXIT_PREFLIGHT)
    try:
        status, revision = http_json(base_url, "GET", "/sync/revision", token=token)
    except Unreachable as err:
        raise Failure("can't reach Signet at " + base_url + ": " + str(err), EXIT_PREFLIGHT) from None
    except RedirectRefused as err:
        raise Failure("Signet at " + base_url + " answered a redirect (" + str(err) + "); refused", EXIT_PREFLIGHT) from None
    if status == 401:
        raise NeedsPairing("the daemon refused the stored token (401); the device may be revoked. Pair again.", EXIT_PREFLIGHT)
    if status != 200 or not isinstance(revision, dict):
        raise Failure("/sync/revision answered HTTP " + str(status), EXIT_PREFLIGHT)
    projects = revision.get("projects")
    if not isinstance(projects, list):
        raise Failure(
            "the daemon doesn't list its projects on /sync/revision; it predates #4496. Update it.", EXIT_PREFLIGHT
        )
    operation = revision.get("unattended_operation") if isinstance(revision.get("unattended_operation"), dict) else {}
    if operation.get("admission") != "open":
        kinds = [stop.get("kind", "unknown") for stop in operation.get("stops") or [] if isinstance(stop, dict)]
        raise Failure(
            "the daemon isn't admitting unattended work (admission: "
            + str(operation.get("admission"))
            + "; stops: "
            + (", ".join(kinds) or "none listed")
            + ")",
            EXIT_PREFLIGHT,
        )
    return [project for project in projects if isinstance(project, dict)]


def match_project(projects, repo):
    for project in projects:
        served = project.get("repo")
        if isinstance(served, str) and served.lower() == repo.lower() and isinstance(project.get("project_id"), str):
            return project["project_id"]
    served = sorted(p["repo"] for p in projects if isinstance(p.get("repo"), str))
    raise Failure(
        "the daemon serves no project for " + repo + " (it serves: " + (", ".join(served) or "none") + ")",
        EXIT_PREFLIGHT,
    )


def parse_issue_ref(value, repo):
    text = value.strip()
    match = re.match(r"^#?(\d+)$", text)
    if match:
        return int(match.group(1))
    match = re.match(r"^https://github\.com/([^/]+/[^/]+)/issues/(\d+)/?$", text)
    if match and match.group(1).lower() == repo.lower():
        return int(match.group(2))
    raise Failure(
        "can't read " + repr(value) + " as an issue of " + repo + "; give N, #N, or its issue URL", EXIT_USAGE
    )


def parse_task_line(value):
    role, sep, selection = value.partition("=")
    parts = selection.rsplit("/", 2)
    if not sep or not role or len(parts) != 3 or not all(parts):
        raise Failure("--task-line " + repr(value) + ": want role=enrollment/model/effort", EXIT_USAGE)
    enrollment, model, effort = parts
    return {"role": role, "selection": {"enrollment_id": enrollment, "model_id": model, "effort": effort}}


def startable_units(body):
    match = STARTABLE_LINE.search(body or "")
    if not match:
        return None, ""
    value = match.group(1)
    if not STARTABLE_LIST.match(value):
        return [], value
    return [int(n) for n in STARTABLE_NUMBER.findall(STARTABLE_NOTE.sub("", value))], value


def tracker_issues(tracker, repo):
    out, err = run_gh(["issue", "view", str(tracker), "--repo", repo, "--json", "body", "-q", ".body"])
    if err:
        raise Failure("can't read tracker #" + str(tracker) + ": " + err, EXIT_PREFLIGHT)
    units, value = startable_units(out)
    if units is None:
        raise Failure("tracker #" + str(tracker) + " has no **Startable now** bullet", EXIT_PREFLIGHT)
    if not units:
        print("Tracker #" + str(tracker) + " lists no startable unit: " + value)
    return units


def parse_utc(text):
    match = UTC_STAMP.match(text)
    if not match:
        return None
    year, month, day, hour, minute, second = (int(g) if g else 0 for g in match.groups())
    try:
        return datetime.datetime(year, month, day, hour, minute, second, tzinfo=datetime.timezone.utc)
    except ValueError:
        return None


def unfenced_lines(body):
    lines = []
    fence = None
    for line in body.replace("\r\n", "\n").split("\n"):
        opening = FENCE_OPEN.match(line)
        if fence is None:
            if opening:
                fence = opening.group(1)
            else:
                lines.append(line.strip())
        elif opening and opening.group(1)[0] == fence[0] and len(opening.group(1)) >= len(fence) \
                and not line.strip().strip(fence[0]):
            fence = None
    return lines


def live_claim_reason(comment, now):
    lines = unfenced_lines(comment.get("body") or "")
    body = "\n".join(lines)
    counted = comment.get("author_association") in COUNTED_ASSOCIATIONS
    if WORK_CLAIM_MARKER in lines:
        expires_match = EXPIRES_LINE.search(body)
        expires = expires_match.group(1) if expires_match else ""
        claim_match = CLAIM_LINE.search(body)
        claim = claim_match.group(1) if claim_match else ""
        if comment.get("user_type") == "Bot" and expires == "none" and claim.startswith("freeside-task-"):
            return "claimed by Freeside task " + claim.split()[0]
        if counted:
            deadline = parse_utc(expires)
            if deadline is None:
                return "claimed (expiry " + repr(expires or "missing") + " unreadable)"
            if deadline > now:
                return "claimed until " + expires
    if counted and RESERVATION_MARKER in lines:
        created = parse_utc(comment.get("created_at") or "")
        if created is None or now - created < RESERVATION_LIFETIME:
            return "planning reservation active"
    return None


def closes_issue(body, repo, number):
    target = r"(?:#|" + re.escape(repo) + r"#|https://github\.com/" + re.escape(repo) + r"/issues/)"
    pattern = r"\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?):?\s+" + target + str(number) + r"(?!\d)"
    return re.search(pattern, body or "", re.IGNORECASE) is not None


def open_closing_pull(timeline, repo, number):
    for item in timeline.get("nodes") or []:
        pull = item.get("source") if isinstance(item, dict) else None
        if not isinstance(pull, dict) or pull.get("state") != "OPEN":
            continue
        source_repo = (pull.get("repository") or {}).get("nameWithOwner")
        if isinstance(source_repo, str) and source_repo.lower() == repo.lower() \
                and closes_issue(pull.get("body"), repo, number):
            return pull.get("number")
    return None


def skip_reason(repo, number, now):
    owner, name = repo.split("/", 1)
    query = (
        "query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){"
        "issue(number:$number){state closedByPullRequestsReferences(first:20,includeClosedPrs:false)"
        "{nodes{number state}} timelineItems(itemTypes:[CROSS_REFERENCED_EVENT],last:100){nodes{"
        "... on CrossReferencedEvent{source{... on PullRequest{number state body repository{nameWithOwner}}}}}}}}}"
    )
    out, err = run_gh(
        ["api", "graphql", "-f", "query=" + query, "-f", "owner=" + owner, "-f", "name=" + name,
         "-F", "number=" + str(number)]
    )
    if err:
        return None, "can't read the issue: " + err
    try:
        issue = json.loads(out)["data"]["repository"]["issue"]
    except (ValueError, KeyError, TypeError):
        issue = None
    if not isinstance(issue, dict):
        return None, "not an issue of " + repo
    if issue.get("state") != "OPEN":
        return "closed", None
    references = issue.get("closedByPullRequestsReferences") or {}
    for pull in references.get("nodes") or []:
        if isinstance(pull, dict) and pull.get("state") == "OPEN":
            return "open PR #" + str(pull.get("number")) + " closes it", None
    stacked = open_closing_pull(issue.get("timelineItems") or {}, repo, number)
    if stacked is not None:
        return "open PR #" + str(stacked) + " closes it", None
    out, err = run_gh(
        ["api", "--paginate", "repos/" + repo + "/issues/" + str(number) + "/comments",
         "--jq", ".[] | {body, created_at, author_association, user_type: .user.type}"]
    )
    if err:
        return None, "can't read the issue's comments: " + err
    for line in out.splitlines():
        if not line.strip():
            continue
        try:
            comment = json.loads(line)
        except ValueError:
            return None, "can't parse the issue's comments"
        reason = live_claim_reason(comment, now)
        if reason:
            return reason, None
    return None, None


def submit_one(base_url, token, device_id, project_id, repo, number, task_lines):
    payload = {
        "kind": "submit_task",
        "project_id": project_id,
        "source": "https://github.com/" + repo + "/issues/" + str(number),
        "refuse_unfinished_duplicate": True,
    }
    if task_lines:
        payload["task_lines"] = task_lines
    command_id = "freeside-submit-" + str(uuid.uuid4())
    body = {"command_id": command_id, "device_id": device_id, "payload": payload}
    for attempt in range(SUBMIT_ATTEMPTS):
        if attempt:
            time.sleep(RETRY_DELAY_SECONDS)
        try:
            status, result = http_json(base_url, "POST", "/commands", token=token, body=body)
        except Unreachable:
            continue
        except RedirectRefused as err:
            return "failed", "Signet answered a redirect (" + str(err) + "); refused"
        if status == 500:
            continue
        if status == 200:
            record = result.get("record") if isinstance(result, dict) else None
            task_id = record.get("task_id") if isinstance(record, dict) else None
            return "submitted", str(task_id)
        if status == 409 and isinstance(result, dict) and result.get("reason") == "unfinished_duplicate":
            return "already active", str(result.get("task_id"))
        detail = server_message(result)
        return "failed", "HTTP " + str(status) + (": " + detail if detail else "")
    return "unknown", "no definite answer; command_id " + command_id


def print_table(rows):
    header = ("issue", "status", "task_id or reason")
    table = [header] + [("#" + str(n), status, detail) for n, status, detail in rows]
    widths = [max(len(row[i]) for row in table) for i in range(2)]
    for row in table:
        print("  ".join([row[0].ljust(widths[0]), row[1].ljust(widths[1]), row[2]]).rstrip())


def command_submit(args):
    if bool(args.tracker) == bool(args.issues):
        raise Failure("give either --tracker N or issue numbers, not both or neither", EXIT_USAGE)
    task_lines = [parse_task_line(value) for value in args.task_line]
    try:
        base_url, device_id = load_config()
        token = load_token()
    except Unpaired:
        print(pairing_steps(), file=sys.stderr)
        return EXIT_USAGE
    projects = preflight(base_url, token)
    repo = current_repo()
    project_id = match_project(projects, repo)
    if args.tracker:
        numbers = tracker_issues(args.tracker, repo)
    else:
        numbers = [parse_issue_ref(value, repo) for value in args.issues]
    if not numbers:
        return 0
    now = datetime.datetime.now(datetime.timezone.utc)
    rows = []
    for number in dict.fromkeys(numbers):
        skip, error = skip_reason(repo, number, now)
        if error:
            rows.append((number, "failed", error))
        elif skip:
            rows.append((number, "skipped", skip))
        else:
            status, detail = submit_one(base_url, token, device_id, project_id, repo, number, task_lines)
            rows.append((number, status, detail))
    print_table(rows)
    return 0 if all(status in SUCCESS_STATUSES for _, status, _ in rows) else EXIT_ROW_FAILED


def build_parser():
    parser = argparse.ArgumentParser(prog="freeside_submit.py", description="Submit GitHub issues to Freeside.")
    commands = parser.add_subparsers(dest="command", required=True)
    pair = commands.add_parser("pair", help="pair with a daemon using a submit_only code read from stdin")
    pair.add_argument("--url", required=True, help="the daemon's API base URL")
    pair.add_argument("--name", help="the device's display name")
    pair.set_defaults(handler=command_pair)
    submit = commands.add_parser("submit", help="submit issues, or a tracker's Startable now units")
    submit.add_argument("--tracker", type=int, help="submit this tracker's Startable now units")
    submit.add_argument(
        "--task-line", action="append", default=[], metavar="ROLE=ENROLLMENT/MODEL/EFFORT",
        help="choose what runs a role; repeatable",
    )
    submit.add_argument("issues", nargs="*", help="N, #N, or the issue URL")
    submit.set_defaults(handler=command_submit)
    return parser


def main(argv):
    args = build_parser().parse_args(argv)
    try:
        return args.handler(args)
    except Failure as err:
        print("freeside-submit: " + str(err), file=sys.stderr)
        if isinstance(err, NeedsPairing):
            print(pairing_steps(), file=sys.stderr)
        return err.code
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
