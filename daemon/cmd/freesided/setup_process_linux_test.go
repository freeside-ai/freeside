//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

func processCommandLine(pid int) (string, error) {
	path := fmt.Sprintf("/proc/%d/cmdline", pid)
	deadline := time.Now().Add(5 * time.Second)
	for {
		body, err := os.ReadFile(path) //nolint:gosec // G703: the path is fixed apart from the caller's child PID.
		if err != nil {
			return "", err
		}
		if len(body) > 0 || time.Now().After(deadline) {
			return strings.Join(strings.Split(strings.TrimSuffix(string(body), "\x00"), "\x00"), " "), nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}
