// Package wardstore composes ward's persistence ports with the authoritative
// SQLite store. It is deliberately separate from both packages: ward owns the
// runner contract, store owns durable state, and this boundary owns only the
// transaction wrappers and vocabulary mapping between them.
package wardstore
