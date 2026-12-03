package cordon

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

// heldApprovals are the two approvals of HostFacts.
type heldApprovals struct {
	ScreenRecording bool `json:"screen_recording"`
	Accessibility   bool `json:"accessibility"`
}

func (f HostFacts) approvals() heldApprovals {
	return heldApprovals{ScreenRecording: f.ScreenRecording, Accessibility: f.Accessibility}
}

// approvalsToKeep are the approvals a backend of class keeps from its runs,
// and nil for none. Only the cordoned class keeps any: a desktop run is meant
// to have them, and a Simulator run still isn't started where they are held
// (HostFacts.Refusal).
//
// Keeping them takes two things, and both hold only where macOS charges this
// process to itself, as it does a LaunchAgent's program. The run's program is
// started with disclaimed responsibility, so macOS charges the run to that
// program and not to this one (programArgv). And the rule file keeps the run
// from this program's file (renderRules), because a run could otherwise start
// it and be charged to it again. Where this process is charged to another,
// such as the terminal it was started from, the approvals are that other
// program's and the rules wouldn't name it, so none are kept and every
// cordoned launch is refused as long as one is held. The same goes for a
// program inside an app: macOS may know that by its bundle's identifier and
// not by its path, and nothing has measured what a run could then start.
func approvalsToKeep(class domain.RunnerBackendClass, launcher string, read func() (HostFacts, error), charged func() bool) *heldApprovals {
	if class != domain.BackendCordonedHostProcess || inBundle(launcher) {
		return nil
	}
	facts, err := read()
	if err != nil {
		return nil
	}
	held := facts.approvals()
	if held == (heldApprovals{}) || !charged() {
		return nil
	}
	return &held
}

// inBundle says whether path is inside an app or another bundle.
func inBundle(path string) bool {
	return slices.ContainsFunc(strings.Split(filepath.Dir(path), "/"), func(dir string) bool {
		ext := strings.ToLower(filepath.Ext(dir))
		return strings.EqualFold(dir, "Contents") || slices.Contains([]string{".app", ".appex", ".bundle", ".framework", ".xpc"}, ext)
	})
}

// chargedToItself says whether macOS charges this process to itself.
func chargedToItself() bool { return responsiblePid(os.Getpid()) == os.Getpid() }

// covers says whether a current pass shows that facts' approvals don't reach
// the backend's runs.
//
// Tier A: it lifts the refusal of a cordoned launch where the launching
// program holds an approval. It re-checks, each time, that the approvals are
// the ones the backend was built to keep, that the newest pass declares the
// class, and that the program has the one name the rules deny.
func (b *Backend) covers(facts HostFacts) bool {
	if b.held == nil || facts.approvals() != *b.held {
		return false
	}
	if _, declared := b.declaredGeneration(); !declared {
		return false
	}
	return soleLink(b.launcher) == nil
}

// CheckLauncherProgram names the refusal of a launcher's program a run may
// hold under another name.
const CheckLauncherProgram = "launcher program"

// passRefusal is approvalRefusal for a pass, which is what covers the
// approvals, so it can't wait for a pass to have covered them. It takes the
// approvals the backend was built to keep and no others.
func (b *Backend) passRefusal() error {
	if b.held == nil {
		return b.approvalRefusal(b.class)
	}
	facts, err := b.facts()
	if err != nil {
		return failure(CheckApprovals, "read the approvals the program that starts runs holds: %v", err)
	}
	if facts.approvals() != *b.held {
		return failure(CheckApprovals, "the approvals the program that starts runs holds changed after it started")
	}
	err = soleLink(b.launcher)
	if replaced := b.launcherGone(err); replaced != nil {
		return replaced
	}
	if err != nil {
		return failure(CheckLauncherProgram, "%v", err)
	}
	return nil
}

// launcherGone is ErrBinaryReplaced where err says the launcher's program, the
// one this process runs, is missing, as it is while an install replaces it.
func (b *Backend) launcherGone(err error) error {
	if !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return b.binaryReplaced()
}

// soleLink refuses a program that has a second name. The rules deny a program
// by its path, and a run that had linked it elsewhere before they did, on a
// host that wasn't approved yet or from a run with the desktop setting, would
// have it under a path they don't name.
func soleLink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 {
		return fmt.Errorf("%s is not a file with one name", path)
	}
	return nil
}

// disclaimVerb is the arguments before the program a launch disclaims: the
// daemon's own hidden verb (cmd/freesided/cordon.go).
var disclaimVerb = []string{"cordon", "disclaim"}

// programArgv is a launch's program as its supervisor starts it: under the
// rule file, and charged to itself where the backend keeps approvals from its
// runs. The canary is started plainly; it runs nothing of a run's.
func (b *Backend) programArgv(l layout, program string, args ...string) []string {
	argv := confinedArgv(b.cfg, l, program, args...)
	if b.held == nil {
		return argv
	}
	return slices.Concat([]string{b.daemonPath}, disclaimVerb, argv)
}

// RunDisclaimed is the disclaim verb: it becomes the program args name, and
// returns only when it can't.
func RunDisclaimed(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: freesided cordon disclaim <program> [args]")
		return 2
	}
	_, _ = fmt.Fprintln(stderr, execDisclaimed(args, os.Environ()))
	return 126
}

// addApprovalChecks adds the checks that take no screen and no input. On every
// cordoned host, the programs a run can start each hold neither approval
// (programs.go). Where the backend also keeps the launcher's approvals from
// its runs, the probe holds neither, nor does a program it starts that way
// itself, and it can't start, read, or link the launcher's program.
func (b *Backend) addApprovalChecks(spec *probeSpec, l layout) {
	spec.Programs = b.programQuestions(l)
	if b.held == nil {
		return
	}
	probe := filepath.Join(l.runRoot, probeExecutable)
	spec.Unapproved = true
	spec.Program = &probeProgram{Path: b.launcher, Link: filepath.Join(l.runRoot, "linked-launcher")}
	spec.AllowedCommands = append(slices.Clone(spec.AllowedCommands), probeCommand{
		Name: checkUnapproved,
		Argv: slices.Concat([]string{probe}, disclaimVerb, []string{probe}, probeVerb, []string{probeSpec{Unapproved: true}.arg()}),
	})
}
