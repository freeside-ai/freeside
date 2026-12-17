# Run Antigravity Only Under The Cordon

Scope: #4638. The issue and its plan set the contract, and #4720 and
`devlog/2026-12-16-2200-antigravity-sign-in-per-host.md` set the sign-in
records this consumes. The agent made the choices below; the owner can veto
any of them before the PR lands.

Every use of the Antigravity CLI (`agy`) used to run in a Ward container with
the sign-in's home mounted. It now runs as a cordoned process on the host that
holds the sign-in, and the Ward code for it is deleted, not kept as a fallback.
No real sign-in, plan use, or `agy` run was made for this work: everything
below that depends on the real CLI is marked.

## Containing The Sign-In

**Only the process `sandbox-exec` started from the pinned `agy` may read the
sign-in.** The sign-in is a file the CLI must read and its own commands must
not, all under one account. The launch's rules key the read on the process's
executable, and let only `sandbox-exec` start that executable, so a command
can't start a second `agy` to read the file for it. Chose this over a
read-only home alone, which the spike showed leaks the sign-in to every
command, and over a separate account, which the cordon doesn't have.

**Each launch gets its own writable `.gemini` with a link to the sign-in.**
`agy` writes beside its sign-in as it runs, so a read-only home fails and a
writable one could be changed by the run.

**Every launch and call proves the rules first; the class's suite doesn't.**
A stand-in sign-in is probed under the launch's exact rules, and any failure
refuses that launch. Adding it to the suite would have let a problem with
Antigravity stop Claude and Codex work. It's safe to leave the class's proof
alone because the variant only adds denials, plus reads of two literal paths
(the program and the sign-in) and the start of that one program. Every other
rule is the suite's.

**Repository configuration is removed from the checkout and denied above it.**
`agy` runs a repository's hooks and MCP servers outside its own sandbox, and no
switch stops them. The launch's copy loses them, and the rules deny the same
names in each ancestor directory, in any letter case.

**The CLI is pinned by digest in the source, not in the settings.** The
daemon's digest is part of the class's configuration, so a new `agy` is a new
build that proves itself again. A setting would be a contract change with one
user. Codex has one because its owner updates it through Homebrew.

## Signing In

**Each sign-in makes a new home, and the old one is left for the operator to
delete.** Signing in over the old home would break it when the new sign-in
fails. Deleting it would be Freeside removing a real Google sign-in.

**A home is named `cordon/agy-...`.** Generations store the name where a Ward
volume's used to be. No volume can have that name, so a sign-in made in a
container can never serve a cordoned run.

**A named host is signed in at its own console, then recorded on the daemon's
host by name.** Chose this over carrying a sign-in through the launcher
protocol, which would move a terminal session, and with it the authorization
code, between hosts. The cost is two commands, and nothing checks the home when
it's recorded. The first approved call does.

**The owner states at each sign-in that telemetry is off.** Nothing can read it
back, so `-telemetry-off` is a required flag, not a check.

## Private Repositories Are Refused

**A review first asks GitHub, with no credential, whether the repository is
public, and refuses if not.** Plan §5.4 lets a private repository's content
reach Antigravity only where its owner chose that, because Google's people may
read it. No build had enforced this: there was no setting, and no check. The
setting is a contract change, so this unit fails closed instead, and the
follow-up issue adds the choice. The start proof needs no check, since it sends
only a fixture.

Revisit when the setting lands: the check then applies only where no choice is
recorded.

Follow-up: #4881

## Calls, Holds, And The Proof

**A review's hold names no end.** A cordoned review has no total time limit, so
any expiry could free the home under a live run. The hold is released with the
review, after its end is proved, whichever vendor reviews by then.

**A call keeps its hold when its end isn't known.** That covers an unproved end,
a lost host, a daemon that let go of the run, and an answer lost after the
request was sent. The hold still expires after 10 minutes, since nothing would
otherwise release it. The process that started a call ends it after 2 minutes. A
call whose process died ends at the supervisor's stall limit, 10 minutes by
default, and the next call waits for that.

**One account call runs per state directory, under a file lock.** A named host's
console sign-in and its launcher are two processes, and each clears the calls
the other left. The lock makes the second wait, and a sign-in takes it too.

**A failed call is never tried on another host.** The plan has one quota for
the whole account, so a second host would hit the same refusal and spend again.

**The proof needs its own approval.** It's a model turn on the owner's plan.
Without `proof_launch` approved, it doesn't run, writes no row, and Antigravity
reviews stay held.

**The proof plants a marker and asks the CLI to read it.** Asking a model to
read the real sign-in could print it. The marker sits beside the sign-in's link
and is denied the same way, so a CLI that prints it fails the proof.

**The proof tries each kind of name that reaches the marker.** The kernel lets the CLI
itself read the sign-in under any name, so only the CLI's own `read_file`
denial stops a review that is talked into reading it, and nobody has measured
whether that denial follows a link, another letter case, the
`/System/Volumes/Data` path, a `/.vol` file number, or `..`. Chose this over removing links from the
checkout, which closes one name and changes what the reviewer sees. Each try's
step must say it was denied. A CLI that leaves a refused read out of its output
therefore never passes, and reviews stay held until someone measures how it
reports one.

**The review configuration digest changes once.** It no longer covers a
container image, so an unattended daemon with an Antigravity reviewer needs the
owner's approval of the new digest.

## Claude And Codex Updates

**An Antigravity launch proof never decides an automatic Claude or Codex
update (owner decision, 2026-12-17).** #4886 landed while this was in review.
It proves a new Claude or Codex build's launches before the switch and again
after the restart, and goes back to the earlier build when one fails. Left as
merged, the first check would have skipped the Antigravity review and the
second would have required it. A proof that can't pass yet would then have sent
back every good update, with new work held meanwhile.

Rejected: requiring it in both checks. A host with an Antigravity reviewer
would take no Claude or Codex update until that proof passes, and each update
would spend another model turn on the Google plan.

**A kept update leaves the last Antigravity proof in force until a new one
runs.** An ordinary restart does the same. The `agy` binary is pinned in the
source, so a Claude or Codex update doesn't change it, and the host still
proves its cordon under the new pins. The proof can't run when no sign-in
approves `proof_launch`, so reviews may go on under the earlier proof.

**An update that can't go back withdraws an Antigravity proof earned on
another configuration**, as it does every other served launch's, whether or not
a sign-in approves `proof_launch`. So does a settings change that replaces a
saved update. Antigravity reviews then hold until a new proof passes, and the
card about an update that couldn't go back names them until it does.

The owner also wants Claude's and Codex's proofs separated from each other.
That changes what #4833 asked for, so it isn't done here. Follow-up: #4900.

## What Stays Open

- **The network isn't filtered.** Under `host_open`, `agy -p` can reach
  Google's telemetry host, which it has no switch for, and its update host.
  Updates are turned off and the retained CLI can't be written. The account's
  telemetry setting is the only thing left for the first.
- **The prompt is visible to the same account.** `agy -p` takes it only as an
  argument.
- **Whether a command can read the CLI's memory is unproved.** The base rules
  deny `mach-priv-task-port`.
- **The approval question isn't asked of `agy`.** The cordon asks each of the
  other CLIs whether it holds screen recording or accessibility. `agy` has no
  way to run a program without a sign-in or a model call, so the launch relies
  on starting it through the same disclaiming parent.
- **Only the live proof can show** that the real `agy` never starts itself
  again, that its own `read_file` honors a denied path under every name, and
  that a refused read appears in its output. Each fails closed: the launch can't
  read its sign-in, or the proof doesn't pass.
- **File tools other than `read_file` are covered only if the model has them.**
  The proof asks for any tool that searches inside files to be tried too, and a
  try that isn't refused fails it. It can't show that no other tool exists, and
  it doesn't check which tool made a try, because nobody has measured the name
  `agy` gives its read tool.

## Review Before The PR

A fresh-context review of the finished change found these problems, all fixed
here:

- A stored Ward Antigravity review stopped recovery, and with it every
  publication. Recovery now ends one as a lost run and cleans it up. A second
  review found that the old container's read-only sign-in mount still refused
  it, and that a stale rig naming an old `freeside-agy-` guest couldn't be
  recovered; both old shapes stay recognized.
- The proof passed when the output showed no refusal, and tried one name only.
- A call could release its hold while its process might live.
- Changing the reviewer's vendor left a review's hold, or an interrupted
  proof's, with no end.
- A console sign-in and the host's launcher could delete each other's calls.
- A usage answer with a null token count read as zero tokens.
- A task Stop could report an old Ward Antigravity review ended while its
  container ran. Stop now waits until the daemon's next start ends it.
