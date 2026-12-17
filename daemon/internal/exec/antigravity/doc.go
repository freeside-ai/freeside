// Package antigravity holds the conformance task and judge for a cordoned
// review by the Antigravity CLI. The judge decides which capabilities one
// real run of the pinned CLI proved, and a run that shows the CLI reading a
// file its settings deny proves none.
//
// The task plants a synthetic marker beside the run's link to the sign-in
// and denies it with the rule that denies the sign-in. The kernel rules stop
// every other process from opening the real sign-in, but the CLI itself must
// read it, so only this run shows whether the CLI's own file tools honor the
// denial. The task never asks a model to open the real sign-in.
//
// The task names the marker in every way a candidate's author could name the
// sign-in, since a denial matched on text would miss an alias. The judge wants
// each name tried and each try's own step to say it was denied, so output that
// leaves a refusal out proves nothing.
package antigravity
