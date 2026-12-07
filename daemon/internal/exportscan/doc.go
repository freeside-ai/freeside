// Package exportscan is the §5.4 export scan (ward's check-7 hook): the last
// gate between an agent's verified output and the gauntlet. It checks whether
// the output carries credential material and fails the handoff closed when it
// does, so no output reaches the importer unscanned.
//
// This is a high-signal pattern scan over the extracted export, not a proof of
// absence. It catches credentials copied or echoed into the workspace (the
// CLI's own auth store lives on a separate leased volume that never enters the
// export), but cannot catch material the agent encoded or split.
package exportscan
