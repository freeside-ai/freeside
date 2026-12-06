package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const (
	runendCanary   = 100
	runendMember   = 200
	runendOutsider = 300
)

type runendHost struct {
	mu        sync.Mutex
	procs     []hostProcess
	members   map[int]bool
	goneAfter map[int]bool
	queryErr  map[int]error
	queried   []int
	killed    []int
	onKill    func()
}

func newRunendHost() *runendHost {
	return &runendHost{
		procs: []hostProcess{
			{pid: 1, start: 1, settled: true},
			{pid: os.Getpid(), start: 2, settled: true},
			{pid: runendCanary, start: runendCanary, settled: true},
			{pid: runendMember, start: runendMember, settled: true},
			{pid: runendOutsider, start: runendOutsider, settled: true},
		},
		members:   map[int]bool{1: true, os.Getpid(): true, runendCanary: true, runendMember: true},
		goneAfter: map[int]bool{},
		queryErr:  map[int]error{},
	}
}

func (h *runendHost) live() ([]hostProcess, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.procs), nil
}

func (h *runendHost) member(pid int, _ proofTarget) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queried = append(h.queried, pid)
	return h.members[pid], h.queryErr[pid]
}

func (h *runendHost) same(p hostProcess) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.goneAfter[p.pid] && slices.Contains(h.procs, p), nil
}

func (h *runendHost) kill(pid int) error {
	h.mu.Lock()
	h.killed = append(h.killed, pid)
	h.procs = slices.DeleteFunc(h.procs, func(p hostProcess) bool { return p.pid == pid })
	onKill := h.onKill
	h.mu.Unlock()
	if onKill != nil {
		onKill()
	}
	return nil
}

func (h *runendHost) lookup(int) (hostProcess, bool, error) { return hostProcess{}, false, nil }

func (h *runendHost) terminate(int) error { return nil }

func runendTarget(t *testing.T) proofTarget {
	t.Helper()
	dir := t.TempDir()
	target := proofTarget{tag: filepath.Join(dir, "tag"), control: filepath.Join(dir, "control"), canary: runendCanary}
	for _, path := range []string{target.tag, target.control} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return target
}

func TestEndLaunchKillsEveryMemberAndNoOtherProcess(t *testing.T) {
	t.Parallel()
	host := newRunendHost()
	if err := endLaunch(t.Context(), host, runendTarget(t), time.Second); err != nil {
		t.Fatalf("endLaunch = %v", err)
	}
	if !slices.Equal(host.killed, []int{runendCanary, runendMember}) {
		t.Fatalf("killed %v, want the canary and the member alone", host.killed)
	}
	if slices.Contains(host.queried, 1) || slices.Contains(host.queried, os.Getpid()) {
		t.Fatalf("queried %v, which holds pid 1 or the proof's own process", host.queried)
	}
}

func TestEndLaunchProvesNothingUntilAFullPassIsSettledAndUnchanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(h *runendHost, target proofTarget){
		"a canary that reads as no member": func(h *runendHost, _ proofTarget) { delete(h.members, runendCanary) },
		"a query that fails":               func(h *runendHost, _ proofTarget) { h.queryErr[runendOutsider] = errors.New("sandbox_check failed") },
		"no control file": func(_ *runendHost, target proofTarget) {
			if err := os.Remove(target.control); err != nil {
				t.Error(err)
			}
		},
		"a tag gone during a pass": func(h *runendHost, target proofTarget) {
			h.onKill = func() { _ = os.Remove(target.tag) }
		},
		"a process fork is still creating": func(h *runendHost, _ proofTarget) {
			h.procs = append(h.procs, hostProcess{pid: 400, start: 400})
		},
		"a member gone or replaced after its query": func(h *runendHost, _ proofTarget) { h.goneAfter[runendMember] = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := runendTarget(t)
			synctest.Test(t, func(t *testing.T) {
				host := newRunendHost()
				change(host, target)
				err := endLaunch(t.Context(), host, target, time.Second)
				if !errors.Is(err, ErrRunEndUnproven) {
					t.Fatalf("endLaunch = %v, want ErrRunEndUnproven", err)
				}
				if host.goneAfter[runendMember] && slices.Contains(host.killed, runendMember) {
					t.Fatalf("killed %d after it was gone or replaced", runendMember)
				}
			})
		})
	}
}
