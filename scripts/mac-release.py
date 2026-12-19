#!/usr/bin/env python3
"""Seal one Freeside release and its signed update feed (issue #2939).

It runs in the signing account, on the output of
`app/scripts/install-mac-app.sh --release-build`, and publishes nothing.

  mac-release.py seal --build DIR --site DIR --asset-url URL
      --installer-identity SHA1 --notary-profile NAME --sign-update PATH
      [--sparkle-account NAME] [--feed-public-key KEY]
      [--previous-feed-public-key KEY] [--first-release]
  mac-release.py validate --site DIR --asset-url URL --public-key KEY
      --team TEAMID

`--site` is the local copy of what is published: `appcast.xml` and `assets/`.
`seal` notarizes and staples the app and the host package, checks both, adds
them to `assets/` under names that carry the sequence, and replaces
`appcast.xml` last, in one rename. Any failure before that leaves the last good
feed, and an existing asset is never overwritten. A person then uploads the new
assets to `--asset-url`, and the feed only after them.

The feed holds at most one entry per channel. `seal` keeps the other channel's
entry, re-signs both archives with the feed key, and refuses a sequence that
isn't above every one in the feed, so an installed copy never moves back. With
no feed in `--site` it stops unless `--first-release` says there was none.

The feed and archives are signed by Sparkle's `sign_update` and verified here
with CryptoKit against the public key the app pins. The keys stay in the
Keychain: this script takes a notarytool profile name, a certificate's
fingerprint, and a Sparkle account name, never a secret. During a key rotation
the first release that carries the new public key is still signed with the old
one, which `--feed-public-key` names. After it, `--previous-feed-public-key`
names the key that signed the feed being replaced.

The host package holds one file, the launcher `freesided`, and no scripts. Its
signature and the launcher's are checked separately. The launcher's layout is
in app/scripts/mac-release-build.sh. The feed grants a host no authority: its
applier checks the launcher itself (#4635).

Exit codes: 0 done, 1 refused, 2 usage.
"""

import argparse
import hashlib
import json
import os
import plistlib
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path

SPARKLE = "http://www.andymatuschak.org/xml-namespaces/sparkle"
FREESIDE = "https://freeside.ai/xml-namespaces/release"
BUNDLE_ID = "ai.freeside.app.macos"
LAUNCHER_ID = "ai.freeside.launcher"
LAUNCHER_LOCATION = "/Library/Application Support/Freeside/host-launcher"
CHANNELS = ("stable", "main")
SIGNATURE_OPEN = b"<!-- sparkle-signatures:\n"
SIGNATURE_CLOSE = b"-->"
MAXIMUM_LENGTH = 1 << 30
VERSION = r"(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)"
IDENTITY_SHAPES = {
    "bundleIdentifier": re.escape(BUNDLE_ID),
    "team": r"[A-Z0-9]{10}",
    "architecture": "arm64",
    "sequence": r"[1-9]\d{0,17}",
    "commit": r"[0-9a-f]{40}",
    "daemonBuild": r"[0-9a-f]{40}",
    "launcherBuild": r"sha256:[0-9a-f]{64}",
    "daemonDigest": r"[0-9a-f]{64}",
    "archiveSHA256": r"[0-9a-f]{64}",
    "hostPackageURL": r"https://\S+",
    "hostPackageLength": r"[1-9]\d*",
    "hostPackageSHA256": r"[0-9a-f]{64}",
}
VERIFY_PROGRAM = """
import CryptoKit
import Foundation
let arguments = CommandLine.arguments
guard arguments.count == 4, let key = Data(base64Encoded: arguments[1]), key.count == 32,
    let signature = Data(base64Encoded: arguments[2]), signature.count == 64,
    let content = FileManager.default.contents(atPath: arguments[3]),
    let publicKey = try? Curve25519.Signing.PublicKey(rawRepresentation: key)
else { exit(64) }
exit(publicKey.isValidSignature(signature, for: content) ? 0 : 1)
"""


class Refused(Exception):
    pass


def require(condition, message):
    if not condition:
        raise Refused(message)


def run(*command, why):
    done = subprocess.run([str(part) for part in command], capture_output=True, text=True, check=False)
    if done.returncode != 0:
        detail = (done.stderr or done.stdout).strip()[-2000:]
        raise Refused(f"{why} ({command[0]} exited {done.returncode}): {detail}")
    return done.stdout + done.stderr


def sha256(path):
    digest = hashlib.sha256()
    with open(path, "rb") as source:
        for chunk in iter(lambda: source.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def developer_id(identifier, team):
    return (
        f'anchor apple generic and identifier "{identifier}" and '
        "certificate 1[field.1.2.840.113635.100.6.2.6] exists and "
        "certificate leaf[field.1.2.840.113635.100.6.1.13] exists and "
        f'certificate leaf[subject.OU] = "{team}"'
    )


class Signer:
    def __init__(self, tool, account, public_key):
        self.tool = tool
        self.account = ["--account", account] if account else []
        self.public_key = public_key

    def sign_archive(self, path):
        signature = run(self.tool, *self.account, "-p", path, why="Sparkle could not sign the archive").strip()
        verify(self.public_key, signature, path, f"{path.name}'s new signature")
        return signature

    def sign_feed(self, path):
        run(self.tool, *self.account, path, why="Sparkle could not sign the feed")


def verify(public_key, signature, path, what):
    done = subprocess.run(
        ["swift", "-e", VERIFY_PROGRAM, public_key, signature, str(path)],
        capture_output=True, text=True, check=False)
    require(done.returncode == 0, f"{what} doesn't verify with the pinned public key")


def signed_content(data):
    head, marker, tail = data.rpartition(SIGNATURE_OPEN)
    block, closing, rest = tail.partition(SIGNATURE_CLOSE)
    require(marker and closing and not rest.strip(), "the feed has no signature at its end")
    fields = dict(line.split(": ", 1) for line in block.decode().splitlines() if ": " in line)
    require(fields.get("length") == str(len(head)), "the feed's signed length doesn't match its content")
    return head, fields.get("edSignature", "")


class Entry:
    def __init__(self, channel, version, minimum_system, archive_url, archive_length, signature, fields):
        self.channel = channel
        self.version = version
        self.minimum_system = minimum_system
        self.archive_url = archive_url
        self.archive_length = archive_length
        self.signature = signature
        self.fields = fields

    @property
    def sequence(self):
        return int(self.fields["sequence"])

    @classmethod
    def parse(cls, item):
        def text(name, parent=item):
            found = parent.findall(name)
            require(len(found) == 1 and found[0].text, f"a feed entry needs exactly one {name}")
            return found[0].text

        enclosures = item.findall("enclosure")
        require(len(enclosures) == 1, "a feed entry needs exactly one enclosure")
        enclosure = enclosures[0]
        entry = cls(
            text(f"{{{SPARKLE}}}channel"), text(f"{{{SPARKLE}}}shortVersionString"),
            text(f"{{{SPARKLE}}}minimumSystemVersion"), enclosure.get("url", ""), enclosure.get("length", ""),
            enclosure.get(f"{{{SPARKLE}}}edSignature", ""),
            {name: text(f"{{{FREESIDE}}}{name}") for name in IDENTITY_SHAPES})
        require(text(f"{{{SPARKLE}}}version") == entry.fields["sequence"], "a feed entry names two sequences")
        entry.check_shape()
        return entry

    def check_shape(self):
        require(self.channel in CHANNELS, f"unknown feed channel {self.channel!r}")
        require(re.fullmatch(VERSION, self.version), f"malformed version {self.version!r}")
        require(re.fullmatch(r"\d+(\.\d+){0,2}", self.minimum_system), "malformed minimum system version")
        require(re.fullmatch(r"https://\S+", self.archive_url), "the archive URL isn't https")
        for name, shape in IDENTITY_SHAPES.items():
            require(re.fullmatch(shape, self.fields[name]), f"malformed {name} in the {self.channel} entry")
        for length in (self.archive_length, self.fields["hostPackageLength"]):
            require(re.fullmatch(r"[1-9]\d*", length) and int(length) <= MAXIMUM_LENGTH, "an asset's length is out of range")

    def element(self):
        item = ET.Element("item")
        ET.SubElement(item, "title").text = f"Freeside {self.version}"
        ET.SubElement(item, f"{{{SPARKLE}}}channel").text = self.channel
        ET.SubElement(item, f"{{{SPARKLE}}}version").text = self.fields["sequence"]
        ET.SubElement(item, f"{{{SPARKLE}}}shortVersionString").text = self.version
        ET.SubElement(item, f"{{{SPARKLE}}}minimumSystemVersion").text = self.minimum_system
        for name in IDENTITY_SHAPES:
            ET.SubElement(item, f"{{{FREESIDE}}}{name}").text = self.fields[name]
        ET.SubElement(item, "enclosure", {
            "url": self.archive_url, "length": self.archive_length, "type": "application/octet-stream",
            f"{{{SPARKLE}}}edSignature": self.signature})
        return item


def asset_name(url, asset_url):
    require(url.startswith(asset_url), f"{url} isn't under {asset_url}")
    name = url[len(asset_url):]
    require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.-]*", name), f"{url} names no asset")
    return name


def read_feed(path, public_key):
    data = path.read_bytes()
    content, signature = signed_content(data)
    with tempfile.NamedTemporaryFile() as signed:
        signed.write(content)
        signed.flush()
        verify(public_key, signature, signed.name, "the feed's signature")
    require(b"<!DOCTYPE" not in content and b"<!ENTITY" not in content, "the feed declares a document type")
    root = ET.fromstring(content)
    require(root.tag == "rss" and len(root) == 1 and root[0].tag == "channel", "the feed isn't one RSS channel")
    return [Entry.parse(item) for item in root[0].findall("item")]


def find_asset(url, asset_url, folders):
    name = asset_name(url, asset_url)
    for folder in folders:
        asset = folder / name
        if asset.is_file() and not asset.is_symlink():
            return asset
    raise Refused(f"{name} is missing from {folders[-1]}")


def check_entries(entries, folders, asset_url, team):
    require(entries, "the feed has no entry")
    channels = [entry.channel for entry in entries]
    require(len(set(channels)) == len(channels), "the feed has two entries for one channel")
    sequences = [entry.sequence for entry in entries]
    require(len(set(sequences)) == len(sequences), "two feed entries share a sequence")
    for entry in entries:
        require(entry.fields["team"] == team, f"the {entry.channel} entry is for another team")
        for url, length, digest in (
            (entry.archive_url, entry.archive_length, entry.fields["archiveSHA256"]),
            (entry.fields["hostPackageURL"], entry.fields["hostPackageLength"], entry.fields["hostPackageSHA256"]),
        ):
            asset = find_asset(url, asset_url, folders)
            require(str(asset.stat().st_size) == length and sha256(asset) == digest, f"{asset} isn't the file the feed names")


def validate_feed(feed, folders, asset_url, public_key, team):
    entries = read_feed(feed, public_key)
    check_entries(entries, folders, asset_url, team)
    for entry in entries:
        asset = find_asset(entry.archive_url, asset_url, folders)
        verify(public_key, entry.signature, asset, f"the {entry.channel} archive's signature")
    return entries


def write_feed(path, entries, signer):
    ET.register_namespace("sparkle", SPARKLE)
    ET.register_namespace("freeside", FREESIDE)
    root = ET.Element("rss", {"version": "2.0"})
    channel = ET.SubElement(root, "channel")
    ET.SubElement(channel, "title").text = "Freeside"
    for entry in sorted(entries, key=lambda entry: CHANNELS.index(entry.channel)):
        channel.append(entry.element())
    path.write_bytes(ET.tostring(root, encoding="utf-8", xml_declaration=True) + b"\n")
    signer.sign_feed(path)


def read_release(build):
    release = json.loads((build / "release.json").read_text())
    info = plistlib.loads((build / "Freeside.app/Contents/Info.plist").read_bytes())
    for key, value in {
        "CFBundleIdentifier": BUNDLE_ID,
        "CFBundleVersion": str(release["sequence"]),
        "CFBundleShortVersionString": release["version"],
        "FreesideEnvironment": "prod",
        "FreesideReleaseTeam": release["team"],
        "FreesideReleaseChannel": release["channel"],
        "FreesideBuildCommit": release["commit"],
        "FreesideDaemonBuild": release["daemon_build"],
        "FreesideDaemonDigest": release["daemon_digest"],
        "FreesideLauncherBuild": release["launcher_build"],
        "SUFeedURL": release["feed_url"],
        "SUPublicEDKey": release["public_key"],
        "SURequireSignedFeed": True,
        "SUVerifyUpdateBeforeExtraction": True,
        "SUSignedFeedFailureExpirationInterval": 0,
        "SUEnableAutomaticChecks": False,
    }.items():
        require(info.get(key) == value, f"the built app's {key} doesn't match release.json")
    return release


def check_launcher(launcher, release, work):
    requirement = developer_id(LAUNCHER_ID, release["team"])
    run("codesign", "--verify", "--strict", f"-R={requirement}", launcher,
        why="the host launcher isn't signed by the publisher")
    sealed = work / "launcher-info.plist"
    run("segedit", launcher, "-extract", "__TEXT", "__info_plist", sealed, why="the host launcher has no sealed metadata")
    info = plistlib.loads(sealed.read_bytes())
    for key, value in {
        "CFBundleIdentifier": LAUNCHER_ID,
        "CFBundleVersion": str(release["sequence"]),
        "CFBundleShortVersionString": release["version"],
        "FreesideLauncherBuild": release["launcher_build"],
        "FreesideBuildCommit": release["commit"],
    }.items():
        require(info.get(key) == value, f"the host launcher's {key} doesn't match release.json")


def notarize(path, profile):
    result = json.loads(subprocess.run(
        ["xcrun", "notarytool", "submit", str(path), "--keychain-profile", profile, "--wait", "--output-format", "json"],
        capture_output=True, text=True, check=False).stdout or "{}")
    require(result.get("status") == "Accepted",
            f"Apple did not notarize {path.name}: {result.get('status', 'no answer')} (submission {result.get('id', 'none')})")


def staple(path):
    run("xcrun", "stapler", "staple", path, why=f"could not staple {path.name}")
    run("xcrun", "stapler", "validate", path, why=f"{path.name} has no valid ticket")


def check_app(app, team):
    requirement = developer_id(BUNDLE_ID, team)
    run("codesign", "--verify", "--deep", "--strict", f"-R={requirement} and notarized", app,
        why="the app isn't a notarized app signed by the publisher")
    run("xcrun", "stapler", "validate", app, why="the app has no valid ticket")
    run("spctl", "--assess", "--type", "execute", app, why="Gatekeeper rejects the app")


def seal_app(build, release, profile, work):
    app = work / "Freeside.app"
    run("ditto", build / "Freeside.app", app, why="could not copy the app")
    submission = work / "Freeside-notarize.zip"
    run("ditto", "-c", "-k", "--norsrc", "--noextattr", "--keepParent", app, submission, why="could not archive the app")
    notarize(submission, profile)
    staple(app)
    archive = work / f"Freeside-{release['version']}-{release['sequence']}.zip"
    run("ditto", "-c", "-k", "--norsrc", "--noextattr", "--keepParent", app, archive, why="could not archive the app")
    unpacked = work / "unpacked"
    run("ditto", "-x", "-k", archive, unpacked, why="could not unpack the archive")
    require(os.listdir(unpacked) == ["Freeside.app"], "the archive holds more than Freeside.app")
    check_app(unpacked / "Freeside.app", release["team"])
    return archive


def seal_host_package(build, release, identity, profile, work):
    root = work / "host-root"
    root.mkdir()
    shutil.copy2(build / "freesided", root / "freesided")
    (root / "freesided").chmod(0o755)
    check_launcher(root / "freesided", release, work)
    package = work / f"freeside-host-launcher-{release['version']}-{release['sequence']}.pkg"
    run("pkgbuild", "--root", root, "--identifier", LAUNCHER_ID, "--version", str(release["sequence"]),
        "--install-location", LAUNCHER_LOCATION, "--sign", identity, "--timestamp", package,
        why="could not build the host package")
    notarize(package, profile)
    staple(package)
    check_host_package(package, release, sha256(build / "freesided"), work)
    return package


def check_host_package(package, release, launcher_digest, work):
    signature = run("pkgutil", "--check-signature", package, why="the host package's signature is invalid")
    require(re.search(rf"Developer ID Installer: .*\({re.escape(release['team'])}\)", signature),
            "the host package isn't signed by the publisher's Developer ID Installer certificate")
    run("spctl", "--assess", "--type", "install", package, why="Gatekeeper rejects the host package")
    expanded = work / "host-expanded"
    run("pkgutil", "--expand-full", package, expanded, why="could not expand the host package")
    require(sorted(os.listdir(expanded)) == ["Bom", "PackageInfo", "Payload"], "the host package holds more than its payload")
    info = ET.parse(expanded / "PackageInfo").getroot()
    require(info.find("scripts") is None, "the host package runs scripts")
    require(info.get("identifier") == LAUNCHER_ID and info.get("version") == str(release["sequence"]),
            "the host package names another release")
    require(os.listdir(expanded / "Payload") == ["freesided"], "the host package holds more than the launcher")
    launcher = expanded / "Payload/freesided"
    require(stat.S_ISREG(launcher.lstat().st_mode) and sha256(launcher) == launcher_digest,
            "the packaged launcher isn't the one that was built")
    check_launcher(launcher, release, work)


def stage(source, folder):
    with tempfile.NamedTemporaryFile(dir=folder, prefix=".", delete=False) as staged:
        with open(source, "rb") as content:
            shutil.copyfileobj(content, staged)
        staged.flush()
        os.fsync(staged.fileno())
    os.chmod(staged.name, 0o644)
    return staged.name


def add_asset(source, assets):
    target = assets / source.name
    if target.exists() or target.is_symlink():
        require(target.is_file() and not target.is_symlink() and sha256(target) == sha256(source),
                f"{target} already exists with other content; a published asset never changes")
        return
    os.rename(stage(source, assets), target)


def seal(options):
    build, site, assets, feed = options.build, options.site, options.site / "assets", options.site / "appcast.xml"
    release = read_release(build)
    feed_key = options.feed_public_key or release["public_key"]
    signer = Signer(options.sign_update, options.sparkle_account, feed_key)
    entries = []
    require(feed.exists() or options.first_release, f"{feed} is missing; fetch the published feed, or pass --first-release")
    if feed.exists():
        entries = read_feed(feed, options.previous_feed_public_key or feed_key)
        check_entries(entries, [assets], options.asset_url, release["team"])
        newest = max(entry.sequence for entry in entries)
        require(release["sequence"] > newest, f"sequence {release['sequence']} isn't above {newest}, the newest in the feed")
    entries = [entry for entry in entries if entry.channel != release["channel"]]
    assets.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="freeside-release-") as scratch:
        work = Path(scratch)
        archive = seal_app(build, release, options.notary_profile, work)
        package = seal_host_package(build, release, options.installer_identity, options.notary_profile, work)
        entry = Entry(
            release["channel"], release["version"], release["minimum_system"],
            options.asset_url + archive.name, str(archive.stat().st_size), "", {
                "bundleIdentifier": release["bundle_identifier"],
                "team": release["team"],
                "architecture": "arm64",
                "sequence": str(release["sequence"]),
                "commit": release["commit"],
                "daemonBuild": release["daemon_build"],
                "launcherBuild": release["launcher_build"],
                "daemonDigest": release["daemon_digest"],
                "archiveSHA256": sha256(archive),
                "hostPackageURL": options.asset_url + package.name,
                "hostPackageLength": str(package.stat().st_size),
                "hostPackageSHA256": sha256(package),
            })
        entry.check_shape()
        entries.append(entry)
        folders = [work, assets]
        for each in entries:
            each.signature = signer.sign_archive(find_asset(each.archive_url, options.asset_url, folders))
        next_feed = work / "appcast.xml"
        write_feed(next_feed, entries, signer)
        validate_feed(next_feed, folders, options.asset_url, feed_key, release["team"])
        for source in (archive, package):
            add_asset(source, assets)
        os.replace(stage(next_feed, site), feed)
    print(f"Sealed {release['channel']} {release['version']} (sequence {release['sequence']}). Nothing was published.")
    print(f"Upload first: {assets / archive.name} and {assets / package.name}")
    print(f"Then, once both download from {options.asset_url}: {feed}")


def validate(options):
    feed = options.site / "appcast.xml"
    for entry in validate_feed(feed, [options.site / "assets"], options.asset_url, options.public_key, options.team):
        print(f"{entry.channel}: {entry.version} sequence {entry.sequence} commit {entry.fields['commit']}")


def shape(pattern, what):
    def check(value):
        if not re.fullmatch(pattern, value):
            raise argparse.ArgumentTypeError(f"not {what}: {value}")
        return value
    return check


def parse_arguments(arguments):
    parser = argparse.ArgumentParser(description="Seal a Freeside release and its update feed.")
    commands = parser.add_subparsers(dest="command", required=True)
    asset_url = shape(r"https://[A-Za-z0-9.-]+/([A-Za-z0-9._~-]+/)*", "an https URL that ends in a slash")
    public_key = shape(r"[A-Za-z0-9+/]{43}=", "a base64 Ed25519 public key")
    sealing = commands.add_parser("seal")
    sealing.add_argument("--build", type=Path, required=True)
    sealing.add_argument("--installer-identity", type=shape(r"[0-9A-Fa-f]{40}", "a certificate fingerprint"), required=True)
    sealing.add_argument("--notary-profile", required=True)
    sealing.add_argument("--sign-update", type=Path, required=True)
    sealing.add_argument("--sparkle-account")
    sealing.add_argument("--feed-public-key", type=public_key)
    sealing.add_argument("--previous-feed-public-key", type=public_key)
    sealing.add_argument("--first-release", action="store_true")
    sealing.set_defaults(action=seal)
    validating = commands.add_parser("validate")
    validating.add_argument("--public-key", type=public_key, required=True)
    validating.add_argument("--team", type=shape(r"[A-Z0-9]{10}", "a Team ID"), required=True)
    validating.set_defaults(action=validate)
    for command in (sealing, validating):
        command.add_argument("--site", type=Path, required=True)
        command.add_argument("--asset-url", type=asset_url, required=True)
    return parser.parse_args(arguments)


def main(arguments):
    options = parse_arguments(arguments)
    try:
        options.action(options)
    except (Refused, OSError, KeyError, ValueError, ET.ParseError, plistlib.InvalidFileException) as error:
        print(f"mac-release: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
