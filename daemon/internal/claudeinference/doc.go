// Package claudeinference adapts the existing Claude subscription CLI to the
// tool-free daemon inference interface. Execution capability stays here, outside
// the inference contract, and cannot be selected by a Request or model output.
// A Request names only the model and effort its admitted agent's launch passes.
// Three more launches take no Request: Probe checks a lineup line,
// ProbeCredential a setup token, and Initialize lists the models the CLI
// offers. Each runs under the containment a judgment call gets.
//
// Each call runs a private copy of the pinned executable. Native Claude 2.1.347
// and later is a signed app bundle, and macOS won't run a copy of its
// executable without Contents/Info.plist and
// Contents/_CodeSignature/CodeResources in place, so the copy keeps the
// bundle's shape and those two files. An exec with Info.plist alone in place
// can hang, so both files are written before the executable first runs.
//
// Two facts about systems outside this package hold up the credential
// handoff. os.Pipe sets close-on-exec on both ends, so only the child that
// receives the read end in ExtraFiles inherits the setup token. The CLI's
// JSON result names the model that answered in modelUsage but reports no
// serving operator, so the driver records none.
package claudeinference
