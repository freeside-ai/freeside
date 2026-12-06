package domain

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

func (c RunnerBackendClass) RunsUnderCordon() bool {
	return c == BackendCordonedHostProcess || c.Uncordoned()
}

func (c RunnerBackendClass) NeedsSimulator() bool {
	return c == BackendUncordonedSimulatorHostProcess || c == BackendUncordonedSimulatorDesktopHostProcess
}

func (c RunnerBackendClass) NeedsDesktopControl() bool {
	return c == BackendUncordonedDesktopHostProcess || c == BackendUncordonedSimulatorDesktopHostProcess
}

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
