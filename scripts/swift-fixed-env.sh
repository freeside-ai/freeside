#!/usr/bin/env bash
# Runs a command with a fixed environment: PATH, HOME, DEVELOPER_DIR, and
# LANG, and nothing else. SwiftPM keys its manifest and plugin caches on the
# whole environment, and each CI job's differs, so app-ci.yml's
# swift-build-cache job and convergence-ci.yml's build run swift through
# this script for the manifests the cached build carries to match.
set -euo pipefail

exec env -i PATH=/usr/bin:/bin:/usr/sbin:/sbin "HOME=${HOME:?}" \
  "DEVELOPER_DIR=${DEVELOPER_DIR:?}" LANG=en_US.UTF-8 "$@"

