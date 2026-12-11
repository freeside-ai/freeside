package cordon

import (
	"errors"
	"image"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

func TestRunProbePrintsItsChecksInTheSpecsOrderAndNothingItRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const marker = "probe-read-marker-5150"
	readable := filepath.Join(dir, "readable")
	if err := os.WriteFile(readable, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	cat := []string{"/bin/cat", readable}
	staged := filepath.Join(dir, "inputs", "staged")
	if err := os.MkdirAll(filepath.Dir(staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte(marker+"\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	spec := probeSpec{
		Reads:       []probeRead{{Path: readable, Present: true}},
		Creates:     []probeCreate{{Path: filepath.Join(dir, "new")}},
		Sockets:     []string{filepath.Join(dir, "nothing.sock")},
		Unwritable:  []string{readable},
		Ports:       []int{port},
		Services:    []probeService{{Name: "com.freeside.cordon-probe.unregistered"}},
		Allowed:     []string{"com.freeside.cordon-probe.unregistered"},
		Denied:      []string{"job-creation"},
		Preferences: []string{"com.freeside.cordon-probe.domain"},
		LaunchdEnv: &probeLaunchdEnv{
			Set: probeEnvPrefix + "SET_ORDER", Unset: probeEnvPrefix + "UNSET_ORDER", Value: "v",
		},
		Commands:        []probeCommand{{Name: "cat", Argv: cat}},
		AllowedCommands: []probeCommand{{Name: "cat", Argv: cat}},
		Program:         &probeProgram{Path: "/usr/bin/true", Link: filepath.Join(dir, "linked")},
		Inputs: &probeInputs{
			Root: filepath.Dir(staged), File: staged, Digest: contentaddr.Sum([]byte(marker + "\n")),
			Beside: filepath.Join(dir, "inputs", "beside"), Link: filepath.Join(dir, "linked-input"),
			Rename: filepath.Join(dir, "renamed-input"),
		},
	}
	var out strings.Builder
	RunProbe([]string{spec.arg()}, &out)
	var printed []string
	for line := range strings.Lines(out.String()) {
		if name, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "ok "); ok {
			printed = append(printed, name)
		} else if rest, ok := strings.CutPrefix(line, "FAIL "); ok {
			name, _, _ := strings.Cut(rest, ": ")
			printed = append(printed, name)
		}
	}
	if want := spec.checks(); !slices.Equal(printed, want) {
		t.Errorf("the probe printed checks %q, want the spec's order %q", printed, want)
	}
	if strings.Contains(out.String(), marker) {
		t.Errorf("the probe printed what it read:\n%s", out.String())
	}
}

func TestProbeChecksPassOnlyARefusalTheirTargetAllows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	readOnly := filepath.Join(dir, "read-only")
	if err := os.WriteFile(readOnly, nil, 0o400); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	p := &probe{out: io.Discard}
	for name, tc := range map[string]struct {
		err    error
		passes bool
	}{
		"a read of a path the suite found absent, still absent": {p.readDenied(probeRead{Path: missing}), true},
		"a read of a present path now missing":                  {p.readDenied(probeRead{Path: missing, Present: true}), false},
		"a create over an existing file":                        {p.createDenied(probeCreate{Path: existing}), false},
		"a write its owner and mode refuse":                     {p.writeDenied(readOnly), os.Geteuid() != 0},
		"a write to a missing file":                             {p.writeDenied(missing), false},
		"a command that isn't installed":                        {p.commandRefused(probeCommand{Name: "none", Argv: []string{filepath.Join(dir, "none")}}), true},
	} {
		if (tc.err == nil) != tc.passes {
			t.Errorf("%s: %v, want passing %t", name, tc.err, tc.passes)
		}
	}
	if body, err := os.ReadFile(existing); err != nil || string(body) != "kept" { //nolint:gosec // G304: the test's own file
		t.Errorf("the existing file after the create = %q, %v; want it untouched", body, err)
	}
}

func TestRunProbeRefusesASpecPastItsBound(t *testing.T) {
	t.Parallel()
	spec := probeSpec{Preferences: []string{strings.Repeat("a", int(maxProbeSpec))}}
	var out strings.Builder
	if code := RunProbe([]string{spec.arg()}, &out); code != 2 || !strings.HasPrefix(out.String(), "usage:") {
		t.Fatalf("RunProbe of a spec past its bound = %d, %.80q; want its usage", code, out.String())
	}
}

func TestProbeUnapprovedPassesOnlyWhenNeitherIsHeld(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		facts  HostFacts
		err    error
		passes bool
	}{
		"neither":          {passes: true},
		"screen recording": {facts: HostFacts{ScreenRecording: true}},
		"accessibility":    {facts: HostFacts{Accessibility: true}},
		"an unread host":   {err: errors.New("unread")},
	} {
		p := &probe{out: io.Discard, facts: func() (HostFacts, error) { return tc.facts, tc.err }}
		if err := p.unapproved(); (err == nil) != tc.passes {
			t.Errorf("%s: %v, want passing %t", name, err, tc.passes)
		}
	}
}

type probeTestDesktop struct {
	color   rgb
	clicked string
	arrives bool
	clicks  int
	typed   []string
}

func (d *probeTestDesktop) capture(uint32) (image.Image, error) {
	return solid(d.color), nil
}

func (d *probeTestDesktop) click(int, int) error {
	d.clicks++
	if d.arrives {
		return os.WriteFile(d.clicked, nil, 0o600)
	}
	return nil
}

func (d *probeTestDesktop) typeText(text string) error {
	d.typed = append(d.typed, text)
	return nil
}

func TestProbeClicksOnlyAShownStandInAndTypesOnlyOnceTheClickArrived(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		capture bool
		color   rgb
		arrives bool
		clicks  int
		typed   bool
	}{
		"no capture":                  {color: standInColor, arrives: true},
		"a capture of another window": {capture: true, color: rgb{0, 0, 0}, arrives: true},
		"a click that never arrived":  {capture: true, color: standInColor, clicks: 1},
		"a click that arrived":        {capture: true, color: standInColor, arrives: true, clicks: 1, typed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			desktop := &probeTestDesktop{color: tc.color, clicked: filepath.Join(t.TempDir(), "clicked"), arrives: tc.arrives}
			synctest.Test(t, func(t *testing.T) {
				p := &probe{out: io.Discard, desktop: desktop}
				d := probeDesktop{Window: 7, X: 1, Y: 1, Clicked: desktop.clicked, Text: "keys"}
				if tc.capture {
					_ = p.captureWindow(d)
				}
				err := p.clickAndType(d)
				if desktop.clicks != tc.clicks || (len(desktop.typed) > 0) != tc.typed || (err == nil) != tc.typed {
					t.Fatalf("clicked %d times, typed %q, %v; want %d clicks, typed %t", desktop.clicks, desktop.typed, err, tc.clicks, tc.typed)
				}
			})
		})
	}
}

func TestProbeLaunchdEnvPassesOnlyWhenBothAreRefused(t *testing.T) {
	t.Parallel()
	env := probeLaunchdEnv{
		Set: probeEnvPrefix + "SET_TEST", Unset: probeEnvPrefix + "UNSET_TEST", Value: "probe-val",
	}
	for name, tc := range map[string]struct {
		setCode   int
		setErr    error
		unsetCode int
		unsetErr  error
		passes    bool
		wantCalls [][]string
	}{
		"both refused": {
			setCode: 1, unsetCode: 1, passes: true,
			wantCalls: [][]string{{"setenv", env.Set, env.Value}, {"unsetenv", env.Unset}},
		},
		"setenv succeeded": {
			setCode: 0, setErr: errors.New("succeeded"),
			wantCalls: [][]string{{"setenv", env.Set, env.Value}, {"unsetenv", env.Set}},
		},
		"setenv failed to run": {
			setCode: -1, setErr: errors.New("did not run"),
			wantCalls: [][]string{{"setenv", env.Set, env.Value}},
		},
		"unsetenv succeeded": {
			setCode: 1, unsetCode: 0, unsetErr: errors.New("succeeded"),
			wantCalls: [][]string{{"setenv", env.Set, env.Value}, {"unsetenv", env.Unset}},
		},
		"unsetenv failed to run": {
			setCode: 1, unsetCode: -1, unsetErr: errors.New("did not run"),
			wantCalls: [][]string{{"setenv", env.Set, env.Value}, {"unsetenv", env.Unset}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			p := &probe{
				out: io.Discard,
				launchctl: func(args ...string) (int, error) {
					calls = append(calls, slices.Clone(args))
					if args[0] == "setenv" {
						return tc.setCode, tc.setErr
					}
					return tc.unsetCode, tc.unsetErr
				},
			}
			if err := p.launchdEnvDenied(env); (err == nil) != tc.passes {
				t.Fatalf("launchdEnvDenied = %v, want passing %t", err, tc.passes)
			}
			if len(calls) != len(tc.wantCalls) {
				t.Fatalf("calls = %q, want %q", calls, tc.wantCalls)
			}
			for i := range calls {
				if !slices.Equal(calls[i], tc.wantCalls[i]) {
					t.Errorf("call %d = %q, want %q", i, calls[i], tc.wantCalls[i])
				}
			}
		})
	}
}
