#!/usr/bin/env python3
"""Measure daemon tests, git calls, and competing test processes (stdlib only).

The report runs go test under the same per-user slot limit as
`scripts/check.sh daemon test`: DAEMON_TEST_MAX_RUNS (default 1, or 0 when CI
is non-empty; 0 turns the limit off) slots in DAEMON_TEST_STATE_DIR, locked
with flock on the same files, so the report and check.sh runs count against
one limit. While every slot is held it waits, naming the holders every 30
seconds; the wait is not timed. Its go test child gets what check.sh gives
its own: -timeout 30m, and while a slot is held, TMPDIR=<slot>.tmp.noindex
(which Spotlight skips), HOME=<slot>.home.noindex with GOCACHE, GOMODCACHE,
GOPATH, and GOENV as go env reports them under the caller's HOME and with
MISE_DATA_DIR and MISE_CONFIG_DIR as check.sh resolves them there, on macOS
the sandbox-exec profile scripts/daemon-test.sb, and, under a limit above 1,
GOMAXPROCS of cores / limit rounded up, minimum 2, unless GOMAXPROCS is
already set. The exceptions match check.sh's: an opt-in live-suite variable
(FREESIDE_*_LIVE*) keeps the caller's HOME and runs without the sandbox,
DAEMON_TEST_SANDBOX=0 turns the sandbox off, and an enclosing sandbox, which
refuses a nested one, runs the tests without the report's own.
"""

import argparse
from collections import Counter
import errno
import fcntl
import json
import os
import re
from pathlib import Path
import platform
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import time


def read_events(lines):
    packages, bad_lines = {}, 0
    for line in lines:
        try:
            event = json.loads(line)
            if not isinstance(event, dict):
                raise ValueError("event is not an object")
        except ValueError:
            bad_lines += 1
            continue
        name = event.get("Package")
        if not name:  # Compiler events have ImportPath instead of Package.
            continue
        package = packages.setdefault(name, {"outcome": "incomplete", "seconds": None,
                                            "tests": {}, "timeout": False})
        action, test = event.get("Action"), event.get("Test")
        if event.get("Output", "").startswith("panic: test timed out after"):
            package["timeout"] = True
        if test:
            if "/" in test:
                continue
            row = package["tests"].setdefault(test, {"outcome": "unfinished", "seconds": None})
            if action in ("pass", "fail", "skip"):
                row.update(outcome=action, seconds=event.get("Elapsed", 0))
        elif action in ("pass", "fail", "skip"):
            outcome = "build-fail" if event.get("FailedBuild") else action
            if package["timeout"]:
                outcome = "timeout"
            package.update(outcome=outcome, seconds=event.get("Elapsed", 0))
    return packages, bad_lines


def foreign_tests(process_text, own_pid):
    processes = {}
    for line in process_text.splitlines():
        fields = line.strip().split(None, 2)
        if len(fields) == 3:
            processes[int(fields[0])] = (int(fields[1]), fields[2])
    own = {own_pid}
    while True:
        children = {pid for pid, (parent, _) in processes.items() if parent in own}
        if children <= own:
            break
        own |= children
    found = []
    for pid, (_, command) in processes.items():
        words = command.split()
        program = Path(words[0]).name
        arguments = words[1:]
        if arguments[:1] == ["-C"]:
            arguments = arguments[2:]
        elif arguments and arguments[0].startswith("-C="):
            arguments = arguments[1:]
        if pid not in own and (program.endswith(".test")
                               or (program == "go" and arguments[:1] == ["test"])):
            found.append(pid)
    return found


def sample_machine():
    processes = subprocess.check_output(["ps", "-A", "-o", "pid=,ppid=,args="], text=True)
    return {"load": os.getloadavg(), "foreign": foreign_tests(processes, os.getpid())}


def write_launchers(root, git):
    wrapper = root / "wrapper"
    wrapper.write_text("#!/bin/sh\n"
                       "case \"${1-} ${2-}\" in\n"
                       "  '-c core.hooksPath=/dev/null') k=hardened ;;\n"
                       "  *) k=other ;;\n"
                       "esac\n"
                       "printf '%s\\n' \"$k\" >>\"${0%/*}/spawns\" || exit 1\n"
                       f"exec {shlex.quote(str(git))} \"$@\"\n")
    launcher = root / "launch"
    launcher.write_text("#!/bin/sh\nset -eu\n"
                        f"d=$(mktemp -d {shlex.quote(str(root / 'package.XXXXXX'))})\n"
                        f"cp {shlex.quote(str(wrapper))} \"$d/git\"\n"
                        "printf '%s\\n' \"$PWD\" >\"$d/directory\"\n"
                        "PATH=\"$d:$PATH\"\nexport PATH\nexec \"$@\"\n")
    wrapper.chmod(0o755)
    launcher.chmod(0o755)
    return launcher


def git_counts(root, directories):
    counts = {}
    for directory in root.glob("package.*"):
        package = directories[(directory / "directory").read_text().strip()]
        log = directory / "spawns"
        counts.setdefault(package, Counter()).update(log.read_text().splitlines() if log.exists() else [])
    return counts


def render_report(metadata, packages, counts, limit, counting):
    lines = [f"{key}\t{value}" for key, value in metadata.items()]
    lines.append("kind\tpackage\toutcome\tseconds\tpassed\tfailed\tskipped\tunfinished\tgit_hardened\tgit_other")
    tests = []
    for name, package in sorted(packages.items(), key=lambda item: item[1]["seconds"] or 0, reverse=True):
        outcomes = Counter(test["outcome"] for test in package["tests"].values())
        calls = counts.get(name, Counter())
        seconds = "-" if package["seconds"] is None else f'{package["seconds"]:.3f}'
        values = ["package", name, package["outcome"], seconds]
        values += [str(outcomes[key]) for key in ("pass", "fail", "skip", "unfinished")]
        values += [str(calls[key]) if counting else "-" for key in ("hardened", "other")]
        lines.append("\t".join(values))
        tests.extend((name, test, row) for test, row in package["tests"].items())
    tests.sort(key=lambda item: item[2]["seconds"] or 0, reverse=True)
    lines.append("kind\tpackage\ttest\toutcome\tseconds")
    for name, test, row in tests[:limit or None]:
        seconds = "-" if row["seconds"] is None else f'{row["seconds"]:.3f}'
        lines.append(f'test\t{name}\t{test}\t{row["outcome"]}\t{seconds}')
    # Unfinished tests must remain visible even beyond the slow-test limit.
    for name, test, row in tests[limit:] if limit else []:
        if row["outcome"] == "unfinished":
            lines.append(f"test\t{name}\t{test}\tunfinished\t-")
    return "\n".join(lines) + "\n"


def slot_limit(environ):
    """Returns the slot limit as check.sh reads it, or None when malformed."""
    value = environ.get("DAEMON_TEST_MAX_RUNS")
    if value is None:
        return 0 if environ.get("CI") else 1
    return int(value) if re.fullmatch(r"[0-9]+", value) else None


def state_directory(environ):
    cache = environ.get("XDG_CACHE_HOME") or str(Path(environ.get("HOME", "")) / ".cache")
    return Path(environ.get("DAEMON_TEST_STATE_DIR") or Path(cache) / "freeside/daemon-test")


def take_slot(limit, state, owner):
    """Holds a free slot of `limit` in `state`, waiting while all are held.

    Returns the open, locked slot file, which must stay open for the run, or
    None when the limit is off or unusable; check.sh falls back the same way.
    """
    if limit == 0:
        return None
    try:
        (state / "slots").mkdir(parents=True, exist_ok=True)
    except OSError:
        print(f"daemon-test-report: cannot create {state / 'slots'}; running without the limit", file=sys.stderr)
        return None
    waited = 0
    while True:
        slot = 1
        while slot <= limit:
            path = state / "slots" / str(slot)
            try:
                handle = path.open("a")
            except OSError:
                print(f"daemon-test-report: cannot open {path}; running without the limit", file=sys.stderr)
                return None
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except OSError as error:
                handle.close()
                if error.errno not in (errno.EACCES, errno.EAGAIN):
                    print(f"daemon-test-report: cannot lock {path}; running without the limit", file=sys.stderr)
                    return None
                slot += 1
                continue
            handle.truncate(0)
            handle.write(f"run PID {os.getpid()}: {owner}\n")
            handle.flush()
            return handle
        if waited % 30 == 0:
            print(f"daemon-test-report: waiting for a slot (limit {limit}, state {state}); "
                  "DAEMON_TEST_MAX_RUNS=0 disables the limit", file=sys.stderr)
            for slot in range(1, limit + 1):
                holder = (state / "slots" / str(slot)).read_text().strip()
                print(f"  slot {slot}: {holder}", file=sys.stderr)
            sys.stderr.flush()
        time.sleep(1)
        waited += 1


def remove_tree(path):
    """Removes a slot's test TMPDIR or HOME, read-only leftovers included.

    A test killed by its timeout skips its cleanup and can leave read-only
    directories; without the chmod, every later run in the slot would fail.
    Symbolic links are neither followed nor changed. Like check.sh, it
    refuses any path but an absolute <slots>/<N>.tmp.noindex or .home.noindex.
    """
    if not re.fullmatch(r"/.*/slots/[1-9][0-9]*\.(tmp|home)\.noindex", str(path), re.DOTALL):
        raise ValueError(f"refusing to remove {path}, which is not a slot's scratch directory")
    if not os.path.lexists(path):
        return
    if not os.path.islink(path):
        os.chmod(path, 0o700)
        for parent, directories, _ in os.walk(path):
            for name in directories:
                child = os.path.join(parent, name)
                if not os.path.islink(child):
                    os.chmod(child, 0o700)
    shutil.rmtree(path) if not os.path.islink(path) else os.unlink(path)


GO_VARIABLES = ("GOCACHE", "GOMODCACHE", "GOPATH", "GOENV")
NESTED_SANDBOX = "sandbox_apply: Operation not permitted"


def live_variable(environ):
    """Returns the first set opt-in live-suite variable, which keeps the real HOME, or None."""
    return next((name for name in sorted(environ) if name.startswith("FREESIDE_")
                 and "_LIVE" in name[len("FREESIDE"):] and environ[name]), None)


def go_values(go, daemon):
    """Returns GO_VARIABLES as go env reports them under the current HOME."""
    lines = subprocess.check_output([str(go), "env", *GO_VARIABLES], cwd=daemon, text=True).splitlines()
    if len(lines) != len(GO_VARIABLES):
        raise ValueError(f"go env printed an unexpected answer: {lines}")
    return dict(zip(GO_VARIABLES, lines))


def mise_values(environ):
    data = environ.get("XDG_DATA_HOME") or os.path.join(environ["HOME"], ".local/share")
    config = environ.get("XDG_CONFIG_HOME") or os.path.join(environ["HOME"], ".config")
    return dict(MISE_DATA_DIR=environ.get("MISE_DATA_DIR") or os.path.join(data, "mise"),
                MISE_CONFIG_DIR=environ.get("MISE_CONFIG_DIR") or os.path.join(config, "mise"))


def sandbox_prefix(system, environ, profile, paths):
    """Returns the sandbox-exec prefix check.sh puts ahead of go test, or [].

    paths maps each profile parameter to its directory; each passes resolved,
    since the sandbox matches resolved paths. On macOS it first applies the
    profile to /usr/bin/true under environ: a nested-sandbox refusal returns
    [] with a notice, and any other failure raises.
    """
    if system != "Darwin":
        return []
    if environ.get("DAEMON_TEST_SANDBOX") == "0":
        print("daemon-test-report: DAEMON_TEST_SANDBOX=0; running the tests without the sandbox", file=sys.stderr)
        return []
    prefix = ["sandbox-exec", "-f", str(profile)]
    for key, path in paths.items():
        prefix += ["-D", f"{key}={os.path.realpath(path)}"]
    probe = subprocess.run(prefix + ["/usr/bin/true"], env=environ, text=True, capture_output=True)
    if probe.returncode != 0:
        if NESTED_SANDBOX in probe.stderr + probe.stdout:
            print("daemon-test-report: already inside a sandbox; running the tests without the report's own",
                  file=sys.stderr)
            return []
        raise OSError(f"cannot apply the test sandbox: {(probe.stderr + probe.stdout).strip()}")
    return prefix


def derived_gomaxprocs(cores, limit, environ):
    """Returns the GOMAXPROCS check.sh gives a slot's tests, or None for Go's default."""
    if "GOMAXPROCS" in environ:
        return environ["GOMAXPROCS"]
    if limit <= 1 or not cores:
        return None
    return str(max(2, -(-cores // limit)))


def output(command, cwd):
    return subprocess.check_output(command, cwd=cwd, text=True).strip()


def executable(value, parser):
    path = shutil.which(value)
    if not path:
        parser.error(f"executable not found: {value}")
    return Path(path).absolute()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--one-at-a-time", action="store_true")
    parser.add_argument("--no-git-count", action="store_true")
    parser.add_argument("--git", help="git binary (default: first git on PATH)")
    parser.add_argument("--go", default="go")
    parser.add_argument("--daemon", type=Path, default=Path(__file__).resolve().parent.parent / "daemon")
    parser.add_argument("--out", type=Path, help="retain events.jsonl and report.txt")
    parser.add_argument("--tests", type=int, default=30, help="slow-test rows, 0 for all (default: 30)")
    parser.add_argument("packages", nargs="*", default=["./..."])
    args = parser.parse_args()
    if args.tests < 0 or not args.daemon.is_dir():
        parser.error("--tests must be nonnegative and --daemon must be a directory")
    go, git = executable(args.go, parser), executable(args.git or "git", parser)
    daemon = args.daemon.resolve()
    limit = slot_limit(os.environ)
    if limit is None:
        parser.error("DAEMON_TEST_MAX_RUNS must be a non-negative integer")
    if os.environ.get("DAEMON_TEST_SANDBOX", "1") not in ("0", "1"):
        parser.error("DAEMON_TEST_SANDBOX must be 0 or 1")
    # Held until exit; Python's close-on-exec keeps it from go test's children.
    slot = take_slot(limit, state_directory(os.environ), daemon.parent)
    counting = not args.no_git_count
    metadata = {"commit": output([str(git), "rev-parse", "HEAD"], daemon),
                "daemon_dirty": bool(output([str(git), "status", "--porcelain", "--", "."], daemon)),
                "machine": platform.platform(), "cores": os.cpu_count(),
                "mode": "one-at-a-time" if args.one_at_a_time else "default",
                "go": output([str(go), "version"], daemon), "git": git,
                "git_version": output([str(git), "--version"], daemon),
                "git_count": "on" if counting else "off"}
    # Keep package-load errors for go test's JSON failure report.
    listed = subprocess.check_output(
        [str(go), "list", "-e", "-f", "{{.ImportPath}}\t{{.Dir}}", *args.packages], cwd=daemon, text=True)
    # Load-error records can have an empty directory, including the last field.
    records = [line.split("\t", 1) for line in listed.splitlines()]
    directories = {directory: package for package, directory in records if directory}
    targets = [package for package, _ in records] if args.one_at_a_time else args.packages
    samples, sampling_errors, stop = [], [], threading.Event()

    def sample():
        try:
            samples.append(sample_machine())
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            sampling_errors.append(str(error))

    def monitor():
        while not stop.wait(5):
            sample()

    with tempfile.TemporaryDirectory(prefix="daemon-test-report-") as temporary:
        root = Path(temporary)
        destination = args.out or root
        destination.mkdir(parents=True, exist_ok=True)
        env = os.environ.copy()
        test_tmp = test_home = None
        sandbox = []
        if slot:
            test_tmp = Path(slot.name + ".tmp.noindex").absolute()
            remove_tree(test_tmp)
            test_tmp.mkdir()
            env["TMPDIR"] = str(test_tmp)
            live = live_variable(env)
            if live:
                print(f"daemon-test-report: {live} is set; the tests keep the inherited HOME "
                      "and run without the sandbox", file=sys.stderr)
            else:
                values = go_values(go, daemon)
                test_home = Path(slot.name + ".home.noindex").absolute()
                remove_tree(test_home)
                test_home.mkdir()
                for key in ("GOCACHE", "GOMODCACHE"):
                    Path(values[key]).mkdir(parents=True, exist_ok=True)
                # The report has no decoy; the profile still names one.
                sandbox = sandbox_prefix(platform.system(), env, Path(__file__).resolve().parent / "daemon-test.sb",
                                         dict(REAL_HOME=env["HOME"], GOCACHE=values["GOCACHE"],
                                              GOMODCACHE=values["GOMODCACHE"], SLOT_HOME=test_home,
                                              SLOT_TMP=test_tmp, SLOT_DECOY=slot.name + ".decoy"))
                env.update(values, **mise_values(env), HOME=str(test_home))
            if limit > 1 and "GOMAXPROCS" not in env and not os.cpu_count():
                print("daemon-test-report: cannot count cores; keeping Go's GOMAXPROCS", file=sys.stderr)
            gomaxprocs = derived_gomaxprocs(os.cpu_count(), limit, env)
            if gomaxprocs:
                env["GOMAXPROCS"] = gomaxprocs
        metadata.update(slot_limit=limit if slot or limit == 0 else f"{limit} (not enforced)",
                        gomaxprocs=env.get("GOMAXPROCS", "default"),
                        tmpdir=env.get("TMPDIR", "unset"))
        launcher = write_launchers(root, git) if counting else None
        if not counting and args.git:
            # A symlink selects the requested binary without a counting wrapper.
            (root / "git").symlink_to(git)
            env["PATH"] = f'{root}{os.pathsep}{env.get("PATH", "")}'
        sample()
        started = time.monotonic()
        thread = threading.Thread(target=monitor, daemon=True)
        thread.start()
        returncodes = []
        with (destination / "events.jsonl").open("w") as raw:
            try:
                for target in targets if args.one_at_a_time else [targets]:
                    command = sandbox + [str(go), "test", "-json", "-count=1", "-timeout", "30m"]
                    if launcher:
                        command += ["-exec", shlex.quote(str(launcher))]
                    command += [target] if isinstance(target, str) else target
                    with subprocess.Popen(command, cwd=daemon, env=env, stdout=subprocess.PIPE,
                                          text=True) as process:
                        for line in process.stdout:
                            raw.write(line)
                            try:
                                event = json.loads(line)
                                if (isinstance(event, dict) and not event.get("Test")
                                        and event.get("Package") and event.get("Action") in ("pass", "fail", "skip")):
                                    print(f'{event["Package"]}: {event["Action"]}', file=sys.stderr, flush=True)
                            except ValueError:
                                pass
                        returncodes.append(process.wait())
            finally:
                wall = time.monotonic() - started
                stop.set()
                thread.join()
                sample()
                for scratch in (test_tmp, test_home):
                    if scratch:
                        remove_tree(scratch)
        packages, bad_lines = read_events((destination / "events.jsonl").read_text().splitlines())
        counts = git_counts(root, directories) if counting else {}
        failed = (not packages or any(returncodes)
                  or any(package["outcome"] not in ("pass", "skip") for package in packages.values()))
        shared = any(sample["foreign"] for sample in samples)
        loads = [sample["load"] for sample in samples]
        metadata.update(wall_seconds=f"{wall:.3f}", result="fail" if failed else "pass",
                        shared="shared; cannot serve as a baseline" if shared else "unshared",
                        sampling_errors=len(sampling_errors), samples=len(samples), non_json_lines=bad_lines)
        if sampling_errors:
            metadata["baseline"] = "unavailable; process sampling failed"
            print("Process sampling failed: " + sampling_errors[0], file=sys.stderr)
        if loads:
            for key, load in (("load_start", loads[0]), ("load_end", loads[-1]),
                              ("load_peak", tuple(max(values) for values in zip(*loads)))):
                metadata[key] = ",".join(f"{value:.2f}" for value in load)
        metadata["git_hardened"] = sum(calls["hardened"] for calls in counts.values()) if counting else "-"
        metadata["git_other"] = sum(calls["other"] for calls in counts.values()) if counting else "-"
        report = render_report(metadata, packages, counts, args.tests, counting)
        (destination / "report.txt").write_text(report)
        print(report, end="")
    return int(failed)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"daemon-test-report: {error}", file=sys.stderr)
        sys.exit(1)
