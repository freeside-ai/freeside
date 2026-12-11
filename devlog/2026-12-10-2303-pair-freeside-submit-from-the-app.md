# Pair `freeside-submit` From the Mac App's Pair a Device Window

The Pair a Device window now has a scope picker (**Full operator**, the
default, and **Submit only**). **Submit only** mints its code with the
bundled `freesided pairing-code -scope submit_only`, shows the command to
run on another machine, and offers **Pair This Mac**, which pairs
`freeside-submit` on the daemon host with no terminal. Work unit: #4640.
The change is Tier B: the app is outside the Tier A path list, and Signet
fixes the scope when it mints the code
(`devlog/2026-11-16-1732-pairing-code-via-bundled-cli.md` kept the bundled
CLI Tier B for the same reason). **Pair This Mac** handles a pairing code
and a bearer token, so it got the refute-first pass below.

## Decisions

- **Write the keychain item through `/usr/bin/security -i`, over
  `SecItemAdd`.** `freeside_submit.py` reads the token with
  `security find-generic-password`. An item `SecItemAdd` creates trusts
  `Freeside.app`, so the script's read would prompt, or fail over SSH, and
  the app's `keychain-access-groups` entitlement can route `SecItemAdd` to
  the data-protection keychain, which `security` can't see. Writing the add
  command on `security -i`'s stdin, as the script does, keeps one item shape
  for both writers and keeps the token out of argv and the environment.
- **Redeem the code in Swift, over running `freeside_submit.py pair`.** The
  app bundles no Python and no copy of the script, and its generated client
  already calls `POST /pairing`. The grant checks mirror the script's:
  `granted_scope` must be `submit_only`, and the token and device id must
  match its patterns, or nothing is stored.
- **Mint a separate code for Pair This Mac, over redeeming the code on
  screen.** The code on screen stays usable on another machine, and the code
  Pair This Mac redeems is never shown, copied, or logged.
- **Carry the scope in `PairDeviceModel.State.minted`, over adding it to
  `MintedPairingCode`.** The CLI's output names no scope and its parser stays
  exact, so the model records the scope it asked for. A scope change starts a
  new mint generation, so a late code for the old scope is dropped rather
  than shown under the new label.
- **Leave the previous device enrolled.** `-U` replaces the keychain item,
  so a second pairing orphans the earlier device on the daemon. The result
  names that device for revocation in Settings → Devices; revoking it from
  the app is a non-goal of #4640.
- **Name the config path in the result.** A GUI app usually has no
  `XDG_CONFIG_HOME`, so it writes `~/.config/freeside-submit`. A shell that
  sets `XDG_CONFIG_HOME` elsewhere would run a script that can't find that
  config; naming the path makes the mismatch visible.

## Refute-First Findings

One fresh-context reviewer tried to prove the change wrong. These claims
were checked:

- **Disproved: the code or token reaches argv, the environment, logs, error
  text, or the screen.** The token goes only on `security -i`'s stdin
  (writer tests assert argv never holds it), stderr is read only for the
  locked-keychain text, the read-back output is compared in memory, every
  failure carries fixed text (model tests assert a failure never holds the
  token), and the code Pair This Mac redeems is never shown.
- **Disproved: a grant that isn't `submit_only`, or a malformed token or
  device id, is stored.** `SubmitClientGrant.accept` refuses each before the
  writer runs; model tests cover an `operator` grant and a malformed token.
- **Disproved: a late `operator` code shows under Submit only.** The scope
  travels with the mint, and the mint generation drops a late answer.
- **Disproved: the app writes a config the script can't read.** A real run
  on a Mac against a dev daemon wrote the item and config, and the script
  read both and passed its authenticated `/sync/revision` read.
- **Confirmed and fixed: a scope change during Pair This Mac dropped its
  outcome and allowed a second pairing.** Switching scope reset the pairing
  state, which re-enabled the button; two overlapping pairings could leave
  one device's token in the keychain and the other's id in the config. The
  pairing state now survives scope changes and window close, and the picker
  is disabled while pairing.
- **Confirmed and fixed: the host name lookup could block the main actor.**
  `ProcessInfo.hostName` can do a slow name lookup; the display name now
  uses `gethostname(3)`, as the script's `socket.gethostname()` does.
- **Confirmed and fixed: a 201 the client couldn't decode said "Couldn't
  reach the daemon."** An answer that arrived but couldn't be read now says
  to revoke any new device.
- **Allowed: the keychain item is replaced before the config is written.**
  A read-back or config failure leaves the new token beside an older config.
  The script does the same, and the failure says to revoke and pair again.
- **Allowed: `XDG_CONFIG_HOME` comes from the app's environment.** The
  contract fixes this, and the result names the path written.

## Revisit When

- `freeside_submit.py`'s storage changes (`KEYCHAIN_SERVICE`,
  `KEYCHAIN_ACCOUNT`, `config_dir`, `store_token`, `load_config`, or the
  token or device-id patterns), for example under #4642.
- `freesided pairing-code` gains output that names the scope.
