// Package availability reports whether Freeside kept working without human
// repair over one UTC window [end - period, end): the submissions it took,
// the time it could not admit unattended work, how each infrastructure
// incident ended, and the avoidable operator repairs per 100 submissions.
//
// It is pure: the operator command reads retained records through the store
// and hands them here, and nothing in this package reaches the store. The
// report is advisory (Tier C) and grants nothing.
//
// The method, in the order Compute applies it:
//
//   - A submission is a task counted once by its creation time, whether or
//     not it ever ran. A task without a task_submission_commands row is still
//     counted and shown as unrecorded.
//   - The report sees records as of the earlier of the window end and the
//     read: an item created later is left out, and one concluded later is
//     still open.
//   - Blocking system_health items are global admission stops. Items in the
//     same scope and cause that overlap or touch, that name each other as
//     successor, or that only one start's checks separate form one incident,
//     so repeated checks, replacement cards, and a card raised again by each
//     start count once. A blocking item that current policy may supersede,
//     such as a waived backup check, is reported apart as conditional
//     blocking time and is no incident.
//   - Operator stops, execution pauses, disabled execution, update drains,
//     start-up checks, and the deliberate driverless states are exclusions. A
//     pause lasts until an operator ends it, past the daemon's release of the
//     App authority. Execution counts as disabled from the start that finds
//     it off, not from the settings write, because the daemon keeps admitting
//     work until then. A start whose checks never finished is not excluded
//     and is reported apart: its card is still open, closed as another start
//     began its own, or had an execution-configuration item raised inside it,
//     which is how a start without a driver appears. Unavailable time is the
//     union of infrastructure incidents, clipped to the window, minus the
//     union of exclusions.
//   - Advisory execution-host items are host-scoped incidents. They never add
//     to global unavailable time, and a host's total keeps excluded time.
//     Loss of every eligible host is reported only as seen at the last
//     observation of a current cordoned-launch hold in which every host has a
//     condition that closes every launch; a full or memory-pressed host is
//     busy, not lost. A hold keeps only its latest host detail and a closed
//     one keeps none, so no duration is claimed for the loss and all waiting
//     under a cordoned-launch-cap hold is unknown scope. Such a hold may list
//     only the one host its attempt is bound to, so the loss is that run's,
//     not the fleet's. Waiting under any other hold is not capacity.
//   - Other run holds are reported by reason, less excluded time, and stay
//     out of unavailable time: a hold names one run, so it does not show that
//     every project was refused. A reason may be a fault unless it names a
//     planned state, a usage or machine limit, or the run's own scope or
//     candidate. An external conflict may be a fault, because the engine
//     records lost GitHub App access under the same reason. Work that ended
//     waits for nothing: a caller ends a hold when its task was stopped,
//     abandoned, or completed, because the store keeps the hold open.
//   - A repair is an operator instance-settings write, outside the pause and
//     execution sections, made while a global incident was open. Revisions
//     written at one instant, as a settings import writes them, are one
//     action. A change made while only host trouble was open is unlinked,
//     because a host is repaired on the host. The link is by time, so an
//     unrelated write during a global incident counts too. Project settings
//     are not counted as repairs. Resume Unattended on a global incident's
//     own card, such as a durable stop, is a repair too. One made before the
//     window decides its incident's outcome and is not counted. Other
//     decisions on system-health cards, planned stops and their resumes, and
//     pauses are counted apart and never as repairs. An acknowledgement ends
//     no item and is not counted.
//   - An incident's outcome is automatic recovery only when the daemon
//     cleared it with no linked repair and no start between its start and its
//     end, and a task submitted in the window and never admitted before the
//     end got its first admission afterwards, unattended. Between the
//     incident's start and that admission there must be no start, no other
//     global incident still open, and no recorded operator resume,
//     update-drain lift, instance or project settings write, trust-profile
//     activation, credential generation, or Codex re-enrollment recovery,
//     whoever wrote it. A cleared incident without that evidence is
//     unverified, not recovered. So is every cleared host incident, because
//     no record ties a task's progress to the host that came back. An
//     execution-configuration item closes only when a daemon starts, so its
//     incident reads as restarted. A start that composes no driver writes no
//     start-check item, but no unattended work is admitted until a start that
//     does.
//   - Recovery time by cause is the part inside the window, less excluded
//     time. Each incident carries that figure, host incidents included, and
//     its whole length.
//   - A window reads as uninterrupted only when part of it was outside the
//     exclusions and nothing recorded in it shows that a fault may have
//     stopped unattended admission or publication: no incident, conditional
//     block, capacity wait, hold that may be a fault, advisory finding that
//     impairs unattended admission or an agent credential, start whose checks
//     never finished, or unplaced item. Other advisory findings are listed
//     and do not deny it. It does not show that work advanced; the
//     submissions do.
//
// The records cannot establish when the daemon process was not running,
// who restarted it, when a card was acknowledged, which hosts were eligible
// for work before a hold's last observation or once it cleared, a held
// attempt that started again on the admission it already had, or an execution
// resume that changed no setting. An operator action the report does not read,
// such as a repair made outside Freeside, Run Doctor on a card, or a decision
// on a task's own card (a Retry, say), is invisible to it.
// A production rig lease an older build recorded counts as deliberate even
// when it was stale.
// Report.Coverage names these gaps on every report.
package availability
