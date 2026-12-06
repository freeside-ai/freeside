package main

import (
	"flag"
	"net"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
)

func macverifyExecutorFlags(flags *flag.FlagSet) func(listen string) daemoncompose.MacverifyExecutorConfig {
	root := flags.String("macverify-root", "",
		"root of the installed macOS verification executor; empty (default) configures none, so macos_host recipe commands fail")
	slots := flags.String("macverify-slots", "fvslot1,fvslot2",
		"comma-separated slot account names the executor install created")
	xcodeBuild := flags.String("macverify-xcode-build", "",
		"Xcode build number (xcodebuild -version) the executor's commands run under; required with -macverify-root")
	swift := flags.String("macverify-swift", "",
		"swiftlang- token (swift --version) the executor's commands run under; required with -macverify-root")
	portBase := flags.Int("macverify-port-base", macverify.DefaultPortBase,
		"first reserved port the executor install wrote to ports.conf (its -port-base)")
	return func(listen string) daemoncompose.MacverifyExecutorConfig {
		return daemoncompose.MacverifyExecutorConfig{
			Root: *root, Slots: engine.SplitNonEmpty(*slots), XcodeBuild: *xcodeBuild, Swift: *swift,
			PortBase: *portBase, ListenPort: listenPort(listen),
		}
	}
}

func listenPort(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return 0
	}
	return n
}

type deputyMacverify = domain.MacosVerificationSettings

func validateDeputyMacverify(section *deputyMacverify) error {
	if section == nil {
		return nil
	}
	return section.Validate()
}
