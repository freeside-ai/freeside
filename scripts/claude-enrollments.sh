#!/usr/bin/env bash
# claude-enrollments.sh — find the Claude enrollments a root still needs.
#
# Sourced, not executed, by exit-root.sh and prod-onboard.sh. Defines:
#
#   missing_claude_enrollments <freesided> <db> <state-dir> <settings.json> \
#     <agent-cli> <agent-cli-sha256> <log> [<approved-recipe>...]
#
# It reads the writer, the second writer, and a Claude reviewer on its own
# identity from the settings, and asks `freesided auth host-tokens` whether
# the host token store holds a matching token for each. For each one that
# doesn't, it prints one line of three tab-separated fields: the identity, the
# token's state, and the `freesided auth add` command that enrolls it.
#
# `auth host-tokens` lists only enrollments that have a token, so a missing
# one is no entry at all, and it exits nonzero whenever any entry doesn't
# match, so its output is read whatever its exit code is. A database that
# doesn't exist yet holds no enrollment. When the command prints no listing,
# the function returns 1 and its error is in <log>.
#
# The command names no token: `auth add` prompts for it. The settings hold no
# account or entry name for a Claude reviewer on its own identity, so its
# command has placeholders for them. The recipes are the ones the store's
# evidence is held under, which `auth add` needs to open it. The route is the
# one `auth prepare` adopts (agentbaseline.DefaultClaudeRoute).
#
# Bash 3.2 compatible (macOS /bin/bash). Needs jq.

missing_claude_enrollments() {
  local freesided=$1 db=$2 state_dir=$3 settings=$4 cli=$5 cli_sha256=$6 log=$7
  local listing='{"tokens":[]}'
  shift 7
  if [[ -f "$db" ]]; then
    listing=$("$freesided" auth host-tokens -db "$db" -state-dir "$state_dir" 2>"$log") || true
    jq -e '.tokens | type == "array"' <<<"$listing" >/dev/null 2>&1 || return 1
  fi
  # shellcheck disable=SC2016 # jq's variables, not the shell's
  jq -r --argjson listing "$listing" --arg freesided "$freesided" --arg db "$db" --arg state_dir "$state_dir" \
    --arg cli "$cli" --arg cli_sha256 "$cli_sha256" '
    def claude_logins: .agent_tree
      | {id: .auth_identity, owner: .cost_owner, account: .claude_account, entry: .auth_volume},
        (.second_writer // empty | {id: .auth_identity, owner: .cost_owner, account: .claude_account, entry: .auth_volume}),
        (select(.review_harness == "claude_code" and .review_auth_identity != .auth_identity)
          | {id: .review_auth_identity, owner: .review_cost_owner, account: "<review account>", entry: "<host entry name>"});
    claude_logins as $login
    | ([$listing.tokens[] | select(.enrollment_id == $login.id + "/claude_code") | .state] | first // "not enrolled") as $state
    | select($state != "matching")
    | [$freesided, "auth", "add", "-client", "claude_code", "-db", $db, "-state-dir", $state_dir,
        "-auth-identity", $login.id, "-route", "anthropic_claude_subscription", "-cost-owner", $login.owner,
        "-account", $login.account, "-auth-volume", $login.entry, "-agent-cli", $cli, "-agent-cli-sha256", $cli_sha256]
      + [$ARGS.positional[] | "-approved-recipe", .]
    | "\($login.id)\t\($state)\t\(@sh)"' "$settings" --args "$@"
}
