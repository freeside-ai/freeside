// Package pathfold centralizes the daemon's case, normalization, and
// filesystem-alias decisions for repository paths. It is a neutral leaf so
// import and verification trust boundaries cannot drift apart.
//
// The code points NormalizeAliases strips are git's protectHFS set, the ones
// HFS+ filename comparison ignores.
package pathfold
