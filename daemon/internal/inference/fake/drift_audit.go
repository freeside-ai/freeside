package fake

const (
	DriftAuditFindingID = "finding-1"

	DriftAuditConverged = `{"verdict":"converged","confidence":"high","reversals":[],"explanation":"the change matches the approved specification"}`

	DriftAuditOverHardened = `{"verdict":"over_hardened","confidence":"high","reversals":[{"finding_id":"finding-1","undo":"remove the retry wrapper around the config read","rationale":"the specification reads the config once at start"}],"explanation":"review added defensive work the specification does not need"}`

	DriftAuditStuck = `{"verdict":"stuck","confidence":"medium","reversals":[],"explanation":"rounds keep producing findings and the change converges neither way"}`

	DriftAuditMalformed = `{"verdict":"converged","confidence":"high","reversals":[],"explanation":"fine","route":"auto"}`

	DriftAuditUnknownFinding = `{"verdict":"over_hardened","confidence":"high","reversals":[{"finding_id":"finding-unknown","undo":"remove the guard","rationale":"the specification does not need it"}],"explanation":"review added defensive work the specification does not need"}`
)
