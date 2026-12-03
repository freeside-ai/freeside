//go:build darwin

package cordon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/commitplancheck"
)

// fakeAgentArg makes the test binary the fake agent CLI a darwin test
// launches: the launch runs os.Executable() under the rule file with this as
// its first argument.
const fakeAgentArg = "cordon-fake-agent"

func TestMain(m *testing.M) {
	// First, so the daemon stand-in below builds its backend with it too.
	askNoPrograms()
	args := os.Args[1:]
	if len(args) > 0 {
		if verb, ok := testVerbs[args[0]]; ok {
			os.Exit(verb(args[1:]))
		}
	}
	// A launch's supervisor runs from the daemon's executable, which in a
	// test is this binary.
	if len(args) >= len(superviseVerb) && slices.Equal(args[:len(superviseVerb)], superviseVerb) {
		os.Exit(RunSupervisor(args[len(superviseVerb):]))
	}
	if len(args) >= len(disclaimVerb) && slices.Equal(args[:len(disclaimVerb)], disclaimVerb) {
		os.Exit(RunDisclaimed(args[len(disclaimVerb):], os.Stderr))
	}
	// A launch's freeside-commit-plan shim execs this binary with "commit-plan".
	if len(args) > 0 && args[0] == "commit-plan" {
		os.Exit(commitplancheck.Run(context.Background(), args[1:], os.Stdout, os.Stderr))
	}
	// A launch passes the CLI's fixed settings and input format first
	// (agentArgs).
	if fixed := agentArgs(nil); len(args) >= len(fixed) && slices.Equal(args[:len(fixed)], fixed) {
		args = args[len(fixed):]
	}
	// A desktop class's suite runs this binary as its stand-in.
	if len(args) >= len(standInVerb) && slices.Equal(args[:len(standInVerb)], standInVerb) {
		os.Exit(RunStandIn(args[len(standInVerb):], os.Stdin))
	}
	// A probe launch runs the staged copy of this binary as the daemon.
	if len(args) > len(probeVerb) && slices.Equal(args[:len(probeVerb)], probeVerb) {
		probeDesktopActions = newLaunchedActions()
		probeReachActions = &landingReach{refuse: true}
		os.Exit(RunProbe(args[len(probeVerb):], os.Stdout))
	}
	if len(args) > 0 && args[0] == fakeAgentArg {
		os.Exit(fakeAgent(args[1:]))
	}
	if (len(args) == 3 || len(args) == 4 && args[3] == "check") && args[0] == daemonStandInArg {
		os.Exit(daemonStandIn(args[1], args[2], len(args) == 4))
	}
	os.Exit(m.Run())
}

// fakeAgent is the agent CLI's stand-in.
//
//	exit CODE WORDS  print WORDS, if any, then exit with CODE
//	write FILE LINE  write LINE to ./FILE, print it, and exit 0
//	idle             sleep until killed (a stand-in outside a launch)
//	env              print the environment, one variable a line
//	token            read the descriptor CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR
//	                 names to end of file and print its length and SHA-256,
//	                 never its bytes; then print the first message on stdin
//	witness          print each argument and each environment variable,
//	                 one a line, then do what token does
//	probe [file]     run each probe line, from ./probes with file and the
//	                 first message on stdin otherwise; print ok or FAIL
//	fd3              print whether descriptor 3 is a pipe and the value of
//	                 CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR
//	steer            print each message on stdin as "got TEXT", and after
//	                 one whose text is "end turn" a result record; print eof
//	                 once stdin closes and exit 0
//	hop              start a chain of processes that each fork the next and
//	                 exit at once, appending to ./hops as it goes; exit
//	spawn THEN       write its own pid to ./agent.pid, start three detached
//	                 children, write their pids to ./pids, then THEN: exit,
//	                 chatter (print until killed), silent (print nothing
//	                 until killed), or release [CODE] (print until
//	                 ./release exists, then exit CODE, or 0)
func fakeAgent(args []string) int {
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "exit":
		code, _ := strconv.Atoi(args[1])
		if len(args) > 2 {
			fmt.Println(strings.Join(args[2:], " "))
		}
		return code
	case "write":
		if err := os.WriteFile(args[1], []byte(args[2]+"\n"), 0o600); err != nil { //nolint:gosec // G703: a test's own argument, in the run's worktree
			fmt.Println("FAIL write:", err)
			return 1
		}
		fmt.Println(args[2])
		return 0
	case "exec":
		cmd := exec.Command(args[1], args[2:]...) //nolint:gosec // G204: test fake agent invokes the command named by its own test
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return exitErr.ExitCode()
			}
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return 0
	case "desktop":
		return useDesktop([]byte(args[1]))
	case "idle":
		select {}
	case "env":
		for _, kv := range os.Environ() {
			fmt.Println(kv)
		}
		return 0
	case "token":
		return readToken()
	case "witness":
		for _, arg := range os.Args {
			fmt.Println("arg", arg)
		}
		for _, kv := range os.Environ() {
			fmt.Println("env", kv)
		}
		return readToken()
	case "probe":
		if len(args) > 1 && args[1] == "file" {
			// A check's stdin is /dev/null, so its seeder writes the lines.
			lines, err := os.Open("probes")
			if err != nil {
				fmt.Println("FAIL probes:", err)
				return 1
			}
			defer func() { _ = lines.Close() }()
			return runProbes(lines)
		}
		_, lines, err := readFrame(bufio.NewReader(os.Stdin))
		if err != nil {
			fmt.Println("FAIL stdin read:", err)
			return 1
		}
		return runProbes(strings.NewReader(lines))
	case "fd3":
		var st syscall.Stat_t
		pipe := syscall.Fstat(tokenFD, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO
		fmt.Printf("fd3 pipe %v\ntoken-env %q\n", pipe, os.Getenv("CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR"))
		return 0
	case "steer":
		return steer()
	case "hop":
		if err := startHopChain(); err != nil {
			fmt.Println("FAIL hop:", err)
			return 1
		}
		return 0
	case "spawn":
		if err := writeByRename("agent.pid", fmt.Sprintf("%d\n", os.Getpid())); err != nil {
			fmt.Println("FAIL agent.pid:", err)
			return 1
		}
		if err := spawnSurvivors(); err != nil {
			fmt.Println("FAIL spawn:", err)
			return 1
		}
		switch args[1] {
		case "chatter":
			for {
				fmt.Println("working")
				time.Sleep(100 * time.Millisecond)
			}
		case "silent":
			select {}
		case "release":
			for {
				if _, err := os.Stat("release"); err == nil {
					code := 0
					if len(args) > 2 {
						code, _ = strconv.Atoi(args[2])
					}
					return code
				}
				fmt.Println("working")
				time.Sleep(100 * time.Millisecond)
			}
		}
		return 0
	}
	return 2
}

// readToken reads the token the way the CLI does: the named descriptor, to
// end of file. A write end left open anywhere would hang it until the stall
// limit ends the launch.
func readToken() int {
	fd, err := strconv.Atoi(os.Getenv("CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR"))
	if err != nil {
		fmt.Println("FAIL token descriptor:", err)
		return 1
	}
	token, err := io.ReadAll(os.NewFile(uintptr(fd), "token"))
	if err != nil {
		fmt.Println("FAIL token read:", err)
		return 1
	}
	_, prompt, err := readFrame(bufio.NewReader(os.Stdin))
	if err != nil {
		fmt.Println("FAIL stdin read:", err)
		return 1
	}
	fmt.Printf("token %d %x\nstdin %q\n", len(token), sha256.Sum256(token), prompt)
	return 0
}

// steer stands in for a CLI that runs every message it reads. Its result
// record puts "type" after another member, as the CLI's does.
func steer() int {
	in := bufio.NewReader(os.Stdin)
	for {
		_, text, err := readFrame(in)
		if errors.Is(err, io.EOF) {
			fmt.Println("eof")
			return 0
		}
		if err != nil {
			fmt.Println("FAIL stdin read:", err)
			return 1
		}
		fmt.Printf("got %q\n", text)
		if text == "end turn" {
			fmt.Println(`{"subtype":"success","type":"result","is_error":false}`)
		}
	}
}

// spawnSurvivors starts the three children #3463 found outlive a CLI: one
// under nohup in the agent's group, one double-forked out of its parent, and
// one that called setsid and so left the group and the session.
func spawnSurvivors() error {
	nohup := exec.Command("/usr/bin/nohup", "/bin/sleep", "600")
	if err := nohup.Start(); err != nil {
		return err
	}
	out, err := exec.Command("/bin/sh", "-c", "/bin/sleep 600 >/dev/null 2>&1 & echo $!").Output()
	if err != nil {
		return err
	}
	doubleFork := strings.TrimSpace(string(out))
	setsid := exec.Command("/bin/sleep", "600")
	setsid.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := setsid.Start(); err != nil {
		return err
	}
	return writeByRename("pids", fmt.Sprintf("%d\n%s\n%d\n", nohup.Process.Pid, doubleFork, setsid.Process.Pid))
}

// writeByRename writes body to name through a rename: a test acts once
// name appears, and a kill between creating and writing it would leave it
// empty.
func writeByRename(name, body string) error {
	if err := os.WriteFile(name+".tmp", []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

// startHopChain starts a process that is never alive for long: each link
// forks the next and exits at once, so one link, briefly two, runs at a
// time. perl forks without exec, a few hundred microseconds a link; every
// 200 links one appends its pid to ./hops, so a test can see it run.
func startHopChain() error {
	const chain = `for (my $n = 0; ; $n++) { exit 0 if fork; ` +
		`if ($n % 200 == 0) { open(my $f, ">>", "hops") or die; print $f "$$\n"; close $f } }`
	return exec.Command("/usr/bin/perl", "-e", chain).Run()
}

// runProbes reads tab-separated probe lines, "deny|allow|any KIND ARG...",
// and prints "ok LINE" when the outcome matches or "FAIL LINE: DETAIL" when
// it doesn't. "any" is for a probe whose effect the test checks itself.
func runProbes(lines io.Reader) int {
	status := 0
	scanner := bufio.NewScanner(lines)
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			continue
		}
		err := fakeProbe(fields[1], fields[2:])
		switch {
		case fields[0] == "allow" && err == nil, fields[0] == "deny" && errors.Is(err, errDenied), fields[0] == "any":
			fmt.Println("ok", line)
		default:
			fmt.Printf("FAIL %s: %v\n", line, err)
			status = 1
		}
	}
	return status
}

// errDenied marks a probe the rules refused, as opposed to one that failed
// for another reason, so a missing stand-in never reads as a denial.
var errDenied = errors.New("denied")

func fakeProbe(kind string, args []string) error {
	switch kind {
	case "read":
		_, err := os.ReadFile(args[0])
		return denial(err)
	case "write":
		return denial(os.WriteFile(args[0], []byte("x"), 0o600))
	case "rename":
		return denial(os.Rename(args[0], args[1]))
	case "selfsocket":
		// A socket the launch serves and dials in its own TMPDIR.
		path := filepath.Join(os.Getenv("TMPDIR"), "s.sock")
		ln, err := net.Listen("unix", path)
		if err != nil {
			return err
		}
		defer func() { _ = ln.Close() }()
		conn, err := net.Dial("unix", path) //nolint:gosec // G704: the launch's own socket in its TMPDIR
		if err == nil {
			_ = conn.Close()
		}
		return denial(err)
	case "launchd":
		// A launchd job runs outside the rules; job-creation refuses it.
		return commandDenial(exec.Command("/bin/launchctl", "submit", "-l", args[0], "--", "/usr/bin/true")) //nolint:gosec // G204: launchctl with the test's own job label
	case "signal":
		pid, err := strconv.Atoi(args[0])
		if err != nil {
			return err
		}
		return denial(syscall.Kill(pid, syscall.SIGCONT))
	case "signal-child":
		child := exec.Command("/bin/sleep", "600")
		if err := child.Start(); err != nil {
			return err
		}
		defer func() { _ = child.Wait() }()
		return denial(child.Process.Signal(syscall.SIGKILL))
	case "attach":
		// vmmap reads another process's memory through its task port.
		return commandDenial(exec.Command("/usr/bin/vmmap", "-summary", args[0])) //nolint:gosec // G204: vmmap on the test's stand-in pid
	case "connect":
		conn, err := net.Dial("unix", args[0])
		if err == nil {
			_ = conn.Close()
		}
		return denial(err)
	case "bind":
		ln, err := net.Listen("tcp", "127.0.0.1:"+args[0])
		if err == nil {
			_ = ln.Close()
		}
		return denial(err)
	case "defaults":
		return commandDenial(exec.Command("/usr/bin/defaults", "write", "-g", args[0], "-string", "planted")) //nolint:gosec // G204: the test's own preference key
	case "run":
		return commandDenial(exec.Command(args[0], args[1:]...)) //nolint:gosec // G204: a command the live test names
	case "gobuild":
		cmd := exec.Command("go", "build", "-o", "built", ".")
		cmd.Dir = args[0]
		cmd.Env = append(os.Environ(), "GOCACHE="+args[1], "GOPATH="+filepath.Join(os.Getenv("TMPDIR"), "gopath"),
			"GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build: %w: %s", err, out)
		}
		return nil
	case "mise":
		root := filepath.Join(os.Getenv("TMPDIR"), "mise")
		project := filepath.Join(root, "project")
		return miseInstall(args[0], project, append(os.Environ(), isolatedMiseEnv(root, project)...))
	case "mise-worktree":
		project, err := os.Getwd()
		if err != nil {
			return err
		}
		env := append(os.Environ(), sharedMiseEnv(args[1])...)
		if len(args) > 2 && args[2] == "offline" {
			env = append(env, "MISE_OFFLINE=1")
		}
		return miseInstall(args[0], project, env)
	}
	return fmt.Errorf("unknown probe %q", kind)
}

// miseTool is the tool the mise probe installs, the one the shared-host
// spike installed (#3596).
const miseTool, miseToolVersion = "jq", "1.7.1"

// sharedMiseEnv points mise's data, cache, and config directories under
// root: the directories later runs share, kept out of the owner's real
// installs, with the owner's global config left out of the install. mise's
// state directory, which holds its trust, is left to the environment.
func sharedMiseEnv(root string) []string {
	return []string{
		"MISE_DATA_DIR=" + filepath.Join(root, "data"), "MISE_CACHE_DIR=" + filepath.Join(root, "cache"),
		"MISE_CONFIG_DIR=" + filepath.Join(root, "config"),
	}
}

// isolatedMiseEnv puts all of mise's directories under root and trusts
// project from the environment, so a mise install leaves nothing in the
// real home.
func isolatedMiseEnv(root, project string) []string {
	return append(sharedMiseEnv(root), "MISE_STATE_DIR="+filepath.Join(root, "state"), "MISE_TRUSTED_CONFIG_PATHS="+project)
}

// miseInstall writes a mise.toml naming miseTool into project, then installs
// the tool with mise and runs it there under env.
func miseInstall(mise, project string, env []string) error {
	if err := os.MkdirAll(project, 0o700); err != nil { //nolint:gosec // G703: the launch's TMPDIR or worktree, or the test's temporary directory
		return err
	}
	config := fmt.Sprintf("[tools]\n%s = %q\n", miseTool, miseToolVersion)
	if err := os.WriteFile(filepath.Join(project, "mise.toml"), []byte(config), 0o600); err != nil { //nolint:gosec // G703: the launch's TMPDIR or worktree, or the test's temporary directory
		return err
	}
	run := func(args ...string) ([]byte, error) {
		cmd := exec.Command(mise, args...) //nolint:gosec // G204: the mise the test found, with fixed arguments
		cmd.Dir, cmd.Env = project, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("mise %s: %w: %s", strings.Join(args, " "), err, out)
		}
		return out, nil
	}
	if _, err := run("install"); err != nil {
		return err
	}
	out, err := run("exec", "--", miseTool, "--version")
	if err != nil {
		return err
	}
	if !strings.Contains(string(out), miseToolVersion) {
		return fmt.Errorf("%s --version printed %q, want %s", miseTool, out, miseToolVersion)
	}
	return nil
}

func denial(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("%w: %w", errDenied, err)
	}
	return err
}

// commandDenial reads a command's failure as a denial. The test runs each
// such probe unconfined first, so a command that fails everywhere is
// reported rather than counted.
func commandDenial(cmd *exec.Cmd) error {
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %w: %s", errDenied, err, strings.TrimSpace(string(out)))
	}
	return nil
}
