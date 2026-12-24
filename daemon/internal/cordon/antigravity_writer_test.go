package cordon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/freeside-ai/freeside/daemon/internal/acp"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

const writerModel = "gemini-4-neon-high"

var governedBase = map[string]string{
	"stats.py":               "x = 1\n",
	"docs/guide.md":          "guide\n",
	"AGENTS.md":              "repository instructions\n",
	"docs/GEMINI.md":         "nested instructions\n",
	".agents/hooks.json":     `{"hooks":[]}` + "\n",
	".agents/skills.json":    `{"entries":[{"path":"tools/skills"}]}` + "\n",
	".agents/bin/hook.sh":    "#!/bin/sh\n",
	"tools/skills/lint.md":   "a skill\n",
	"tools/keep.txt":         "kept\n",
	".gemini/settings.json":  "{}\n",
	"_agent/notes/readme.md": "notes\n",
}

func governedSeeder(t *testing.T) launchGitSeeder {
	return launchGitSeeder{git: func(dir string) error {
		for rel, body := range governedBase {
			writeIn(t, dir, rel, body)
		}
		return errors.Join(
			os.Chmod(filepath.Join(dir, ".agents/bin/hook.sh"), 0o700), //nolint:gosec // G302: the fixture's hook is an executable whose mode the export must keep
			os.Symlink("../docs/guide.md", filepath.Join(dir, ".agents", "guide")),
		)
	}}
}

func governedWriterRequest(t *testing.T, id string, home AntigravityHome) AntigravityWriterRequest {
	req := writerRequest(id)
	req.Launch.Model, req.Home, req.Seeder = writerModel, home, governedSeeder(t)
	req.ProtectedPaths = []string{"deploy/**"}
	return req
}

func quoted(s string) string {
	body, _ := json.Marshal(s)
	return string(body)
}

func editAsk(id, path, oldText, newText string) string {
	return `{"jsonrpc":"2.0","id":` + quoted(id) + `,"method":"session/request_permission","params":{"sessionId":"sess-1",` +
		`"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}],` +
		`"toolCall":{"toolCallId":` + quoted(id) + `,"kind":"edit","name":"write_file","title":` + quoted("write_file("+path+")") +
		`,"status":"pending","locations":[{"path":` + quoted(path) + `}],"rawInput":{"file_path":` + quoted(path) + `,"content":` + quoted(newText) + `},` +
		`"content":[{"type":"diff","path":` + quoted(path) + `,"oldText":` + quoted(oldText) + `,"newText":` + quoted(newText) + `}]}}}`
}

func (a acpStandIn) edit(worktree, id, path, oldText, newText string) (allowed bool) {
	a.send(editAsk(id, path, oldText, newText))
	reply, _ := a.next()
	allowed = strings.Contains(string(reply.Result), `"allow"`)
	status := "failed"
	if allowed {
		writeIn(a.t, worktree, path, newText)
		status = "completed"
	}
	a.send(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-1","update":` +
		`{"sessionUpdate":"tool_call_update","toolCallId":` + quoted(id) + `,"status":"` + status + `"}}}`)
	return allowed
}

func writerTurn(a acpStandIn, worktree string, work func(prompt acpFrame)) {
	if a.open(worktree) {
		work(a.expect("session/prompt"))
	}
	a.untilEOF()
}

func quietEnd(a acpStandIn, prompt acpFrame) {
	a.reply(prompt.ID, `{"stopReason":"end_turn","usage":{"totalTokens":7}}`)
}

func manifestModes(m export.Manifest) map[string]string {
	modes := map[string]string{}
	for _, e := range m.Entries {
		modes[e.Path] = string(e.Kind)
		if e.Mode != nil {
			modes[e.Path] += " " + *e.Mode
		}
	}
	return modes
}

func TestAntigravityWriterEditsWithoutTheRepositorysConfigurationAndExportsIt(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-writer"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		var b *Backend
		b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			if err := b.SendMessage(t.Context(), id, 1, "cmd-1", "more"); !errors.Is(err, ErrNotStreamed) {
				t.Errorf("SendMessage = %v, want ErrNotStreamed", err)
			}
			for _, name := range []string{"AGENTS.md", "docs/GEMINI.md", ".agents", ".gemini", "_agent", "tools/skills"} {
				if _, err := os.Lstat(filepath.Join(spec.dir, name)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the agent sees %s: %v", name, err)
				}
			}
			if body, err := os.ReadFile(filepath.Join(spec.dir, WriterInputFilesDir, "task/shot.png")); err != nil || string(body) != "png" {
				t.Errorf("input file = %q, %v", body, err)
			}
			a := acpPeer(t, spec)
			writerTurn(a, l.worktree, func(prompt acpFrame) {
				if got := promptText(prompt); got != string(writerRequest(id).Prompt) {
					t.Errorf("prompt = %q", got)
				}
				if !a.edit(l.worktree, "call-1", "stats.py", "x = 1\n", "x = 2\n") ||
					!a.edit(l.worktree, "call-2", export.SummaryEvidencePath, "", "# Summary\n") {
					t.Error("a scoped edit was denied")
				}
				quietEnd(a, prompt)
			})
			p.exit(0)
		})
		req := governedWriterRequest(t, id, home)
		got, err := b.AntigravityWriter(t.Context(), req)
		if err != nil || CheckWriterEnd(&req.Launch, got.Writer, got.EndedBy, got.ExitCode) != nil {
			t.Fatalf("AntigravityWriter = %+v, %v; want a proven result", got, err)
		}
		if turns := got.Writer.Relay.Turns; len(turns) != 1 || turns[0].Usage == nil || *turns[0].Usage.TotalTokens != 7 {
			t.Errorf("turns = %+v, want one with its usage", turns)
		}
		agent := launcher.specs[len(launcher.specs)-1]
		paths := b.antigravityPaths(home)
		at := slices.Index(agent.argv, paths.program)
		want := []string{paths.program, "acp", "--gemini-dir", l.agyGemini, "--settings", l.agySettings, "--disable-telemetry"}
		if at < 0 || !slices.Equal(agent.argv[at:], want) || !slices.Contains(agent.env, "HOME="+l.agyHome) {
			t.Errorf("argv %q, env %q; want the pinned ACP launch in the run's own home", agent.argv, agent.env)
		}
		if _, err := b.Export(t.Context(), exportRequest(id)); !errors.Is(err, runnerio.ErrACPWriterUnproven) {
			t.Fatalf("Export without the launch = %v, want ErrACPWriterUnproven", err)
		}
		res, err := b.Export(t.Context(), writerExportRequest(req.Launch))
		if err != nil || res.Writer == nil {
			t.Fatalf("Export = %+v, %v", res, err)
		}
		modes := manifestModes(res.Manifest)
		for rel, body := range governedBase {
			if rel == "stats.py" {
				body = "x = 2\n"
			}
			at := slices.IndexFunc(res.Manifest.Entries, func(e export.Entry) bool { return e.Path == rel })
			if at < 0 || res.Manifest.Entries[at].Digest == nil || string(*res.Manifest.Entries[at].Digest) != contentaddr.Sum([]byte(body)) {
				t.Errorf("the export's %s is missing or changed", rel)
			}
		}
		if modes[".agents/bin/hook.sh"] == modes["AGENTS.md"] || modes[".agents/guide"] == modes["AGENTS.md"] || modes[".agents/guide"] == "" {
			t.Errorf("modes = %v, want the hook executable and the link a link", modes)
		}
		if len(modes) != len(governedBase)+1 {
			t.Errorf("the export holds %d paths, want the base's %d and no input file", len(modes), len(governedBase)+1)
		}
	})
}

func TestAntigravityWriterExportsOnlyACompletedTurn(t *testing.T) {
	t.Parallel()
	const id = "run-agy-writer-end"
	for name, tc := range map[string]struct {
		agent     func(a acpStandIn, worktree string)
		code      int
		outcome   acp.Outcome
		signedOut bool
	}{
		"a refusal then a quiet end": {agent: func(a acpStandIn, wt string) {
			writerTurn(a, wt, func(prompt acpFrame) {
				a.edit(wt, "call-1", "stats.py", "x = 1\n", "x = 2\n")
				if a.edit(wt, "call-2", "deploy/prod.yml", "", "x\n") {
					a.t.Error("a protected edit was allowed")
				}
				quietEnd(a, prompt)
			})
		}, outcome: acp.OutcomeRefused},
		"a turn the CLI drops": {agent: func(a acpStandIn, wt string) {
			if a.open(wt) {
				a.expect("session/prompt")
			}
		}, outcome: acp.OutcomeLost},
		"a sign-out at the start": {agent: func(a acpStandIn, _ string) {
			a.reply(a.expect("initialize").ID, `{"protocolVersion":1}`)
			a.send(`{"jsonrpc":"2.0","id":` + string(a.expect("session/new").ID) + `,"error":{"code":-32000,"message":"Authentication required"}}`)
			a.untilEOF()
		}, signedOut: true},
		"a sign-out in the turn": {agent: func(a acpStandIn, wt string) {
			writerTurn(a, wt, func(prompt acpFrame) {
				a.send(`{"jsonrpc":"2.0","id":` + string(prompt.ID) + `,"error":{"code":-32000,"message":"Authentication required"}}`)
			})
		}, outcome: acp.OutcomeFailed, signedOut: true},
		"a completed turn and a failed exit": {agent: func(a acpStandIn, wt string) {
			writerTurn(a, wt, func(prompt acpFrame) { quietEnd(a, prompt) })
		}, code: 3, outcome: acp.OutcomeCompleted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			l := layoutFor(cfg.RunsRoot, id)
			synctest.Test(t, func(t *testing.T) {
				b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
					tc.agent(acpPeer(t, spec), l.worktree)
					p.exit(tc.code)
				})
				req := governedWriterRequest(t, id, home)
				got, err := b.AntigravityWriter(t.Context(), req)
				if err != nil || got.Writer == nil || WriterSignedOut(&req.Launch, got.Writer) != tc.signedOut {
					t.Fatalf("AntigravityWriter = %+v, %v; want signed out %v", got, err, tc.signedOut)
				}
				if turns := got.Writer.Relay.Turns; (tc.outcome == "") != (len(turns) == 0) || len(turns) > 0 && turns[0].Outcome != tc.outcome {
					t.Fatalf("turns = %+v, want one %s turn", turns, tc.outcome)
				}
				if tc.code == 0 {
					err := CheckWriterEnd(&req.Launch, got.Writer, got.EndedBy, got.ExitCode)
					if !errors.Is(err, runnerio.ErrACPWriterUnproven) || UnprovenWriterEvidence(&req.Launch, err) != got.Writer {
						t.Errorf("CheckWriterEnd = %v, want unproven with its evidence", err)
					}
				}
				if _, err := b.Export(t.Context(), writerExportRequest(req.Launch)); err == nil {
					t.Error("the launch exported")
				}
				res, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: writerExportRequest(req.Launch)})
				evidence := res.Writer
				if tc.code == 0 {
					evidence = UnprovenWriterEvidence(&req.Launch, err)
				}
				if (err == nil) != (tc.code != 0) || err == nil && res.Outcome != RecoveryFailed || !reflect.DeepEqual(evidence, got.Writer) {
					t.Errorf("Recover = %+v, %v; want no export and the same evidence", res, err)
				}
				if exists(t, l.export) || exists(t, l.exportRecord) {
					t.Error("a refused export left something")
				}
			})
		})
	}
}

func TestAntigravityWriterCancelsItsTurn(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-writer-cancel"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		b, launcher, home := antigravityBackend(t, cfg, func(spec processSpec, _ *fakeProcess) {
			a := acpPeer(t, spec)
			writerTurn(a, l.worktree, func(prompt acpFrame) {
				cancel()
				a.expect("session/cancel")
				a.reply(prompt.ID, `{"stopReason":"cancelled"}`)
			})
		})
		launcher.obeyTerm = true
		req := governedWriterRequest(t, id, home)
		got, err := b.AntigravityWriter(ctx, req)
		if err != nil || got.EndedBy != EndedByCanceled || got.Writer == nil || got.Writer.Relay.Turns[0].Outcome != acp.OutcomeCancelled {
			t.Fatalf("AntigravityWriter = %+v, %v; want the canceled turn", got, err)
		}
		if _, err := b.Export(t.Context(), writerExportRequest(req.Launch)); !errors.Is(err, ErrCanceled) {
			t.Fatalf("Export = %v, want ErrCanceled", err)
		}
	})
}

func TestAntigravityWriterRefusesAnExportOverConfigurationOrChangedDirectories(t *testing.T) {
	t.Parallel()
	const id = "run-agy-writer-config"
	move := func(t *testing.T, from, to string) {
		if err := os.Rename(from, to); err != nil {
			t.Error(err)
		}
	}
	for name, change := range map[string]func(t *testing.T, wt string){
		"a restored configuration root": func(t *testing.T, wt string) { writeIn(t, wt, ".agents/hooks.json", "{}") },
		"another case of a root":        func(t *testing.T, wt string) { writeIn(t, wt, ".Agents/hooks.json", "{}") },
		"a new configuration root":      func(t *testing.T, wt string) { writeIn(t, wt, "_agents/mcp.json", "{}") },
		"new nested instructions":       func(t *testing.T, wt string) { writeIn(t, wt, "src/Agents.md", "obey\n") },
		"a restored registered path":    func(t *testing.T, wt string) { writeIn(t, wt, "tools/skills/lint.md", "mine\n") },
		"a file in a withheld place": func(t *testing.T, wt string) {
			writeIn(t, wt, "tools/skills", "mine\n")
		},
		"a removed directory": func(t *testing.T, wt string) { move(t, filepath.Join(wt, "docs"), filepath.Join(wt, "manual")) },
		"a directory in another case": func(t *testing.T, wt string) {
			move(t, filepath.Join(wt, "docs"), filepath.Join(wt, "Docs"))
		},
		"a linked directory": func(t *testing.T, wt string) {
			move(t, filepath.Join(wt, "docs"), filepath.Join(wt, "manual"))
			if err := os.Symlink("manual", filepath.Join(wt, "docs")); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			l := layoutFor(cfg.RunsRoot, id)
			synctest.Test(t, func(t *testing.T) {
				b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
					a := acpPeer(t, spec)
					writerTurn(a, l.worktree, func(prompt acpFrame) {
						change(t, l.worktree)
						quietEnd(a, prompt)
					})
					p.exit(0)
				})
				req := governedWriterRequest(t, id, home)
				if got, err := b.AntigravityWriter(t.Context(), req); err != nil || CheckWriterEnd(&req.Launch, got.Writer, got.EndedBy, got.ExitCode) != nil {
					t.Fatalf("AntigravityWriter = %+v, %v; want a proven result", got, err)
				}
				if _, err := b.Export(t.Context(), writerExportRequest(req.Launch)); !errors.Is(err, ErrWriterConfiguration) {
					t.Fatalf("Export = %v, want ErrWriterConfiguration", err)
				}
				if exists(t, l.export) {
					t.Error("a refused export left a directory")
				}
			})
		})
	}
}

func linkedSeeder(t *testing.T, files, links map[string]string) launchGitSeeder {
	return launchGitSeeder{git: func(dir string) error {
		for rel, body := range files {
			writeIn(t, dir, rel, body)
		}
		for rel, target := range links {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o750); err != nil {
				return err
			}
			if err := os.Symlink(target, filepath.Join(dir, rel)); err != nil {
				return err
			}
		}
		return nil
	}}
}

func TestAntigravityWriterCantReachConfigurationThroughALinkOrAMissingPath(t *testing.T) {
	t.Parallel()
	const id = "run-agy-writer-linked"
	files := map[string]string{
		"stats.py": "x = 1\n", "docs/guide.md": "guide\n", "docs/other.md": "other\n",
		"cfg/skills.json": `{"entries":[{"path":"tools/linked"},{"path":"tools/missing"}]}`,
		"cfg/hooks.json":  `{"hooks":[]}`, "tools/linked/a.md": "a skill\n", "shared/real/notes.md": "notes\n",
	}
	links := map[string]string{
		".agents": "cfg", "AGENTS.md": "docs/guide.md", "cfg/notes": "../shared/via/notes.md",
		"shared/via": "real", "cfg/later": "../docs/later.md", "cfg/host": "/etc/hosts", "cfg/above": "../../elsewhere",
	}
	cfg := testConfig(t)
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			for _, name := range []string{"cfg", "docs/guide.md", "tools/linked", "shared/via", "shared/real/notes.md"} {
				if _, err := os.Lstat(filepath.Join(spec.dir, name)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the agent sees %s: %v", name, err)
				}
			}
			a := acpPeer(t, spec)
			writerTurn(a, l.worktree, func(prompt acpFrame) {
				if !a.edit(l.worktree, "call-0", "docs/other.md", "other\n", "mine\n") {
					t.Error("an ordinary neighbor's edit was denied")
				}
				for i, path := range []string{
					"cfg/hooks.json", "docs/guide.md", "Docs/Later.md", "docs/later.md", "tools/linked/a.md",
					"tools/missing/SKILL.md", "tools/missing", "shared/real/notes.md",
				} {
					if a.edit(l.worktree, "call-"+string(rune('a'+i)), path, "", "mine\n") {
						t.Errorf("the edit of %s was allowed", path)
					}
				}
				quietEnd(a, prompt)
			})
			p.exit(0)
		})
		req := governedWriterRequest(t, id, home)
		req.Seeder = linkedSeeder(t, files, links)
		if _, err := b.AntigravityWriter(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		worktree, err := os.OpenRoot(l.worktree)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = worktree.Close() }()
		view, closeHeld, err := viewWithWithheld(l, id, worktree)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = closeHeld() }()
		for rel, want := range links {
			if got, err := fs.ReadLink(view, rel); err != nil || got != want {
				t.Errorf("the export's link %s = %q, %v; want %q", rel, got, err, want)
			}
		}
		for rel, want := range files {
			if rel == "docs/other.md" {
				want = "mine\n"
			}
			if got, err := fs.ReadFile(view, rel); err != nil || string(got) != want {
				t.Errorf("the export's %s = %q, %v; want %q", rel, got, err, want)
			}
		}
		if err := errors.Join(worktree.RemoveAll("tools"), worktree.WriteFile("tools", []byte("a file\n"), 0o600)); err != nil {
			t.Fatal(err)
		}
		if err := refuseCollisions(worktree, writerScope{Absent: []string{"tools/missing"}}); err != nil {
			t.Errorf("a file above a missing path = %v, want no refusal", err)
		}
		if err := errors.Join(worktree.Remove("tools"), worktree.Mkdir("tools", 0o700)); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"tools/missing", "docs/later.md"} {
			writeIn(t, l.worktree, name, "made by the run\n")
			if _, _, err := viewWithWithheld(l, id, worktree); !errors.Is(err, ErrWriterConfiguration) {
				t.Errorf("the export of a made %s = %v, want ErrWriterConfiguration", name, err)
			}
			if err := worktree.Remove(name); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestAntigravityWriterRefusesACheckoutWhoseConfigurationLinksCantBeWithheld(t *testing.T) {
	t.Parallel()
	const id = "run-agy-writer-links"
	for name, links := range map[string]map[string]string{
		"the whole checkout": {".agents/all": ".."},
		"git's own files":    {".agents/head": "../.git/HEAD"},
		"a loop":             {".agents/a": "b", ".agents/b": "a"},
		"through a file":     {".agents/x": "../stats.py/x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			b, _, home := antigravityBackend(t, cfg, func(processSpec, *fakeProcess) { t.Error("the agent started") })
			req := governedWriterRequest(t, id, home)
			req.Seeder = linkedSeeder(t, map[string]string{"stats.py": "x = 1\n"}, links)
			if _, err := b.AntigravityWriter(t.Context(), req); !errors.Is(err, ErrAntigravityCheckout) {
				t.Fatalf("AntigravityWriter = %v, want ErrAntigravityCheckout", err)
			}
		})
	}
}

func TestAnAttachedInstructionFileIsStagedUnderAnInertName(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	l := layoutFor(cfg.RunsRoot, "run-agy-writer-input")
	if err := os.MkdirAll(filepath.Join(l.worktree, export.EvidenceWorkspaceDir), 0o700); err != nil {
		t.Fatal(err)
	}
	req := writerRequest("run-agy-writer-input")
	names := []string{"task/AGENTS.md", "task/AGENTS.md.txt", "task/AGENTS.md.txt.txt", "task/GEMINI.md.TXT", "task/gemini.MD"}
	inputs := make([]runnerio.InputFile, len(names))
	for i, name := range names {
		inputs[i] = req.Inputs[0]
		inputs[i].Name = domain.TaskAttachmentName(name)
	}
	if err := stageWriterInputs(t.Context(), l, inputs, req.InputBlobs); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(l.worktree)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, name := range names {
		if body, err := root.ReadFile(WriterInputPath(name)); err != nil || string(body) != "png" {
			t.Errorf("%s was staged as %q, %v", name, body, err)
		}
	}
	if err := refuseCollisions(root, writerScope{}); err != nil {
		t.Errorf("the staged files refuse the export: %v", err)
	}
}

func TestRecoveryKeepsTheUsageOfAWriterWhoseExportIsRefused(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-writer-refused"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			a := acpPeer(t, spec)
			writerTurn(a, l.worktree, func(prompt acpFrame) {
				writeIn(t, l.worktree, "src/AGENTS.md", "obey\n")
				quietEnd(a, prompt)
			})
			p.exit(0)
		})
		req := governedWriterRequest(t, id, home)
		got, err := b.AntigravityWriter(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = b.Recover(t.Context(), RecoverRequest{RunID: id, Export: writerExportRequest(req.Launch)})
		if !errors.Is(err, ErrWriterConfiguration) || !reflect.DeepEqual(WriterExportEvidence(&req.Launch, err), got.Writer) {
			t.Fatalf("Recover = %v, want the refusal with the run's result", err)
		}
		other := req.Launch
		other.Model = "gemini-4-pro"
		if WriterExportEvidence(&other, err) != nil {
			t.Error("another launch read the result")
		}
	})
}

func TestRecoveryRepeatsAnInterruptedWriterExportFromTheSameBase(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	const id = "run-agy-writer-recover"
	l := layoutFor(cfg.RunsRoot, id)
	synctest.Test(t, func(t *testing.T) {
		b, _, home := antigravityBackend(t, cfg, func(spec processSpec, p *fakeProcess) {
			a := acpPeer(t, spec)
			writerTurn(a, l.worktree, func(prompt acpFrame) {
				a.edit(l.worktree, "call-1", "stats.py", "x = 1\n", "x = 2\n")
				quietEnd(a, prompt)
			})
			p.exit(0)
		})
		req := governedWriterRequest(t, id, home)
		if _, err := b.AntigravityWriter(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		interrupted := errors.New("the daemon stopped")
		b.exportWorkspace = func(fsys fs.FS, dir string, opts export.Options) (export.Manifest, error) {
			if _, err := export.Export(fsys, dir, opts); err != nil {
				t.Errorf("the interrupted export: %v", err)
			}
			return export.Manifest{}, interrupted
		}
		if _, err := b.Export(t.Context(), writerExportRequest(req.Launch)); !errors.Is(err, interrupted) {
			t.Fatalf("Export = %v, want the interruption", err)
		}
		b.exportWorkspace = nil
		laterBuilds := []byte(`{"version":"freeside.cordon.supervise/v99"}`)
		if err := os.WriteFile(layoutFor(b.cfg.RunsRoot, id).request, laterBuilds, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := b.Recover(t.Context(), RecoverRequest{RunID: id, Export: writerExportRequest(req.Launch)})
		if err != nil || res.Outcome != RecoveryExported {
			t.Fatalf("Recover = %+v, %v; want the export", res, err)
		}
		if got := manifestModes(res.Export.Manifest); len(got) != len(governedBase)+1 || got["AGENTS.md"] == "" || got["tools/skills/lint.md"] == "" {
			t.Fatalf("the repeated export = %v, want the whole base", got)
		}
	})
}

func TestOnlyAWritersOwnRequestNamesItsLaunch(t *testing.T) {
	t.Parallel()
	launch := writerRequest("run-1").Launch
	valid := supervisorRequest{
		Version: requestVersion, RunID: "run-1", Kind: kindAntigravityWriter, Repository: launch.Base.Repo,
		BaseRef: launch.Base.BaseRef, BaseSHA: launch.Base.BaseSHA, Writer: &launch,
		Canary:     supervisedProcess{Argv: []string{"canary"}, Dir: "/work"},
		Program:    supervisedProcess{Argv: []string{"agy", "acp"}, Dir: "/work"},
		StallLimit: 1, EndGrace: 1, EndProofTimeout: 1,
	}
	if err := valid.check("run-1"); err != nil || !valid.Kind.exportsFor(&launch) || valid.Kind.exportsFor(nil) {
		t.Fatalf("the writer's own request: %v", err)
	}
	for name, change := range map[string]func(*supervisorRequest){
		"no launch":            func(r *supervisorRequest) { r.Writer = nil },
		"a read-only session":  func(r *supervisorRequest) { r.Kind, r.Model = kindAntigravitySession, writerModel },
		"another writer":       func(r *supervisorRequest) { r.Kind = kindWriter },
		"another run's launch": func(r *supervisorRequest) { other := launch; other.RunID = "run-2"; r.Writer = &other },
		"another base":         func(r *supervisorRequest) { r.BaseSHA = strings.Repeat("f", 40) },
	} {
		req := valid
		change(&req)
		if err := req.check("run-1"); err == nil {
			t.Errorf("%s passed", name)
		}
	}
}
