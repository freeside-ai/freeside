#!/usr/bin/env bash
# perf-bench.sh: standalone, noise-gated Go benchmark runner for Freeside.
#
# Subcommands:
#   capture --checkout DIR --out DIR --bench REGEX [--count N] [--benchtime D]
#           [--no-warm] [--cpuprofile] [--pgo FILE] PKG...
#     Run selected benchmark packages (paths relative to daemon/) through
#     CHECKOUT/scripts/check.sh daemon test -- with -run '^$', -bench REGEX,
#     -benchmem, -p 1, and -count N (default: 10). Writes raw stdout to
#     OUT/bench.txt and writes OUT/fingerprint.json last (sampling 1m host load
#     into load_1m once benchmark output begins, every 5s while running, and
#     after each timed pass, excluding slot-wait time). Unless --no-warm is set,
#     runs one untimed warm-up pass (-run '^$' -bench '^$' -p 1) first, outside
#     the load samples.
#
#   interleave --base DIR --head DIR --out DIR --bench REGEX [--rounds N]
#              [--benchtime D] [--no-warm] [--pgo-base FILE] [--pgo-head FILE]
#              PKG...
#     Alternate base and head checkouts round by round (-count 1 per side per
#     round; odd rounds run base then head, even rounds run head then base;
#     default: 10 rounds). Writes OUT/base/ and OUT/head/ capture directories.
#     --base and --head may name the same directory.
#
#   calibrate --checkout DIR --out DIR --bench REGEX [--rounds N]
#             [--benchtime D] [--no-warm] [--json] [--max-rows N]
#             [--max-load L] [--allow-load] PKG...
#     Run one checkout as both interleaved sides (OUT/a and OUT/b), then run
#     compare on them to measure the host's A/A noise floor.
#
#   compare BASE HEAD [--json] [--max-rows N] [--max-load L]
#           [--allow-mismatch] [--allow-load]
#     Compare two capture directories with BENCHSTAT. Refuses (exit 3) when
#     either side lacks fingerprint.json or bench.txt, when must-match
#     fingerprint fields differ (unless --allow-mismatch), or when either
#     side's max 1m load exceeds --max-load (default: that side's ncpu, unless
#     --allow-load). Overrides convert refusals into warnings. Prints an
#     aligned table or a perf-bench/v1 JSON document capped at --max-rows rows
#     (default: 40).
#
#   merge-profiles --out FILE PROFILE...
#     Merge CPU profiles with `go tool pprof -proto` and write the result to
#     FILE. Refuses an existing FILE.
#
# Output safety:
#   --out is refused (exit 2) if it already exists and is non-empty, or if it
#   lies inside a checkout being measured. Files are never overwritten or
#   deleted, and git worktrees are never created, switched, or removed.
#
# BENCHSTAT pin and override:
#   Defaults to:
#     BENCHSTAT='go run golang.org/x/perf/cmd/benchstat@v0.0.0-20261209194708-331cfee220ce'
#   Override BENCHSTAT in the environment to use an installed binary or stub.
#   Network access to the Go module proxy is needed only for the first `go run`
#   fetch unless BENCHSTAT names an installed binary.
#
# Profile capture sandbox adjustment:
#   capture --cpuprofile accepts exactly one package and runs scripts/check.sh
#   with DAEMON_TEST_SANDBOX=0 so `go test` can write cpu.pprof and the kept
#   <pkg>.test binary into --out. On macOS, scripts/daemon-test.sb denies file
#   writes under /Users, /Volumes, /Applications, and the real HOME except the
#   Go caches and the slot's scratch directories (which are removed on exit),
#   so profile artifacts cannot land in a caller output directory under the
#   sandbox. Only benchmarks run (-run '^$'); be aware that a future benchmark
#   writing outside b.TempDir() would not be sandboxed during --cpuprofile.
#
# Exit codes:
#   0  Success
#   1  Benchmark run, external tool, or output parse failed
#   2  Usage or output-path guard error
#   3  Compare refused (missing sidecar, fingerprint mismatch, or high load)
set -euo pipefail
exec python3 -I "$(dirname "$0")/perf-bench.py" "$@"
