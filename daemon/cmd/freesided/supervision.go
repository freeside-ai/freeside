package main

import (
	"runtime/debug"
)

var (
	version       string
	launcherBuild string
)

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "devel"
}

func launcherBuildName() string {
	if launcherBuild != "" {
		return launcherBuild
	}
	return buildVersion()
}
