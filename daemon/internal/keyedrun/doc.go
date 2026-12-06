// Package keyedrun runs work for each key in its own goroutine, at most one
// run per key at a time, so one key's slow network call never delays
// another key's work (#3215). The daemon's GitHub-facing passes key their
// items by project: a project names one repository, so a stalled repository
// holds up only its own items.
package keyedrun
