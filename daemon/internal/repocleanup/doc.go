// Package repocleanup decides what one verified merge still owes its
// repository: child pull requests to retarget, a merged branch to remove, and
// trackers to refresh. It holds only decisions. It makes no request and reads
// no store, so a caller gathers the facts, records every effect in the store,
// and sends it through the automation controller.
//
// A Policy is the operator's file, addressed by the digest that the signed
// consent and every pinned grant carry. It can narrow what a grant allows and
// never widens it. Repository prose, issue text, and agent output never reach
// a Policy.
//
// Ready means the policy and the facts allow the effect. Kept and Unneeded
// are final decisions to leave something alone. Waiting facts can still
// arrive. Held means that they conflict or that the policy's wait ran out,
// and a person has to look.
package repocleanup
