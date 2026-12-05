// Package publicationtext screens publication prose before inference audit
// storage and again when the engine reconstructs an authored artifact.
//
// GitHub renders the lines inside a fenced code block as code: it autolinks
// nothing there, and a close keyword inside a fence closes nothing. This
// package holds the one fence definition both the authored-prose renderer and
// the publisher use.
package publicationtext
