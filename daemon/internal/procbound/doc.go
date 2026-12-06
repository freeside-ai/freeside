// Package procbound binds a subprocess's lifetime so that neither
// cancellation nor a descendant it leaves behind can block the daemon
// indefinitely.
//
// os/exec builds a pipe whenever Stdout or Stderr is a writer that is not
// an *os.File, and Wait then blocks on the copier draining that pipe
// rather than on the process. A descendant that inherited the write end
// keeps Wait blocked long after the process itself is gone: git forking
// git-remote-https, the container CLI's helper, a background job a recipe
// step started. The daemon's own subprocess sites are unattended and
// supervised, so an unbounded Wait becomes a hung teardown, not a stuck
// terminal a human can notice.
//
// Binding sets three things together because none of them suffices alone:
//
//   - WaitDelay bounds the wait for those copiers, so Wait returns rather
//     than hanging;
//   - Setpgid puts the child in its own process group, so the descendants
//     that inherited the pipe are addressable as one;
//   - Cancel SIGKILLs that whole group, so cancellation reaches the
//     descendant holding the pipe and not only the direct child.
//
// WaitDelay unblocks the parent but reaps nothing, so Reap kills the group
// once the process is done and a background descendant does not outlive
// the call on the host.
//
// This is the pattern internal/verify/procroom.go established under a
// refute-first pass; the helper exists because five more call sites need
// it. Unix only, as the daemon already is.
//
// TailBuffer bounds what such a child writes to its captured output. It
// lives here because every caller that needs it is bounding a child
// process: the bound and the lifetime are the two halves of not letting a
// subprocess exhaust the daemon.
//
// Bind runs before the command starts, on a command built with
// exec.CommandContext, since Start rejects a Cancel function on a Cmd built
// without a context. Reap acts only on a command Bind put in its own group:
// without Setpgid the child sits in the daemon's group, and the negated pid
// would name a group the daemon never created. Callers that drive a process
// through StdoutPipe and Start/Wait call Bind and Reap around their own
// sequence instead of Run. ErrQuiescenceUnproven never releases task WIP.
//
// KillGroup treats ESRCH from killing the process group as
// os.ErrProcessDone, and inspects EPERM through groupOnlyZombies. On
// darwin, signaling a zombie-only process group returns EPERM, so
// groupOnlyZombies checks the group's member states before KillGroup maps
// EPERM to os.ErrProcessDone. Off darwin, groupOnlyZombies never reports a
// group done: Linux keeps a zombie in its process group and the group kill
// succeeds, so EPERM from KillGroup there means a member the daemon cannot
// signal, never a zombie-only group, and stays an error.
package procbound
