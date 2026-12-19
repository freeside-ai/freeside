#!/usr/bin/env bash
# Regression suite for install-mac-app.sh --release-build. It runs the real
# script on a throwaway checkout with disposable certificates; Xcode, Go, and
# Apple's signing tools are stand-ins, so passing proves what the script asks
# for and refuses, not that Apple accepts the result. Tools that read or change
# an installed copy are stand-ins that record the call, and none may be called.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$root" <<'PY'
import base64
import datetime
import hashlib
import json
import os
import plistlib
import shutil
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

ROOT = Path(sys.argv[1])
TEAM, PREFIX = "ABCDE12345", "PREFX67890"
DEVELOPER_ID = "1.2.840.113635.100.6.1.13"
FEED = "https://example.invalid/mac-app/appcast.xml"
KEY = base64.b64encode(b"k" * 32).decode()
LIVE_TOOLS = ("defaults", "pgrep", "pkill", "open", "launchctl", "curl", "lsof", "osascript", "sudo", "installer",
              "xcrun", "spctl", "killall")
BUILD_TOOLS = ("uname", "go", "xcodebuild", "security", "codesign", "lipo", "segedit", "ditto")

STANDIN = r'''#!@PYTHON@
import base64, hashlib, json, os, plistlib, re, shutil, sys
from pathlib import Path
name, args, broken = Path(sys.argv[0]).name, sys.argv[1:], os.environ.get("BREAK", "")
with open(os.environ["CALLS"], "a") as calls:
    calls.write(" ".join([name] + args) + "\n")
MACHO, SEAL = b"MACHO\n", b"\nSEAL"

def option(flag):
    return args[args.index(flag) + 1] if flag in args else None

def content(path):
    return path.read_bytes().split(SEAL)[0]

def seal_file(path):
    return path if path.is_file() else path / "_CodeSignature/seal" if (path / "Versions").is_dir() \
        else path / "Contents/_CodeSignature/seal"

def bundle_digest(bundle):
    digest = hashlib.sha256()
    for path in sorted(bundle.rglob("*")):
        if path.is_file() and path != seal_file(bundle):
            digest.update(str(path.relative_to(bundle)).encode() + path.read_bytes())
    return digest.hexdigest()

def digest(path):
    return hashlib.sha256(content(path)).hexdigest() if path.is_file() else bundle_digest(path)

def read_seal(path):
    target = seal_file(path)
    data = target.read_bytes() if target.is_file() else b""
    if path.is_file():
        data = data.split(SEAL)[1] if SEAL in data else b""
    return json.loads(data) if data else sys.exit("code object is not signed at all")

def write_seal(path, seal):
    if path.is_file():
        path.write_bytes(content(path) + SEAL + json.dumps(dict(seal, digest=digest(path))).encode())
        return
    mains = [path / "Versions/B/Sparkle"] if (path / "Versions").is_dir() else (path / "Contents/MacOS").iterdir()
    for main in mains:
        write_seal(main, seal)
    seal_file(path).parent.mkdir(parents=True, exist_ok=True)
    seal_file(path).write_text("")
    seal_file(path).write_text(json.dumps(dict(seal, digest=digest(path))))

def verify(path):
    seal = read_seal(path)
    if seal["digest"] != digest(path):
        sys.exit("a sealed resource is missing or invalid")
    return seal

if name in @LIVE@:
    sys.exit(97)
elif name == "uname":
    print("Darwin")
elif name == "go" and args[0] == "run":
    print("sha256:" + "b" * 64)
elif name == "go":
    flags, output = option("-ldflags"), Path(option("-o"))
    if broken == "go":
        sys.exit("go: the fixture build broke")
    stamps = "\n".join(re.findall(r"-X (\S+)", flags)).encode()
    data = MACHO + stamps + b"\n"
    section = re.search(r"-linkmode=external '-extldflags=-sectcreate __TEXT __info_plist (\S+)'", flags)
    if section:
        data += b"\0" + Path(section.group(1)).read_bytes() + b"\0"
    output.write_bytes(data)
elif name == "xcodebuild":
    if broken == "xcodebuild":
        sys.exit("xcodebuild: the fixture build broke")
    settings = dict(arg.split("=", 1) for arg in args if re.match(r"[A-Z_]+=", arg))
    if settings["CODE_SIGNING_ALLOWED"] != "NO" or settings["ARCHS"] != "arm64":
        sys.exit("unexpected settings")
    app = Path(option("-derivedDataPath")) / "Build/Products/Release/FreesideMac.app"
    shutil.rmtree(app, ignore_errors=True)
    version = app / "Contents/Frameworks/Sparkle.framework/Versions/B"
    binaries = ["Contents/MacOS/FreesideMac"] + [str(version.relative_to(app) / part) for part in (
        "Sparkle", "Autoupdate", "Updater.app/Contents/MacOS/Updater",
        "XPCServices/Installer.xpc/Contents/MacOS/Installer",
        "XPCServices/Downloader.xpc/Contents/MacOS/Downloader")]
    if broken == "new-nested-code":
        binaries.append(str(version.relative_to(app) / "XPCServices/Other.xpc/Contents/MacOS/Other"))
    for binary in binaries:
        (app / binary).parent.mkdir(parents=True, exist_ok=True)
        (app / binary).write_bytes(MACHO + binary.encode())
        if "Sparkle" in binary:
            write_seal(app / binary, {"team": "SPARKLE000", "identifier": "sparkle", "runtime": True, "timestamp": True})
    if broken == "sparkle-layout":
        shutil.rmtree(version / "XPCServices/Downloader.xpc")
    (app / "Contents/Library/LaunchAgents").mkdir(parents=True)
    (app / "Contents/Info.plist").write_bytes(plistlib.dumps({
        "CFBundleIdentifier": settings["FREESIDE_MAC_BUNDLE_ID"], "CFBundleIconName": settings["FREESIDE_MAC_APP_ICON_NAME"],
        "CFBundleShortVersionString": settings["MARKETING_VERSION"],
        "CFBundleVersion": "1" if broken == "sequence" else settings["CURRENT_PROJECT_VERSION"],
        "LSMinimumSystemVersion": "15.0"}))
elif name == "security" and args[0] == "find-certificate":
    sys.stdout.write(Path(os.environ["KEYCHAIN"]).read_text())
elif name == "security":
    sys.stdout.buffer.write(Path(option("-i")).read_bytes())
elif name == "codesign" and "--sign" in args:
    path, identity = Path(args[-1]), option("--sign")
    entitlements = option("--entitlements")
    info = path / "Contents/Info.plist"
    identifier = option("--identifier") or (
        plistlib.loads(info.read_bytes())["CFBundleIdentifier"] if info.is_file() else path.name)
    write_seal(path, {
        "team": os.environ["SIGNING_TEAM"], "identifier": identifier, "identity": identity,
        "runtime": option("--options") == "runtime" and broken != "runtime",
        "timestamp": "--timestamp" in args and broken != "timestamp",
        "entitlements": Path(entitlements).read_text() if entitlements else ""})
elif name == "codesign" and "--verify" in args:
    seal = verify(Path(args[-1]))
    for arg in args:
        if arg.startswith("-R="):
            wanted = (f'identifier "{seal["identifier"]}"', f'subject.OU] = "{seal["team"]}"', "6.1.13", "apple generic")
            if not all(part in arg for part in wanted):
                sys.exit("does not satisfy its requirement")
elif name == "codesign" and "--entitlements" in args:
    sys.stdout.write(read_seal(Path(args[-1]))["entitlements"])
elif name == "codesign":
    seal = read_seal(Path(args[-1]))
    flags = "0x10000(runtime)" if seal["runtime"] else "0x0(none)"
    sys.stderr.write(f"CodeDirectory v=20500 size=1 flags={flags} hashes=1\nTeamIdentifier={seal['team']}\n")
    sys.stderr.write("Timestamp=Jan 1, 2026\n" if seal["timestamp"] else "Signed Time=Jan 1, 2026\n")
elif name == "lipo":
    path = Path(args[-1])
    if not path.read_bytes().startswith(MACHO):
        sys.exit("not a Mach-O file")
    print("x86_64" if broken == "launcher-architecture" and path.parent.name == "launcher" else "arm64")
elif name == "segedit":
    data = Path(args[0]).read_bytes().split(b"\0")[1]
    Path(args[-1]).write_bytes(data.replace(b"sha256:b", b"sha256:c") if broken == "launcher-metadata" else data)
elif name == "ditto":
    source, target = Path(args[0]), Path(args[1])
    if source.is_dir():
        shutil.copytree(source, target, symlinks=True)
    else:
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(source, target)
elif name == "plutil":
    path = Path(args[-1])
    if args[0] == "-create":
        path.write_bytes(plistlib.dumps({}))
        sys.exit(0)
    document = plistlib.loads(path.read_bytes())
    keys = [part.replace("\0", ".") for part in args[1].replace("\\.", "\0").split(".")]
    node = document
    try:
        for part in keys[:-1]:
            node = node[int(part)] if isinstance(node, list) else node[part]
        last = int(keys[-1]) if isinstance(node, list) else keys[-1]
        if args[0] == "-extract":
            value = node[last]
            if isinstance(value, bool):
                value = str(value).lower()
            elif isinstance(value, bytes):
                value = base64.b64encode(value).decode()
            elif hasattr(value, "strftime"):
                value = value.strftime("%Y-%m-%dT%H:%M:%SZ")
            print(value)
            sys.exit(0)
    except (KeyError, IndexError, ValueError, TypeError):
        sys.exit("no value at that key path")
    if args[0] == "-insert" and last in node:
        sys.exit("value already exists")
    node[last] = {"-string": str, "-bool": lambda text: text == "true", "-integer": int}[args[2]](args[3])
    path.write_bytes(plistlib.dumps(document))
'''

results = []


def check(what, condition, detail=""):
    results.append(bool(condition))
    if not condition:
        print(f"FAIL: {what}\n{detail}")


def run(*command, **options):
    return subprocess.run(command, check=True, capture_output=True, text=True, **options).stdout


class Fixture:
    def __init__(self, folder):
        self.folder = folder
        self.bin = folder / "bin"
        self.bin.mkdir()
        tools = LIVE_TOOLS + BUILD_TOOLS
        if os.environ.get("MAC_RELEASE_BUILD_TEST_PLUTIL") == "standin" or not shutil.which("plutil"):
            tools += ("plutil",)
        standin = STANDIN.replace("@PYTHON@", sys.executable).replace("@LIVE@", repr(LIVE_TOOLS))
        for tool in tools:
            (self.bin / tool).write_text(standin)
            (self.bin / tool).chmod(0o755)
        self.certificates = {
            "developer-id": self.certificate("developer-id", TEAM, DEVELOPER_ID),
            "development": self.certificate("development", TEAM, "1.2.840.113635.100.6.1.12"),
            "other-team": self.certificate("other-team", "ZZZZZ99999", DEVELOPER_ID),
        }
        self.keychain = folder / "keychain"
        self.keychain.write_text("".join(
            f"SHA-256 hash: {'0' * 64}\nSHA-1 hash: {sha1}\n{pem}" for sha1, pem, _ in self.certificates.values()))
        self.git_environment = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
        self.git_environment.update(GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_NOSYSTEM="1")
        self.repository = folder / "repository"
        for part in ("app/scripts", "app/Apps/macOS/LaunchAgents/release"):
            shutil.copytree(ROOT / part, self.repository / part)
        shutil.copy(ROOT / "app/Apps/macOS/FreesideMac.entitlements", self.repository / "app/Apps/macOS")
        (self.repository / "daemon").mkdir()
        (self.repository / "daemon/main.go").write_text("package main\n")
        self.git(self.repository, "init", "-q", "-b", "main")
        self.commit(self.repository, "First")
        self.git(self.repository, "tag", "v0.2.0")
        self.git(self.repository, "update-ref", "refs/remotes/origin/main", "HEAD")

    def certificate(self, name, team, purpose):
        key, pem, config = (self.folder / f"{name}.{kind}" for kind in ("key", "pem", "cnf"))
        config.write_text(f"[req]\ndistinguished_name=name\nx509_extensions=extensions\nprompt=no\n"
                          f"[name]\nCN=Fixture\nOU={team}\n[extensions]\n{purpose}=critical,DER:05:00\n")
        run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-config", str(config),
            "-keyout", str(key), "-out", str(pem))
        text = pem.read_text()
        der = base64.b64decode("".join(line for line in text.splitlines() if "-----" not in line))
        return hashlib.sha1(der).hexdigest().upper(), text, der

    def git(self, repository, *args):
        return run("git", "-C", str(repository), "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
                   *args, env=self.git_environment).strip()

    def commit(self, repository, message):
        self.git(repository, "add", "-A")
        self.git(repository, "commit", "-q", "-m", message)


class Case:
    def __init__(self, fixture, repository=None):
        self.fixture = fixture
        self.folder = Path(tempfile.mkdtemp(dir=fixture.folder))
        self.repository = self.folder / "repository"
        shutil.copytree(repository or fixture.repository, self.repository)
        self.home, self.output = self.folder / "home", self.folder / "output"
        self.home.mkdir()
        self.calls = self.folder / "calls"
        self.calls.write_text("")
        self.environment = dict(fixture.git_environment, HOME=str(self.home), CALLS=str(self.calls),
                                PATH=f"{fixture.bin}:{os.environ['PATH']}", KEYCHAIN=str(fixture.keychain),
                                SIGNING_TEAM=TEAM, FREESIDE_MAC_BUILD_DIR=str(self.folder / "build"))
        self.options = {
            "--channel": "stable", "--version": "0.2.0", "--sequence": "7", "--team": TEAM,
            "--identity": fixture.certificates["developer-id"][0], "--profile": self.profile(),
            "--feed-url": FEED, "--public-key": KEY, "--output": str(self.output)}

    def profile(self, **changes):
        identifier = f"{PREFIX}.ai.freeside.app.macos"
        values = {
            "ProvisionsAllDevices": True, "ExpirationDate": datetime.datetime(2099, 1, 1),
            "ApplicationIdentifierPrefix": [PREFIX], "TeamIdentifier": [TEAM],
            "DeveloperCertificates": [self.fixture.certificates["developer-id"][2]],
            "Entitlements": {"com.apple.application-identifier": identifier, "com.apple.developer.team-identifier": TEAM,
                             "keychain-access-groups": [f"{PREFIX}.*"]}}
        values.update(changes)
        path = self.folder / "release.provisionprofile"
        path.write_bytes(plistlib.dumps({key: value for key, value in values.items() if value is not None}))
        return str(path)

    def git(self, *args):
        return self.fixture.git(self.repository, *args)

    def build(self, *extra, broken=""):
        before = self.git("status", "--porcelain", "--ignored")
        arguments = [part for pair in self.options.items() if pair[1] is not None for part in pair]
        done = subprocess.run(
            ["bash", str(self.repository / "app/scripts/install-mac-app.sh"), "--release-build", *arguments, *extra],
            env=dict(self.environment, BREAK=broken), stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=120)
        called = {line.split(" ", 1)[0] for line in self.calls.read_text().splitlines()}
        check("no tool that reads or changes an installed copy is called", not called & set(LIVE_TOOLS), called)
        check("the home folder stays empty", not any(self.home.iterdir()))
        check("the checkout stays as it was", self.git("status", "--porcelain", "--ignored") == before)
        return done.returncode, done.stdout

    def info(self):
        return plistlib.loads((self.output / "Freeside.app/Contents/Info.plist").read_bytes())


def seal_of(path):
    return json.loads(path.read_bytes().split(b"\nSEAL")[1])


def builds_a_stable_release(fixture):
    case = Case(fixture)
    rc, output = case.build()
    check("a stable release builds", rc == 0, output)
    if rc:
        return
    commit = case.git("rev-parse", "HEAD")
    check("the output holds the app, the launcher, and their identity",
          sorted(path.name for path in case.output.iterdir()) == ["Freeside.app", "freesided", "release.json"])
    app, launcher = case.output / "Freeside.app", case.output / "freesided"
    info = case.info()
    for key, value in {
            "CFBundleIdentifier": "ai.freeside.app.macos", "CFBundleVersion": "7", "CFBundleShortVersionString": "0.2.0",
            "FreesideEnvironment": "prod", "FreesideReleaseTeam": TEAM, "FreesideReleaseChannel": "stable",
            "FreesideBuildCommit": commit, "FreesideDaemonBuild": commit, "FreesideLauncherBuild": "sha256:" + "b" * 64,
            "SUFeedURL": FEED, "SUPublicEDKey": KEY, "SURequireSignedFeed": True, "SUVerifyUpdateBeforeExtraction": True,
            "SUSignedFeedFailureExpirationInterval": 0, "SUEnableAutomaticChecks": False, "SUAutomaticallyUpdate": False,
            "SUAllowsAutomaticUpdates": False}.items():
        check(f"the app records {key}", info.get(key) == value, info.get(key))
    daemon = app / "Contents/Resources/freesided"
    unsigned = hashlib.sha256(daemon.read_bytes().split(b"\nSEAL")[0]).hexdigest()
    check("the app names the daemon it holds", info["FreesideDaemonDigest"] == unsigned)
    release = json.loads((case.output / "release.json").read_text())
    check("release.json states the release", release == {
        "channel": "stable", "version": "0.2.0", "sequence": 7, "team": TEAM, "bundle_identifier": "ai.freeside.app.macos",
        "commit": commit, "daemon_build": commit, "daemon_digest": unsigned, "launcher_build": "sha256:" + "b" * 64,
        "feed_url": FEED, "public_key": KEY, "minimum_system": "15.0", "daemon_reused": False}, release)
    resources = app / "Contents/Resources"
    for sealed, source in {"freeside-update": "freeside-update.sh",
                           "mac-update-transaction.sh": "mac-update-transaction.sh"}.items():
        check(f"the app seals {sealed}",
              (resources / sealed).read_bytes() == (ROOT / "app/scripts" / source).read_bytes())
    check("the update helper is executable", os.access(resources / "freeside-update", os.X_OK))
    agent = plistlib.loads((app / "Contents/Library/LaunchAgents/ai.freeside.daemon.plist").read_bytes())
    check("the app's LaunchAgent is the release one", agent["BundleProgram"] == "Contents/MacOS/FreesideMac")
    check("the daemon has its own identifier", seal_of(daemon)["identifier"] == "ai.freeside.freesided")
    check("the launcher has its own identifier", seal_of(launcher)["identifier"] == "ai.freeside.launcher")
    check("every signature uses the one identity", {seal_of(path)["identity"] for path in app.rglob("*")
          if path.is_file() and path.read_bytes().startswith(b"MACHO")} == {case.options["--identity"]})
    entitlements = plistlib.loads(json.loads(
        (app / "Contents/_CodeSignature/seal").read_text())["entitlements"].encode())
    check("the app's entitlements are expanded", entitlements == {
        "keychain-access-groups": [f"{PREFIX}.ai.freeside.app.macos"],
        "com.apple.application-identifier": f"{PREFIX}.ai.freeside.app.macos",
        "com.apple.developer.team-identifier": TEAM}, entitlements)
    check("only the app carries entitlements", not seal_of(daemon)["entitlements"] and not seal_of(launcher)["entitlements"])
    check("the host launcher seals the identity a host check reads",
          plistlib.loads(launcher.read_bytes().split(b"\0")[1]) == {
              "CFBundleInfoDictionaryVersion": "6.0", "CFBundleIdentifier": "ai.freeside.launcher",
              "CFBundleName": "freesided", "CFBundleVersion": "7", "CFBundleShortVersionString": "0.2.0",
              "FreesideLauncherBuild": "sha256:" + "b" * 64, "FreesideBuildCommit": commit})
    check("nothing is notarized or published", "notar" not in case.calls.read_text())

    again, other = Case(fixture), Case(fixture)
    for later in (again, other):
        (later.repository / "app/note").write_text("app change")
    (other.repository / "daemon/main.go").write_text("package main // changed\n")
    for later in (again, other):
        fixture.commit(later.repository, "Later")
        later.git("update-ref", "refs/remotes/origin/main", "HEAD")
        later.options.update({"--channel": "main", "--version": "0.3.0", "--sequence": "8", "--previous-app": str(app)})

    def reuses():
        rc, output = again.build()
        check("a main release builds from a commit on main", rc == 0, output)
        check("an unchanged daemon keeps its signed bytes", rc == 0 and daemon.read_bytes() ==
              (again.output / "Freeside.app/Contents/Resources/freesided").read_bytes())
        check("the reuse is recorded", rc == 0 and json.loads((again.output / "release.json").read_text())["daemon_reused"])
        check("the host launcher is new", rc == 0 and (again.output / "freesided").read_bytes() != launcher.read_bytes())

    def replaces():
        rc, output = other.build()
        check("a release with a changed daemon builds", rc == 0, output)
        check("a changed daemon is signed afresh", rc == 0 and daemon.read_bytes() !=
              (other.output / "Freeside.app/Contents/Resources/freesided").read_bytes())
        check("the new daemon is recorded", rc == 0 and other.info()["FreesideDaemonBuild"] == other.git("rev-parse", "HEAD")
              and not json.loads((other.output / "release.json").read_text())["daemon_reused"])

    def refuses_previous(what, change):
        def attempt():
            later = Case(fixture, again.repository)
            previous = later.folder / "Previous.app"
            shutil.copytree(app, previous)
            change(previous)
            later.options.update(again.options)
            later.options.update({"--output": str(later.output), "--profile": later.profile(),
                                  "--previous-app": str(previous)})
            rc, output = later.build()
            check(f"{what} is refused", rc == 1 and "--previous-app" in output and not later.output.exists(), output)
        return attempt

    def append(previous):
        with open(previous / "Contents/Resources/freesided", "ab") as tampered:
            tampered.write(b"x")

    def reteam(previous):
        seal = previous / "Contents/_CodeSignature/seal"
        seal.write_text(seal.read_text().replace(TEAM, "ZZZZZ99999", 1))

    return [reuses, replaces, refuses_previous("a changed previous app", append),
            refuses_previous("another team's previous app", reteam)]


REFUSALS = []


def refusal(what, reason, broken="", output_exists=False, extra=()):
    def register(change):
        def attempt(fixture):
            case = Case(fixture)
            change(case)
            rc, output = case.build(*extra, broken=broken)
            check(f"{what} is refused", rc == 1 and reason in output, output)
            check(f"{what} leaves no output", output_exists or not case.output.exists())
        REFUSALS.append(attempt)
        return change
    return register


def options(**changes):
    named = {"--" + key.replace("_", "-"): value for key, value in changes.items()}
    return lambda case: case.options.update(named)


def unchanged(case):
    return None


def certificate(name):
    return lambda case: case.options.update({"--identity": case.fixture.certificates[name][0]})


def profile(**changes):
    return lambda case: case.options.update({"--profile": case.profile(**changes)})


refusal("a changed checkout", "needs a clean checkout")(
    lambda case: (case.repository / "daemon/main.go").write_text("package other\n"))
refusal("an untracked file", "needs a clean checkout")(
    lambda case: (case.repository / "daemon/new.go").write_text("package main\n"))
refusal("a stable build of an untagged commit", "to be the tag v0.2.0")(lambda case: case.git("tag", "-d", "v0.2.0"))
refusal("a stable build of another version's tag", "to be the tag v0.2.1")(options(version="0.2.1"))
refusal("a main build of an unmerged commit", "that is on origin/main")(lambda case: (
    case.git("commit", "-q", "--allow-empty", "-m", "Unmerged"), case.options.update({"--channel": "main"})))
refusal("a development certificate", "not a Developer ID Application certificate")(
    certificate("development"))
refusal("another team's certificate", "doesn't belong to team")(certificate("other-team"))
refusal("a certificate that isn't there", "could not encode")(options(identity="0" * 40))
refusal("a development profile", "isn't a Developer ID distribution profile")(profile(ProvisionsAllDevices=None))
refusal("an expired profile", "--profile expired")(
    lambda case: case.options.update({"--profile": case.profile(ExpirationDate=datetime.datetime(2020, 1, 1))}))
refusal("another certificate's profile", "is not authorized by")(
    lambda case: case.options.update({"--profile": case.profile(
        DeveloperCertificates=[case.fixture.certificates["other-team"][2]])}))
refusal("another team's profile", "the profile Team ID")(profile(TeamIdentifier=["ZZZZZ99999"]))
refusal("a failed daemon build", "the fixture build broke", "go")(unchanged)
refusal("a failed app build", "the fixture build broke", "xcodebuild")(unchanged)
refusal("an app with another sequence", "the release sequence is '1'", "sequence")(unchanged)
refusal("a Sparkle with another layout", "has no XPCServices/Downloader.xpc", "sparkle-layout")(unchanged)
refusal("nested code the build doesn't sign", "isn't signed by team", "new-nested-code")(unchanged)
refusal("code without the hardened runtime", "lacks the hardened runtime", "runtime")(unchanged)
refusal("code without a secure timestamp", "has no secure timestamp", "timestamp")(unchanged)
refusal("a signature from another team", "isn't signed by team")(
    lambda case: case.environment.update(SIGNING_TEAM="ZZZZZ99999"))
refusal("an Intel host launcher", "isn't an Apple silicon build", "launcher-architecture")(unchanged)
refusal("launcher metadata for another build", "the host launcher's build", "launcher-metadata")(unchanged)
refusal("an output that exists", "--output already exists", output_exists=True)(lambda case: case.output.mkdir())
refusal("an output that is a dangling link", "--output already exists", output_exists=True)(
    lambda case: case.output.symlink_to("nowhere"))
refusal("a relative output", "--output must be absolute")(options(output="here"))
refusal("a missing option", "--channel must be")(options(channel=None))
refusal("an unknown channel", "--channel must be")(options(channel="beta"))
refusal("a version with a suffix", "--version must be X.Y.Z")(options(version="0.2.0-rc1"))
refusal("a zero sequence", "--sequence must be")(options(sequence="0"))
refusal("a malformed team", "--team must be")(options(team='ABC" or'))
refusal("an identity given by name", "--identity must be")(options(identity="Developer ID Application"))
refusal("an http feed", "--feed-url must be an https URL")(options(feed_url="http://example.invalid/a.xml"))
refusal("a feed with a login", "--feed-url must be an https URL")(options(feed_url="https://me:x@example.invalid/a.xml"))
refusal("a malformed key", "--public-key must be")(options(public_key="short"))
refusal("a prebuilt daemon", "doesn't take --daemon-path", extra=("--daemon-path", "/bin/ls"))(unchanged)
refusal("an option with no value", "--previous-app needs a value", extra=("--previous-app",))(unchanged)
refusal("a build folder with a space", "can't contain spaces")(
    lambda case: case.environment.update(FREESIDE_MAC_BUILD_DIR=str(case.folder / "a b")))

with tempfile.TemporaryDirectory() as temporary:
    fixture = Fixture(Path(temporary).resolve())
    with ThreadPoolExecutor(max_workers=int(os.environ.get("MAC_RELEASE_BUILD_TEST_JOBS", "6"))) as pool:
        first = pool.submit(builds_a_stable_release, fixture)
        running = [pool.submit(attempt, fixture) for attempt in REFUSALS]
        running += [pool.submit(attempt) for attempt in first.result() or []]
        for done in running:
            done.result()

print(f"{results.count(True)} passed, {results.count(False)} failed")
sys.exit(0 if all(results) else 1)
PY
