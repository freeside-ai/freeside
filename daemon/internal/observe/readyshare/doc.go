// Package readyshare reports how many tasks reached a ready pull request
// without raising any attention item, and which items the others raised
// first, by type and interruption class (issue #3406). Its ranking shows which
// recurring items to make autonomous next.
//
// It is pure: the operator command reads the stored items through the store
// and hands them here, and nothing in this package reaches the store. The
// report is advisory (Tier C) and grants nothing.
package readyshare
