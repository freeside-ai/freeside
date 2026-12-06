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

type heldApprovals struct {
	ScreenRecording bool `json:"screen_recording"`
	Accessibility   bool `json:"accessibility"`
}

func (f HostFacts) approvals() heldApprovals {
	return heldApprovals{ScreenRecording: f.ScreenRecording, Accessibility: f.Accessibility}
}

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

func inBundle(path string) bool {
	return slices.ContainsFunc(strings.Split(filepath.Dir(path), "/"), func(dir string) bool {
		ext := strings.ToLower(filepath.Ext(dir))
		return strings.EqualFold(dir, "Contents") || slices.Contains([]string{".app", ".appex", ".bundle", ".framework", ".xpc"}, ext)
	})
}

func chargedToItself() bool { return responsiblePid(os.Getpid()) == os.Getpid() }

func (b *Backend) covers(facts HostFacts) bool {
	if b.held == nil || facts.approvals() != *b.held {
		return false
	}
	if _, declared := b.declaredGeneration(); !declared {
		return false
	}
	return soleLink(b.launcher) == nil
}

const CheckLauncherProgram = "launcher program"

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

func (b *Backend) launcherGone(err error) error {
	if !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return b.binaryReplaced()
}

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

var disclaimVerb = []string{"cordon", "disclaim"}

func (b *Backend) programArgv(l layout, program string, args ...string) []string {
	argv := confinedArgv(b.cfg, l, program, args...)
	if b.held == nil {
		return argv
	}
	return slices.Concat([]string{b.daemonPath}, disclaimVerb, argv)
}

func RunDisclaimed(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: freesided cordon disclaim <program> [args]")
		return 2
	}
	_, _ = fmt.Fprintln(stderr, execDisclaimed(args, os.Environ()))
	return 126
}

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
