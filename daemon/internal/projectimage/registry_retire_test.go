package projectimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func noUndoPending(string) (bool, error) { return false, nil }

func registryRetireFixture(
	t *testing.T, port int, id, token, state string,
) (appleBackend, *recordingRunner, string) {
	t.Helper()
	lockDir := t.TempDir()
	reg := registryContainer(id, token, port)
	reg.Status.State = state
	var listed containerInspect
	listed.ID = id
	listed.Configuration.ID = id
	listed.Status.State = state
	deleted := false
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			if deleted {
				return commandOutput{bytes: []byte("[]")}, nil
			}
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", id}):
			if deleted {
				return commandOutput{bytes: []byte("Error: container not found: " + id)}, errors.New("exit status 1")
			}
			return containerInspectOutput(reg), nil
		case slices.Equal(spec.Args, []string{"delete", "--force", id}):
			if release, err := tryAcquireLocalRegistryLease(t.Context(), lockDir, port); !errors.Is(err, ErrRegistryLeaseHeld) {
				if release != nil {
					_ = release()
				}
				t.Errorf("tryAcquireLocalRegistryLease during delete = %v, want ErrRegistryLeaseHeld", err)
			}
			deleted = true
			return commandOutput{}, nil
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{
		containerPath:   "container",
		runner:          runner,
		registryLockDir: lockDir,
	}
	return backend, runner, lockDir
}

func assertNoCommand(t *testing.T, specs []commandSpec, verb string) {
	t.Helper()
	for _, spec := range specs {
		if len(spec.Args) > 0 && spec.Args[0] == verb {
			t.Fatalf("unexpected container %s command ran: %q", verb, spec.Args)
		}
	}
}

func containerListOutput(t *testing.T, items ...containerInspect) commandOutput {
	t.Helper()
	if items == nil {
		items = []containerInspect{}
	}
	body, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	return commandOutput{bytes: body}
}

func TestRetireRegistryNothingToRetireAndForeignContainerIgnored(t *testing.T) {
	t.Parallel()
	const port = 5216
	foreign := tidyContainer("foreign-service", "")
	var listed containerInspect
	listed.ID = foreign.ID
	listed.Configuration.ID = foreign.ID
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			return containerInspectOutput(listed), nil
		case slices.Equal(spec.Args, []string{"inspect", foreign.ID}):
			return containerInspectOutput(foreign), nil
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}
	res, err := backend.retireRegistry(t.Context(), RetireOptions{
		Port:        port,
		References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
		UndoPending: noUndoPending,
	})
	if err != nil {
		t.Fatalf("retireRegistry: %v", err)
	}
	if res.ContainerID != "" {
		t.Fatalf("result = %+v, want nothing to retire", res)
	}
	assertNoCommand(t, runner.specs, "delete")
}

func TestRetireRegistryRefusesInvalidOwnershipAndReplacement(t *testing.T) {
	t.Parallel()
	const port = 5216

	t.Run("two labelled containers on one port", func(t *testing.T) {
		t.Parallel()
		c1 := registryContainer("reg-1", "tok-1", port)
		c2 := registryContainer("reg-2", "tok-2", port)
		var l1, l2 containerInspect
		l1.ID, l1.Configuration.ID = c1.ID, c1.ID
		l2.ID, l2.Configuration.ID = c2.ID, c2.ID
		runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
			switch {
			case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
				return containerListOutput(t, l1, l2), nil
			case slices.Equal(spec.Args, []string{"inspect", c1.ID}):
				return containerInspectOutput(c1), nil
			case slices.Equal(spec.Args, []string{"inspect", c2.ID}):
				return containerInspectOutput(c2), nil
			default:
				return commandOutput{}, nil
			}
		}}
		backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if err == nil || !strings.Contains(err.Error(), "multiple retained project-image registries") {
			t.Fatalf("err = %v, want multiple-registries error", err)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("missing owner label or wrong digest", func(t *testing.T) {
		t.Parallel()
		wrongDigest := registryContainer("reg-wrong-digest", "tok-1", port)
		wrongDigest.Configuration.Image.Descriptor.Digest = testImageDigest
		for name, bad := range map[string]containerInspect{
			"missing owner":        registryContainer("reg-no-owner", "", port),
			"another image digest": wrongDigest,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var listed containerInspect
				listed.ID, listed.Configuration.ID = bad.ID, bad.ID
				runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
					switch {
					case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
						return containerInspectOutput(listed), nil
					case slices.Equal(spec.Args, []string{"inspect", bad.ID}):
						return containerInspectOutput(bad), nil
					default:
						return commandOutput{}, nil
					}
				}}
				backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: t.TempDir()}
				_, err := backend.retireRegistry(t.Context(), RetireOptions{
					Port:        port,
					References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
					UndoPending: noUndoPending,
				})
				if err == nil || !strings.Contains(err.Error(), "invalid ownership") {
					t.Fatalf("err = %v, want invalid ownership error", err)
				}
				assertNoCommand(t, runner.specs, "delete")
			})
		}
	})

	t.Run("registry replaced before deletion re-check", func(t *testing.T) {
		t.Parallel()
		const id = "reg-replaced"
		const token = "tok-orig"
		lockDir := t.TempDir()
		goneDB := filepath.Join(lockDir, "gone.db")
		if err := recordRegistryBuild(lockDir, port, token, goneDB, true); err != nil {
			t.Fatal(err)
		}
		orig := registryContainer(id, token, port)
		replaced := registryContainer(id, "tok-other", port)
		var listed containerInspect
		listed.ID, listed.Configuration.ID = id, id
		inspectCalls := 0
		runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
			switch {
			case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
				return containerInspectOutput(listed), nil
			case slices.Equal(spec.Args, []string{"inspect", id}):
				inspectCalls++
				if inspectCalls <= 2 {
					return containerInspectOutput(orig), nil
				}
				return containerInspectOutput(replaced), nil
			default:
				return commandOutput{}, nil
			}
		}}
		backend := appleBackend{containerPath: "container", runner: runner, registryLockDir: lockDir}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if err == nil || !strings.Contains(err.Error(), "unowned") {
			t.Fatalf("err = %v, want unowned refusal", err)
		}
		assertNoCommand(t, runner.specs, "delete")
		if _, err := os.Stat(registryBuildRecordPath(lockDir, port)); err != nil {
			t.Fatalf("failed deletion removed build record: %v", err)
		}
	})
}

func TestRetireRegistryRefusalsFailClosed(t *testing.T) {
	t.Parallel()
	const port = 5216
	const id = "reg-5216"
	const token = "owner-5216"

	t.Run("held lease refuses without running any container command", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		release, err := acquireLocalRegistryLease(t.Context(), lockDir, port)
		if err != nil {
			t.Fatal(err)
		}
		defer release() //nolint:errcheck // test cleanup
		_, err = backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if !errors.Is(err, ErrRegistryLeaseHeld) {
			t.Fatalf("err = %v, want ErrRegistryLeaseHeld", err)
		}
		if strings.Count(err.Error(), "held") != 1 {
			t.Fatalf("err = %q, want held-lease reason once", err.Error())
		}
		if len(runner.specs) != 0 {
			t.Fatalf("ran container commands while lease was held: %+v", runner.specs)
		}
	})

	t.Run("missing build record", func(t *testing.T) {
		t.Parallel()
		backend, runner, _ := registryRetireFixture(t, port, id, token, "running")
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if !errors.Is(err, ErrRegistryBuildRecord) {
			t.Fatalf("err = %v, want ErrRegistryBuildRecord", err)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("corrupt build record", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		if err := os.WriteFile(registryBuildRecordPath(lockDir, port), []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if !errors.Is(err, ErrRegistryBuildRecord) {
			t.Fatalf("err = %v, want ErrRegistryBuildRecord", err)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("mismatched owner in build record", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		if err := recordRegistryBuild(lockDir, port, "different-owner", filepath.Join(lockDir, "gone.db"), true); err != nil {
			t.Fatal(err)
		}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if !errors.Is(err, ErrRegistryBuildRecord) {
			t.Fatalf("err = %v, want ErrRegistryBuildRecord", err)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("listed database stat error other than does-not-exist", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		notADir := filepath.Join(lockDir, "file")
		if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		badPath := filepath.Join(notADir, "freeside.db")
		if err := recordRegistryBuild(lockDir, port, token, badPath, true); err != nil {
			t.Fatal(err)
		}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		var refused *RetireRefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryDatabaseUncheckable) || refused.Database != badPath {
			t.Fatalf("err = %v, want ErrRegistryDatabaseUncheckable naming %s", err, badPath)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("listed path is a directory", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		dirDB := filepath.Join(lockDir, "as-dir")
		if err := os.MkdirAll(dirDB, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := recordRegistryBuild(lockDir, port, token, dirDB, true); err != nil {
			t.Fatal(err)
		}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		var refused *RetireRefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryDatabaseUncheckable) || refused.Database != dirDB {
			t.Fatalf("err = %v, want ErrRegistryDatabaseUncheckable naming %s", err, dirDB)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("listed path is a dangling symlink", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		dangling := filepath.Join(lockDir, "dangling.db")
		if err := os.Symlink(filepath.Join(lockDir, "missing-target.db"), dangling); err != nil {
			t.Fatal(err)
		}
		if err := recordRegistryBuild(lockDir, port, token, dangling, true); err != nil {
			t.Fatal(err)
		}
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		var refused *RetireRefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryDatabaseUncheckable) || refused.Database != dangling {
			t.Fatalf("err = %v, want ErrRegistryDatabaseUncheckable naming %s", err, dangling)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("missing database with pending update undo refuses", func(t *testing.T) {
		t.Parallel()
		statErr := errors.New("stat undo sidecar failed")
		for _, tc := range []struct {
			name    string
			pending bool
			err     error
		}{
			{name: "pending undo files", pending: true},
			{name: "undo check error", err: statErr},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
				missingDB := filepath.Join(lockDir, "swapping.db")
				if err := recordRegistryBuild(lockDir, port, token, missingDB, true); err != nil {
					t.Fatal(err)
				}
				_, err := backend.retireRegistry(t.Context(), RetireOptions{
					Port:       port,
					References: func(context.Context, string, string) ([]string, error) { return nil, nil },
					UndoPending: func(path string) (bool, error) {
						if path != missingDB {
							return false, fmt.Errorf("unexpected path %q", path)
						}
						return tc.pending, tc.err
					},
				})
				var refused *RetireRefusedError
				if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryDatabaseUncheckable) || refused.Database != missingDB {
					t.Fatalf("err = %v, want ErrRegistryDatabaseUncheckable naming %s", err, missingDB)
				}
				if tc.err != nil && !errors.Is(err, tc.err) {
					t.Fatalf("err = %v, want cause %v", err, tc.err)
				}
				assertNoCommand(t, runner.specs, "delete")
			})
		}
	})

	t.Run("present database with pending update undo refuses", func(t *testing.T) {
		t.Parallel()
		statErr := errors.New("stat undo sidecar failed")
		for _, tc := range []struct {
			name    string
			pending bool
			err     error
		}{
			{name: "pending undo files", pending: true},
			{name: "undo check error", err: statErr},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
				dbPath := filepath.Join(lockDir, "recreated-empty.db")
				if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := recordRegistryBuild(lockDir, port, token, dbPath, true); err != nil {
					t.Fatal(err)
				}
				_, err := backend.retireRegistry(t.Context(), RetireOptions{
					Port:       port,
					References: func(context.Context, string, string) ([]string, error) { return nil, nil },
					UndoPending: func(path string) (bool, error) {
						if path != dbPath {
							return false, fmt.Errorf("unexpected path %q", path)
						}
						return tc.pending, tc.err
					},
				})
				var refused *RetireRefusedError
				if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryDatabaseUncheckable) || refused.Database != dbPath {
					t.Fatalf("err = %v, want ErrRegistryDatabaseUncheckable naming %s", err, dbPath)
				}
				if tc.err != nil && !errors.Is(err, tc.err) {
					t.Fatalf("err = %v, want cause %v", err, tc.err)
				}
				assertNoCommand(t, runner.specs, "delete")
				if _, statErr := os.Stat(registryBuildRecordPath(lockDir, port)); statErr != nil {
					t.Fatalf("refused retirement removed build record: %v", statErr)
				}
			})
		}
	})

	t.Run("references callback error refuses", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		dbPath := filepath.Join(lockDir, "live.db")
		if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := recordRegistryBuild(lockDir, port, token, dbPath, true); err != nil {
			t.Fatal(err)
		}
		checkErr := errors.New("daemon holds lock")
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port: port,
			References: func(context.Context, string, string) ([]string, error) {
				return nil, checkErr
			},
			UndoPending: noUndoPending,
		})
		var refused *RetireRefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryDatabaseUncheckable) ||
			!errors.Is(err, checkErr) || refused.Database != dbPath {
			t.Fatalf("err = %v, want ErrRegistryDatabaseUncheckable wrapping %v for %s", err, checkErr, dbPath)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("database still references registry", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		dbPath := filepath.Join(lockDir, "live.db")
		cleanDB := filepath.Join(lockDir, "clean.db")
		for _, path := range []string{dbPath, cleanDB} {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// List the referenced database first and a clean database second so
		// checking only the last listed database cannot pass.
		if err := recordRegistryBuild(lockDir, port, token, dbPath, true); err != nil {
			t.Fatal(err)
		}
		if err := recordRegistryBuild(lockDir, port, token, cleanDB, false); err != nil {
			t.Fatal(err)
		}
		wantRef := fmt.Sprintf("project_images: 127.0.0.1:%d/proj@%s", port, testImageDigest)
		_, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port: port,
			References: func(_ context.Context, path, registry string) ([]string, error) {
				if registry != "127.0.0.1:5216" {
					return nil, fmt.Errorf("unexpected registry %q", registry)
				}
				if path == dbPath {
					return []string{wantRef}, nil
				}
				return nil, nil
			},
			UndoPending: noUndoPending,
		})
		var refused *RetireRefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrRegistryStillReferenced) ||
			refused.Database != dbPath || !slices.Equal(refused.References, []string{wantRef}) ||
			!strings.Contains(err.Error(), dbPath) || !strings.Contains(err.Error(), wantRef) {
			t.Fatalf("err = %v, want ErrRegistryStillReferenced naming %s and %s", err, dbPath, wantRef)
		}
		assertNoCommand(t, runner.specs, "delete")
	})

	t.Run("canceled context before deletion aborts cleanly", func(t *testing.T) {
		t.Parallel()
		backend, runner, lockDir := registryRetireFixture(t, port, id, token, "running")
		dbPath := filepath.Join(lockDir, "live.db")
		if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := recordRegistryBuild(lockDir, port, token, dbPath, true); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		_, err := backend.retireRegistry(ctx, RetireOptions{
			Port: port,
			References: func(context.Context, string, string) ([]string, error) {
				cancel()
				return nil, nil
			},
			UndoPending: noUndoPending,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		assertNoCommand(t, runner.specs, "delete")
	})
}

func TestRetireRegistryStoppedDryRunAndGoneDatabase(t *testing.T) {
	t.Parallel()
	const port = 5216
	const id = "reg-stopped"
	const token = "owner-stopped"
	backend, runner, lockDir := registryRetireFixture(t, port, id, token, "stopped")
	memory := &fakeRegistryMemory{}
	backend.registryMemory = memory
	goneDB := filepath.Join(lockDir, "gone.db")
	cleanDB := filepath.Join(lockDir, "clean.db")
	if err := os.WriteFile(cleanDB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordRegistryBuild(lockDir, port, token, goneDB, true); err != nil {
		t.Fatal(err)
	}
	if err := recordRegistryBuild(lockDir, port, token, cleanDB, false); err != nil {
		t.Fatal(err)
	}

	// Dry run reports the verdict and deletes nothing.
	dry, err := backend.retireRegistry(t.Context(), RetireOptions{
		Port:        port,
		DryRun:      true,
		References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
		UndoPending: noUndoPending,
	})
	if err != nil {
		t.Fatalf("dry-run retireRegistry: %v", err)
	}
	if dry.ContainerID != id || !dry.DryRun || !slices.Equal(dry.GoneDatabases, []string{goneDB}) {
		t.Fatalf("dry-run result = %+v", dry)
	}
	assertNoCommand(t, runner.specs, "delete")
	assertNoCommand(t, runner.specs, "start")
	if len(memory.calls) != 0 {
		t.Fatalf("dry-run touched registry memory: %v", memory.calls)
	}

	// Real retirement deletes the stopped container without starting it,
	// reserves no memory, and removes the build record.
	res, err := backend.retireRegistry(t.Context(), RetireOptions{
		Port:        port,
		References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
		UndoPending: noUndoPending,
	})
	if err != nil {
		t.Fatalf("retireRegistry: %v", err)
	}
	if res.ContainerID != id || res.DryRun || !slices.Equal(res.GoneDatabases, []string{goneDB}) {
		t.Fatalf("result = %+v", res)
	}
	assertNoCommand(t, runner.specs, "start")
	if len(memory.calls) != 0 {
		t.Fatalf("retire touched registry memory: %v", memory.calls)
	}
	if !slices.ContainsFunc(runner.specs, func(spec commandSpec) bool {
		return slices.Equal(spec.Args, []string{"delete", "--force", id})
	}) {
		t.Fatal("retire did not delete the stopped container")
	}
	if _, err := os.Stat(registryBuildRecordPath(lockDir, port)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("build record still exists after retire (stat err = %v)", err)
	}
}

func TestRetireRegistryRebuildAfterRetireAndReturnToZeroAcrossPorts(t *testing.T) {
	t.Parallel()
	lockDir := t.TempDir()
	ports := []int{5220, 5221, 5222}

	type liveReg struct {
		id    string
		token string
		port  int
	}
	live := map[string]liveReg{}
	nextID := 0
	runner := &recordingRunner{run: func(spec commandSpec) (commandOutput, error) {
		switch {
		case slices.Equal(spec.Args, []string{"list", "--all", "--format", "json"}):
			var items []containerInspect
			for _, r := range live {
				var c containerInspect
				c.ID, c.Configuration.ID, c.Status.State = r.id, r.id, "running"
				items = append(items, c)
			}
			return containerListOutput(t, items...), nil
		case len(spec.Args) == 2 && spec.Args[0] == "inspect":
			r, ok := live[spec.Args[1]]
			if !ok {
				return commandOutput{bytes: []byte("Error: container not found: " + spec.Args[1])}, errors.New("exit status 1")
			}
			return containerInspectOutput(registryContainer(r.id, r.token, r.port)), nil
		case len(spec.Args) >= 1 && spec.Args[0] == "run":
			nextID++
			id := fmt.Sprintf("reg-%d", nextID)
			var cidPath, token string
			var port int
			for i := 0; i < len(spec.Args)-1; i++ {
				switch spec.Args[i] {
				case "--cidfile":
					cidPath = spec.Args[i+1]
				case "--label":
					if v, ok := strings.CutPrefix(spec.Args[i+1], ownershipLabel+"="); ok {
						token = v
					}
					if v, ok := strings.CutPrefix(spec.Args[i+1], registryPortLabel+"="); ok {
						port, _ = strconv.Atoi(v)
					}
				}
			}
			if err := os.WriteFile(cidPath, []byte(id+"\n"), 0o600); err != nil {
				return commandOutput{}, err
			}
			live[id] = liveReg{id: id, token: token, port: port}
			return commandOutput{}, nil
		case len(spec.Args) == 3 && spec.Args[0] == "delete":
			delete(live, spec.Args[2])
			return commandOutput{}, nil
		case slices.Equal(spec.Args, []string{"image", "inspect", registryImage}):
			return inspectOutputFor(registryImage, registryImageDigest), nil
		case len(spec.Args) == 3 && spec.Args[0] == "image" && spec.Args[1] == "inspect":
			return inspectOutputFor(spec.Args[2], testImageDigest), nil
		default:
			return commandOutput{}, nil
		}
	}}
	backend := appleBackend{
		containerPath:   "container",
		runner:          runner,
		registryLockDir: lockDir,
		probeRegistry: func(_ context.Context, url string) error {
			for _, r := range live {
				if url == fmt.Sprintf("http://127.0.0.1:%d/v2/", r.port) {
					return nil
				}
			}
			return errors.New("not running")
		},
		waitRegistry: func(context.Context, string) error { return nil },
	}

	buildOn := func(port int, dbPath string) {
		t.Helper()
		pub, err := backend.Publish(t.Context(), publishSpec{
			LocalRef: "project:local", Digest: testImageDigest,
			ImageName: "project", RefTag: "v1", LocalRegistryPort: port,
		})
		if err != nil {
			t.Fatalf("Publish(port=%d): %v", port, err)
		}
		if err := pub.recordBuild(dbPath); err != nil {
			_ = pub.release()
			t.Fatalf("recordBuild(port=%d): %v", port, err)
		}
		if err := pub.release(); err != nil {
			t.Fatalf("release(port=%d): %v", port, err)
		}
	}

	// Build across N ports, repeating on the first port to prove reuse and dedup.
	for _, port := range ports {
		db := filepath.Join(lockDir, fmt.Sprintf("db-%d.db", port))
		buildOn(port, db)
	}
	buildOn(ports[0], filepath.Join(lockDir, fmt.Sprintf("db-%d.db", ports[0])))
	if len(live) != len(ports) {
		t.Fatalf("live registries = %d, want %d", len(live), len(ports))
	}
	rec0, err := readRegistryBuildRecord(lockDir, ports[0])
	if err != nil || len(rec0.Databases) != 1 {
		t.Fatalf("port %d record after repeat = %+v, %v; want 1 unique database", ports[0], rec0, err)
	}

	// Retire every port to zero registries (none of the db files were created on disk).
	for _, port := range ports {
		res, err := backend.retireRegistry(t.Context(), RetireOptions{
			Port:        port,
			References:  func(context.Context, string, string) ([]string, error) { return nil, nil },
			UndoPending: noUndoPending,
		})
		if err != nil || res.ContainerID == "" {
			t.Fatalf("retire(port=%d) = %+v, %v; want deleted", port, res, err)
		}
	}
	if len(live) != 0 {
		t.Fatalf("live registries after retiring all ports = %d, want 0", len(live))
	}

	// A build on a retired port starts a fresh registry and writes a new record
	// naming the new owner, even if a stale record was left behind.
	if err := recordRegistryBuild(lockDir, ports[0], "stale-owner", filepath.Join(lockDir, "old.db"), true); err != nil {
		t.Fatal(err)
	}
	freshDB := filepath.Join(lockDir, "fresh.db")
	buildOn(ports[0], freshDB)
	if len(live) != 1 {
		t.Fatalf("live registries after post-retire build = %d, want 1", len(live))
	}
	var freshOwner string
	for _, r := range live {
		freshOwner = r.token
	}
	freshRec, err := readRegistryBuildRecord(lockDir, ports[0])
	if err != nil {
		t.Fatal(err)
	}
	if freshRec.Owner != freshOwner || !slices.Equal(freshRec.Databases, []string{freshDB}) {
		t.Fatalf("fresh record = %+v, want owner %q and [%s]", freshRec, freshOwner, freshDB)
	}
}
