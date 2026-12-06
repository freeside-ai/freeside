// Package claude adapts the provider-neutral stage driver to the pinned Claude
// CLI. It owns provider-specific prompt rendering, run and workspace identity,
// credential-volume resolution, and ward handoff construction while preserving
// the existing Config, New, Driver, replay, and sentinel surface.
//
// A conformance launch's credential volumes resolve the generation selected
// for that invocation, independently of any legacy identity binding. The
// trusted export normalizes source paths away, so the conformance judge
// recognizes the run's summary by its media type and the label the production
// launcher writes only for the summary evidence path.
package claude
