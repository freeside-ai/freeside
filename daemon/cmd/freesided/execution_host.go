package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordonhost"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runExecutionHostMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runExecutionHostCommand(ctx, args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided execution-host:", err)
		os.Exit(1)
	}
}

const executionHostRoute = "/execution-hosts"

// executionHostKeyscan is the ssh-keyscan add runs; tests replace it.
var executionHostKeyscan = cordonhost.SSHKeyscan

// keyscanHome is the HOME ssh-keyscan runs with. It reads no account file,
// and an empty directory gives it none to read.
const keyscanHome = "/var/empty"

// runExecutionHostCommand names, lists, and removes the hosts other than
// the daemon's own that run cordoned launches (#3625), and prints the
// daemon's SSH public key for the operator to install on each one. The
// daemon composes each named host's forward at its start, so a host named
// or removed while it runs takes effect at its next start.
func runExecutionHostCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("a subcommand is required: add, list, remove, or public-key")
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "add":
		return runExecutionHostAdd(ctx, args, rest, stdout, stderr)
	case "list":
		return runExecutionHostList(ctx, args, rest, stdout, stderr)
	case "remove":
		return runExecutionHostRemove(ctx, args, rest, stdout, stderr)
	case "public-key":
		return runExecutionHostPublicKey(ctx, rest, stdout, stderr)
	}
	return fmt.Errorf("unknown subcommand %q: want add, list, remove, or public-key", verb)
}

// executionHostAddResult reports the host add recorded and the fingerprint
// of the key it pinned, for the operator to compare with the host's own
// (`ssh-keygen -l -f /etc/ssh/ssh_host_ed25519_key.pub` on it).
type executionHostAddResult struct {
	Host               domain.ExecutionHost `json:"host"`
	HostKeyFingerprint string               `json:"host_key_fingerprint"`
}

// runExecutionHostAdd scans the host's ed25519 key and records the host
// with that key pinned, under a fresh id, as unreachable until the daemon's
// forward first reaches its launcher. The scan is trust on first use: a
// -host-key-fingerprint the operator read on the host turns it into a
// check, and a mismatch records nothing. A fresh id means a host removed
// and named again never reads the old one's conformance records as its own.
func runExecutionHostAdd(ctx context.Context, args, rest []string, stdout, stderr io.Writer) (err error) {
	var dbPath, name, address, account, fingerprint string
	flags := flag.NewFlagSet("freesided execution-host add", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&dbPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&name, "name", "", "the host's name, unique among execution hosts (required)")
	flags.StringVar(&address, "address", "", "the host's SSH address: host or host:port (required)")
	flags.StringVar(&account, "account", "", "the account on the host its runs execute as and the daemon reaches it as (required)")
	flags.StringVar(&fingerprint, "host-key-fingerprint", "",
		"the SHA256 fingerprint of the host's ed25519 key, read on the host; refuses a scanned key that differs")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	switch {
	case dbPath == "":
		return errors.New("-db is required")
	case name == "":
		return errors.New("-name is required")
	case address == "":
		return errors.New("-address is required")
	case account == "":
		return errors.New("-account is required")
	}
	if _, _, err := cordonhost.ParseAddress(address); err != nil {
		return err
	}
	if err := cordonhost.CheckAccount(account); err != nil {
		return err
	}
	handle, client, err := openCommandStore(ctx, dbPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, executionHostRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	key, err := cordonhost.ScanHostKey(ctx, executionHostKeyscan, keyscanHome, address)
	if err != nil {
		return err
	}
	scanned, err := cordonhost.Fingerprint(key)
	if err != nil {
		return err
	}
	if fingerprint != "" && fingerprint != scanned {
		return fmt.Errorf("%s offered a host key with fingerprint %s, not %s; nothing was recorded", address, scanned, fingerprint)
	}
	id, err := newExecutionHostID()
	if err != nil {
		return err
	}
	host := domain.ExecutionHost{
		ID: id, Name: name,
		RunAccount: domain.HostRunAccount{Name: &account},
		Reach:      &domain.HostReach{Address: address, HostKey: key},
		Conditions: []domain.HostObservedCondition{
			{Condition: domain.ExecutionHostUnreachable, Since: time.Now().UTC()},
		},
	}
	if err := handle.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(ctx, host)
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(executionHostAddResult{Host: host, HostKeyFingerprint: scanned}); err != nil {
		return fmt.Errorf("write execution host: %w", err)
	}
	return nil
}

// newExecutionHostID mints a host id: short, because it names the forward's
// socket and a Unix socket's path is limited, and a valid HostKeyAlias.
func newExecutionHostID() (domain.ExecutionHostID, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("mint execution host id: %w", err)
	}
	return domain.ExecutionHostID("h" + hex.EncodeToString(b[:])), nil
}

// runExecutionHostList prints every execution host, the daemon's own
// included. A record holds no secret: the pinned key is the host's public
// key.
func runExecutionHostList(ctx context.Context, args, rest []string, stdout, stderr io.Writer) (err error) {
	var dbPath string
	flags := flag.NewFlagSet("freesided execution-host list", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&dbPath, "db", "", "existing SQLite database path (required)")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	switch {
	case flags.NArg() != 0:
		return errors.New("unexpected positional arguments")
	case dbPath == "":
		return errors.New("-db is required")
	}
	handle, client, err := openCommandStore(ctx, dbPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, executionHostRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	var hosts []domain.ExecutionHost
	if err := handle.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		hosts, err = tx.ListExecutionHosts(ctx)
		return err
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(hosts); err != nil {
		return fmt.Errorf("write execution hosts: %w", err)
	}
	return nil
}

// runExecutionHostRemove removes the named host. The store refuses the
// daemon's own host and a host that holds a launch, whose run only that
// host's launcher can recover.
func runExecutionHostRemove(ctx context.Context, args, rest []string, stdout, stderr io.Writer) (err error) {
	var dbPath, name string
	flags := flag.NewFlagSet("freesided execution-host remove", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&dbPath, "db", "", "existing SQLite database path (required)")
	flags.StringVar(&name, "name", "", "the host's name (required)")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	switch {
	case flags.NArg() != 0:
		return errors.New("unexpected positional arguments")
	case dbPath == "":
		return errors.New("-db is required")
	case name == "":
		return errors.New("-name is required")
	}
	handle, client, err := openCommandStore(ctx, dbPath, store.Options{}, storeExisting)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	if client != nil {
		return callCommand(ctx, client, executionHostRoute, args, stdout)
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	var removed domain.ExecutionHostID
	if err := handle.store.Write(ctx, func(tx *store.WriteTx) error {
		hosts, err := tx.ListExecutionHosts(ctx)
		if err != nil {
			return err
		}
		for _, host := range hosts {
			if host.Name == name {
				removed = host.ID
				return tx.RemoveExecutionHost(ctx, host.ID)
			}
		}
		return fmt.Errorf("execution host named %q: %w", name, store.ErrNotFound)
	}); err != nil {
		return err
	}
	if err := json.NewEncoder(stdout).Encode(map[string]domain.ExecutionHostID{"removed": removed}); err != nil {
		return fmt.Errorf("write removed execution host: %w", err)
	}
	return nil
}

// runExecutionHostPublicKey prints the daemon's SSH public key, making the
// key under the daemon's state directory first if it has none. It reads no
// database and runs in this process, as the daemon's account: the private
// key stays in the state directory and never crosses the control socket.
func runExecutionHostPublicKey(ctx context.Context, rest []string, stdout, stderr io.Writer) error {
	var stateDir string
	flags := flag.NewFlagSet("freesided execution-host public-key", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&stateDir, "state-dir", "", "the daemon's -state-dir (required)")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if stateDir == "" {
		return errors.New("-state-dir is required")
	}
	public, err := daemoncompose.DaemonPublicKey(ctx, stateDir)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(stdout, public); err != nil {
		return err
	}
	// The line alone goes to stdout, so it can be piped; where it goes is
	// the fleet repository's to install.
	_, err = fmt.Fprintln(stderr, "install this line in each named host's root-owned /etc/ssh/authorized_keys/<account>")
	return err
}
