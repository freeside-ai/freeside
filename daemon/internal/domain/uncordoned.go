package domain

// UncordonedClass returns the class a cordoned writer launch runs under when
// its project turns on the Simulator setting, the desktop-control setting, or
// both (§5.7, "Seeing its own work is standard"). It reports false when both
// are off: the launch stays cordoned. There is one class per combination, so
// a host's proof, the class ceiling, and the unattended minimum are each exact
// for what the run may do.
func UncordonedClass(simulator, desktopControl bool) (RunnerBackendClass, bool) {
	switch {
	case simulator && desktopControl:
		return BackendUncordonedSimulatorDesktopHostProcess, true
	case simulator:
		return BackendUncordonedSimulatorHostProcess, true
	case desktopControl:
		return BackendUncordonedDesktopHostProcess, true
	}
	return "", false
}

// Uncordoned reports whether c is one of the uncordoned classes.
func (c RunnerBackendClass) Uncordoned() bool {
	switch c {
	case BackendUncordonedSimulatorHostProcess, BackendUncordonedDesktopHostProcess,
		BackendUncordonedSimulatorDesktopHostProcess:
		return true
	case BackendFreshVMReadOnlyVolumeHandoff, BackendCredentialFreeHostVerification,
		BackendCordonedHostProcess:
	}
	return false
}

// RunsUnderCordon reports whether c's launch runs as host processes under the
// cordon's supervisor: the cordoned class and each uncordoned one. An
// uncordoned run keeps every denial its settings don't lift, so it shares the
// cordoned run's launch path, egress, host count, and run-end proof; only its
// rule file and its proof differ.
func (c RunnerBackendClass) RunsUnderCordon() bool {
	return c == BackendCordonedHostProcess || c.Uncordoned()
}

// NeedsSimulator reports whether c's run may use the Simulator.
func (c RunnerBackendClass) NeedsSimulator() bool {
	return c == BackendUncordonedSimulatorHostProcess || c == BackendUncordonedSimulatorDesktopHostProcess
}

// NeedsDesktopControl reports whether c's run may control the desktop.
func (c RunnerBackendClass) NeedsDesktopControl() bool {
	return c == BackendUncordonedDesktopHostProcess || c == BackendUncordonedSimulatorDesktopHostProcess
}

// UncordonedCapabilities returns an uncordoned class's capabilities, which
// are both its ceiling and its unattended minimum, as a fresh snapshot the
// caller may keep: every cordoned denial its settings don't lift. A Simulator
// class swaps the cordoned launch denial for the one that says nothing about
// a Simulator device. The desktop class keeps the cordoned four, because no
// capability names screen capture or input yet (#3602). It returns nil for a
// class that isn't uncordoned.
func UncordonedCapabilities(class RunnerBackendClass) CapabilitySnapshot {
	switch class {
	case BackendUncordonedSimulatorHostProcess, BackendUncordonedSimulatorDesktopHostProcess:
		return NewCapabilitySnapshot(
			CapCordonedSecretDenial,
			CapCordonedLaunchDenialOutsideSimulator,
			CapCordonedDaemonProtection,
			CapCordonedRunEndProof,
		)
	case BackendUncordonedDesktopHostProcess:
		return CordonedCapabilities()
	case BackendFreshVMReadOnlyVolumeHandoff, BackendCredentialFreeHostVerification,
		BackendCordonedHostProcess:
	}
	return nil
}
