#!/usr/bin/env bash
# Regression suite for scripts/mac-release.py. Every signing, notarization, and
# archive tool is a stand-in and every key is disposable: no network, no
# Keychain, no Apple service. Passing proves the driver's checks, not that Apple
# accepts a release.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$root/scripts/mac-release.py" <<'PY'
import base64
import hashlib
import json
import os
import plistlib
import re
import shutil
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

DRIVER = sys.argv[1]
TEAM = "ABCDE12345"
URL = "https://example.invalid/mac-app/"
TOOLS = ("codesign", "xcrun", "spctl", "ditto", "pkgbuild", "pkgutil", "segedit", "swift", "sign_update")

STANDIN = r'''#!@PYTHON@
import base64, hashlib, json, os, plistlib, shutil, sys, zipfile
from pathlib import Path
name, args, broken = Path(sys.argv[0]).name, sys.argv[1:], os.environ.get("BREAK", "")
with open(os.environ["CALLS"], "a") as calls:
    calls.write(" ".join([name] + args[:3]) + "\n")
def public(seed):
    return base64.b64encode(hashlib.sha256(seed).digest()).decode()
def signature(key, data):
    return base64.b64encode(hashlib.sha512(key.encode() + data).digest()).decode()
def zipped(source, target):
    with zipfile.ZipFile(target, "w") as out:
        for path in sorted(source.rglob("*")):
            if path.is_file():
                out.write(path, Path(source.name) / path.relative_to(source))
def fail(when):
    if broken == when:
        sys.exit(f"{when} failed")
if name == "codesign":
    target = Path(args[-1])
    fail("app-signature" if target.name == "Freeside.app" else "launcher-signature")
    if "notarized" in " ".join(args) and not (target / "Contents/CodeResources").exists():
        sys.exit("not notarized")
elif name == "xcrun" and args[0] == "notarytool":
    kind = "app" if args[2].endswith(".zip") else "package"
    print(json.dumps({"id": "fixture", "status": "Invalid" if broken == f"notary-{kind}" else "Accepted"}))
elif name == "xcrun" and args[0] == "stapler":
    target = Path(args[2])
    ticket = target / "Contents/CodeResources" if target.is_dir() else Path(f"{target}.ticket")
    if args[1] == "staple" and broken != "staple":
        ticket.write_text("ticket")
    elif not ticket.exists():
        sys.exit("no ticket")
elif name == "spctl":
    fail(f"gatekeeper-{args[2]}")
elif name == "ditto" and args[0] == "-c":
    zipped(Path(args[-2]), args[-1])
    if broken == "extra-in-archive" and "notarize" not in args[-1]:
        with zipfile.ZipFile(args[-1], "a") as out:
            out.writestr("extra", "x")
elif name == "ditto" and args[0] == "-x":
    with zipfile.ZipFile(args[-2]) as source:
        source.extractall(args[-1])
elif name == "ditto":
    shutil.copytree(args[0], args[1])
elif name == "pkgbuild":
    option = dict(zip(args[:-1], args[1:]))
    launcher = Path(option["--root"], "freesided").read_bytes()
    Path(args[-1]).write_text(json.dumps({"id": option["--identifier"], "version": option["--version"],
                                          "launcher": base64.b64encode(launcher).decode()}))
elif name == "pkgutil" and args[0] == "--check-signature":
    print("   1. Developer ID Installer: Fixture (%s)" % ("ZZZZZ99999" if broken == "package-team" else "ABCDE12345"))
elif name == "pkgutil":
    package, out = json.loads(Path(args[1]).read_text()), Path(args[2])
    (out / "Payload").mkdir(parents=True)
    (out / "Bom").write_text("bom")
    scripts = "<scripts/>" if broken == "package-scripts" else ""
    version = "1" if broken == "package-version" else package["version"]
    (out / "PackageInfo").write_text(f'<pkg-info identifier="{package["id"]}" version="{version}">{scripts}</pkg-info>')
    launcher = base64.b64decode(package["launcher"])
    (out / "Payload/freesided").write_bytes(launcher + (b"x" if broken == "packaged-bytes" else b""))
    if broken == "package-extra":
        (out / "Payload/extra").write_text("x")
elif name == "segedit":
    Path(args[-1]).write_bytes(Path(args[0]).read_bytes().split(b"\0")[1])
elif name == "swift":
    _, _, key, given, path = args
    sys.exit(0 if given == signature(key, Path(path).read_bytes()) else 1)
elif name == "sign_update":
    key, path = public(os.environ["SEED"].encode()), Path(args[-1])
    if path.suffix == ".xml":
        fail("sign-feed")
        data = path.read_bytes()
        if broken == "feed-rewrite":
            data = data.replace(b"<freeside:commit>a", b"<freeside:commit>b")
        block = f"<!-- sparkle-signatures:\nedSignature: {signature(key, data)}\nlength: {len(data)}\n-->\n"
        path.write_bytes(data + block.encode())
    else:
        print(signature(key, path.read_bytes()))
'''


def key(seed):
    return base64.b64encode(hashlib.sha256(seed.encode()).digest()).decode()


results = []


def check(what, condition, detail=""):
    results.append(bool(condition))
    if not condition:
        print(f"FAIL: {what} {detail}")


class Case:
    def __init__(self, folder):
        self.folder = Path(folder)
        self.bin, self.site = self.folder / "bin", self.folder / "site"
        self.bin.mkdir()
        self.site.mkdir()
        for tool in TOOLS:
            (self.bin / tool).write_text(STANDIN.replace("@PYTHON@", sys.executable))
            (self.bin / tool).chmod(0o755)
        self.feed = self.site / "appcast.xml"

    def copy(self):
        other = object.__new__(Case)
        other.folder = Path(tempfile.mkdtemp(dir=self.folder))
        other.bin, other.site = self.bin, other.folder / "site"
        shutil.copytree(self.site, other.site)
        other.feed = other.site / "appcast.xml"
        return other

    def run_signer(self):
        subprocess.run([str(self.bin / "sign_update"), str(self.feed)], check=True,
                       env=dict(os.environ, SEED="one", CALLS=str(self.folder / "calls")))

    def build(self, channel, sequence, version="0.2.0", seed="one", info=None, launcher=None):
        build = Path(tempfile.mkdtemp(dir=self.folder))
        release = {
            "channel": channel, "version": version, "sequence": sequence, "team": TEAM,
            "bundle_identifier": "ai.freeside.app.macos", "commit": "a" * 40, "daemon_build": "b" * 40,
            "daemon_digest": "d" * 64, "launcher_build": "sha256:" + "c" * 64,
            "feed_url": URL + "appcast.xml", "public_key": key(seed), "minimum_system": "15.0",
            "daemon_reused": False}
        (build / "release.json").write_text(json.dumps(release))
        contents = build / "Freeside.app/Contents"
        contents.mkdir(parents=True)
        (contents / "Info.plist").write_bytes(plistlib.dumps({
            "CFBundleIdentifier": "ai.freeside.app.macos", "CFBundleVersion": str(sequence),
            "CFBundleShortVersionString": version, "FreesideEnvironment": "prod", "FreesideReleaseTeam": TEAM,
            "FreesideReleaseChannel": channel, "FreesideBuildCommit": "a" * 40, "FreesideDaemonBuild": "b" * 40,
            "FreesideDaemonDigest": "d" * 64, "FreesideLauncherBuild": "sha256:" + "c" * 64,
            "SUFeedURL": URL + "appcast.xml", "SUPublicEDKey": key(seed), "SURequireSignedFeed": True,
            "SUVerifyUpdateBeforeExtraction": True, "SUSignedFeedFailureExpirationInterval": 0,
            "SUEnableAutomaticChecks": False, **(info or {})}))
        (build / "freesided").write_bytes(b"code\0" + plistlib.dumps({
            "CFBundleIdentifier": "ai.freeside.launcher", "CFBundleVersion": str(sequence),
            "CFBundleShortVersionString": version, "FreesideLauncherBuild": "sha256:" + "c" * 64,
            "FreesideBuildCommit": "a" * 40, **(launcher or {})}))
        return build

    def run(self, *arguments, seed="one", broken=""):
        environment = dict(os.environ, PATH=f"{self.bin}:{os.environ['PATH']}", SEED=seed, BREAK=broken,
                           CALLS=str(self.folder / "calls"), TMPDIR=str(self.folder))
        done = subprocess.run([sys.executable, DRIVER, *map(str, arguments)], env=environment,
                              capture_output=True, text=True, check=False)
        return done.returncode, done.stdout + done.stderr

    def seal(self, build, *more, seed="one", broken=""):
        return self.run("seal", "--build", build, "--site", self.site, "--asset-url", URL,
                        "--installer-identity", "F" * 40, "--notary-profile", "fixture",
                        "--sign-update", self.bin / "sign_update", *more, seed=seed, broken=broken)

    def validate(self, public_key=None, team=TEAM):
        return self.run("validate", "--site", self.site, "--asset-url", URL,
                        "--public-key", public_key or key("one"), "--team", team)

    def published(self):
        return {str(path.relative_to(self.site)): path.read_bytes() for path in self.site.rglob("*") if path.is_file()}


def refused(case, what, result, before, reason):
    rc, output = result
    check(f"{what} is refused", rc == 1, f"rc {rc}: {output}")
    check(f"{what} says why", reason in output, output)
    check(f"{what} leaves the published files alone", case.published() == before)


with tempfile.TemporaryDirectory() as folder:
    case = Case(folder)
    refused(case, "a missing feed", case.seal(case.build("stable", 7)), {}, "pass --first-release")
    rc, output = case.seal(case.build("stable", 7), "--first-release")
    check("a first release seals", rc == 0, output)
    check("it says nothing was published", "Nothing was published" in output, output)
    rc, output = case.seal(case.build("main", 9, "0.3.0"))
    check("a main release joins the feed", rc == 0, output)
    rc, output = case.validate()
    check("both entries validate", rc == 0 and re.findall(r"^(\w+): (\S+) sequence (\d+)", output, re.M) ==
          [("stable", "0.2.0", "7"), ("main", "0.3.0", "9")], output)
    check("each release has its two assets", sorted(path.name for path in (case.site / "assets").iterdir()) == [
        "Freeside-0.2.0-7.zip", "Freeside-0.3.0-9.zip",
        "freeside-host-launcher-0.2.0-7.pkg", "freeside-host-launcher-0.3.0-9.pkg"])
    feed = case.feed.read_text()
    for name in ("bundleIdentifier", "team", "architecture", "sequence", "commit", "daemonBuild", "launcherBuild",
                 "daemonDigest", "archiveSHA256", "hostPackageURL", "hostPackageLength", "hostPackageSHA256"):
        check(f"the feed carries {name} per entry", feed.count(f"<freeside:{name}>") == 2)
    last_good = case.published()

    parallel = []

    def refuses(what, reason, sequence=10, seed="one", broken="", **build):
        def run():
            copy = case.copy()
            refused(copy, what, copy.seal(copy.build("main", sequence, "0.4.0", **build), seed=seed, broken=broken),
                    last_good, reason)
        parallel.append(run)

    for sequence in (9, 8):
        refuses(f"sequence {sequence}", "isn't above 9", sequence=sequence)
    for broken, reason in {
        "app-signature": "isn't a notarized app signed by the publisher",
        "launcher-signature": "host launcher isn't signed by the publisher",
        "notary-app": "Apple did not notarize Freeside-notarize.zip: Invalid",
        "notary-package": "Apple did not notarize freeside-host-launcher-0.4.0-10.pkg: Invalid",
        "staple": "could not staple Freeside.app",
        "gatekeeper-execute": "Gatekeeper rejects the app",
        "gatekeeper-install": "Gatekeeper rejects the host package",
        "extra-in-archive": "the archive holds more than Freeside.app",
        "package-team": "Developer ID Installer certificate",
        "package-scripts": "the host package runs scripts",
        "package-version": "the host package names another release",
        "package-extra": "holds more than the launcher",
        "packaged-bytes": "the packaged launcher isn't the one that was built",
        "sign-feed": "Sparkle could not sign the feed",
    }.items():
        refuses(broken, reason, broken=broken)
    refuses("a signer with another key", "new signature doesn't verify with the pinned public key", seed="two")
    for field, value in {"CFBundleVersion": "11", "FreesideReleaseTeam": "ZZZZZ99999", "SURequireSignedFeed": False,
                         "SUSignedFeedFailureExpirationInterval": 1, "SUPublicEDKey": key("two")}.items():
        refuses(f"an app whose {field} disagrees", f"the built app's {field} doesn't match", info={field: value})
    for field, value in {"CFBundleVersion": "11", "FreesideLauncherBuild": "sha256:" + "e" * 64,
                         "CFBundleIdentifier": "ai.freeside.freesided"}.items():
        refuses(f"a launcher whose {field} disagrees", f"the host launcher's {field} doesn't match",
                launcher={field: value})

    def tampered(what, change, reason):
        def run():
            copy = case.copy()
            change(copy)
            before = copy.published()
            rc, output = copy.validate()
            check(f"validate refuses {what}", rc == 1 and reason in output, output)
            refused(copy, f"sealing over {what}", copy.seal(copy.build("main", 10)), before, reason)
        parallel.append(run)

    def feed_becomes(change):
        return lambda copy: copy.feed.write_bytes(change(copy.feed.read_bytes()))

    def resigned(old, new):
        def change(copy):
            content = copy.feed.read_bytes().split(b"<!-- sparkle-signatures")[0]
            check(f"the feed has {old!r} to change", old in content)
            copy.feed.write_bytes(content.replace(old, new))
            copy.run_signer()
        return change

    tampered("an edited feed", feed_becomes(lambda data: data.replace(b"0.3.0", b"0.9.0")),
             "the feed's signature doesn't verify")
    tampered("an unsigned feed", feed_becomes(lambda data: data.split(b"<!-- sparkle")[0]), "no signature at its end")
    tampered("content after the signature", feed_becomes(lambda data: data + b"<rss/>"), "no signature at its end")
    tampered("a changed asset", lambda copy: (copy.site / "assets/Freeside-0.2.0-7.zip").write_bytes(b"x"),
             "isn't the file the feed names")
    tampered("a missing package", lambda copy: (copy.site / "assets/freeside-host-launcher-0.3.0-9.pkg").unlink(),
             "is missing")
    tampered("a signed entry with no channel", resigned(b"<sparkle:channel>main</sparkle:channel>", b""), "exactly one")
    tampered("two signed stable entries", resigned(b"channel>main<", b"channel>stable<"), "two entries for one channel")
    tampered("a signed http URL", resigned(b"https://example", b"http://example"), "isn't https")
    tampered("a signed URL elsewhere", resigned(b"https://example.invalid/mac-app/Freeside-0.3",
                                                b"https://elsewhere.invalid/Freeside-0.3"), "isn't under")
    tampered("a signed document type", resigned(b"<rss", b"<!DOCTYPE rss><rss"), "document type")
    with ThreadPoolExecutor(max_workers=6) as pool:
        for done in [pool.submit(run) for run in parallel]:
            done.result()

    rc, output = case.validate(team="ZZZZZ99999")
    check("validate refuses another team", rc == 1 and "for another team" in output, output)

    stale = case.site / "assets/Freeside-0.4.0-10.zip"
    stale.write_bytes(b"published earlier")
    before = case.published()
    refused(case, "an asset name already used", case.seal(case.build("main", 10, "0.4.0")), before,
            "a published asset never changes")
    stale.unlink()

    rc, output = case.seal(case.build("main", 10, "0.4.0", seed="two"))
    check("a release carrying a new key is refused under the old signer", rc == 1, output)
    rc, output = case.seal(case.build("main", 10, "0.4.0", seed="two"), "--feed-public-key", key("one"))
    check("a rotation release is signed with the old key", rc == 0 and case.validate()[0] == 0, output)
    rc, output = case.seal(case.build("main", 11, "0.5.0", seed="two"), "--previous-feed-public-key", key("one"), seed="two")
    check("the next one re-signs both entries with the new key", rc == 0 and case.validate(key("two"))[0] == 0, output)
    check("no working files are left", not [path for path in case.folder.glob("freeside-release-*")])
    calls = (case.folder / "calls").read_text()
    check("notarization is the only Apple call", "altool" not in calls and "upload" not in calls)

print(f"{results.count(True)} passed, {results.count(False)} failed")
sys.exit(0 if all(results) else 1)
PY
