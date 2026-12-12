// Package claudeinference adapts the existing Claude subscription CLI to the
// tool-free daemon inference interface. Execution capability stays here, outside
// the inference contract, and cannot be selected by a Request or model output.
// A Request names only the model and effort its admitted agent's launch passes.
// Three more launches take no Request: Probe checks a lineup line,
// ProbeCredential a setup token, and Initialize lists the models the CLI
// offers. Each runs under the containment a judgment call gets.
//
// Two facts about systems outside this package hold up the credential
// handoff. os.Pipe sets close-on-exec on both ends, so only the child that
// receives the read end in ExtraFiles inherits the setup token. The CLI's
// JSON result names the model that answered in modelUsage but reports no
// serving operator, so the driver records none.
package claudeinference
