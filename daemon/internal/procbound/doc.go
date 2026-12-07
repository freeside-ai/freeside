// Package procbound bounds a Unix subprocess's lifetime and captured output so
// neither cancellation nor a lingering descendant can hang or exhaust the
// daemon.
//
// os/exec creates a pipe whenever Stdout or Stderr is not an *os.File, and
// Wait blocks on the copier draining that pipe rather than on the child
// process. A descendant that inherits the write end (such as git forking
// git-remote-https, a container CLI helper, or a background job in a recipe
// step) keeps Wait blocked long after the direct child exits. Because daemon
// subprocesses run unattended, an unbounded Wait becomes a hung teardown.
//
// Bind sets three options together because none suffices alone:
//
//   - WaitDelay bounds the copier wait so Wait returns instead of hanging.
//   - Setpgid places the child in its own process group so descendants holding
//     the pipe can be addressed together.
//   - Cancel sends SIGKILL to the whole group so cancellation reaches those
//     descendants, not only the direct child.
//
// WaitDelay unblocks the parent without killing descendants, so Reap kills the
// process group once the command finishes. Call Bind before Start on a Cmd
// built with exec.CommandContext, because Start rejects a Cancel function on a
// Cmd without a context. Reap acts only when Bind set Setpgid; without it, the
// child stays in the daemon's own process group and -pid would target a group
// the daemon did not create. Callers using StdoutPipe with Start and Wait wrap
// their sequence with Bind and Reap instead of Run. TailBuffer caps captured
// output alongside these lifetime bounds. internal/verify/procroom.go applies
// Bind's three settings itself rather than through Bind.
//
// ConfirmExit returns ErrQuiescenceUnproven when it cannot prove the owned
// process group is gone; callers never release task WIP on it.
//
// KillGroup maps ESRCH to os.ErrProcessDone and checks EPERM through
// groupOnlyZombies. On darwin, signaling a zombie-only process group returns
// EPERM, so groupOnlyZombies checks member states before KillGroup maps EPERM
// to os.ErrProcessDone. Off darwin, groupOnlyZombies always returns false: on
// Linux, zombies stay in their process group and the group kill succeeds, so
// EPERM means a member the daemon cannot signal and stays an error.
package procbound
