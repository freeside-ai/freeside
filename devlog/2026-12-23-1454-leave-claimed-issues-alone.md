# Leave a Claimed Issue Alone

Work unit: #4852. Plan revision: 178.

The daemon now checks an issue for an active claim before it takes the issue,
and doesn't take one that a hand-run session, an open pull request, or another
daemon claim holds. This reverses the part of decision 9 of
`devlog/2026-11-12-1014-spec-comment-edit-in-place.md` that said the daemon
never reads claims and won't stop for one. The rest of that decision stands: a
daemon claim, once posted, still wins against any other claim.

## What Changed

Decision 9 relied on the hand-run session to notice the overlap and stop. That
only works once the daemon has posted its claim, and it hasn't built that yet
(#1433, #1434, and #1436 to #1439). Until then neither side could see the
other, so both could do the same work. After it, the session that started
first would still lose what it had done.

## Decisions

1. **Refuse, rather than accept and hold.** A held task would need a new hold
   reason in the API and the app, and a rule for what releases it. A refusal
   records nothing, so the same command works once the claim ends. Label
   intake already retries an unadmitted occurrence, so waiting costs nothing
   there. It isn't recorded as an intake refusal, because those are permanent.
2. **A failed read isn't "no claim".** The daemon refuses or waits when it
   can't read GitHub, when GitHub's answer is incomplete, or when the issue
   has more history than the read's bound. The cost is that an issue URL can't
   be submitted during a GitHub outage, and an issue past the bound can only
   be submitted as prose.
3. **An unreadable expiry holds the issue.** A counted author meant to claim
   it, and a person can fix or delete the comment.
4. **Accepted work goes on.** A claim posted after the daemon takes the issue
   stops nothing, including a later Start on a waiting card. A decided start
   can launch even after its issue closes, so holding it would need rules this
   change doesn't have, and could repeat work a hand-run pull request had just
   merged.
5. **Write permission counts as well as GitHub's author association.** GitHub
   reports a private organization member as `CONTRIBUTOR` to a reader outside
   the organization. An anonymous read of this repository showed the owner's
   own comments that way, and the App's token has no organization permission.
   With the association alone, no hand-run claim here might ever have counted,
   and nothing would have said so. The check asks GitHub for the permission of
   an author only when that author's text would otherwise hold the issue. The
   metadata permission the token already has covers it. A private member with
   only read access is still missed; seeing one would need a new App
   permission.
6. **`--replace` doesn't look past the replaced task's own pull request.** That
   pull request is open and closes the issue, so a new task would start beside
   it. The operator closes it first. This contract has no override.
7. **The race between the check and the write stays.** GitHub is read outside
   the store transaction, so a claim posted in between is missed. Holding the
   write lock across a network call would be worse.

## What an Outsider Can Do

Claims are untrusted text that anyone can post on a public issue, so the check
had to resist being used to stall work:

- Only an owner's, member's, or collaborator's comment or pull request counts,
  plus the project's own App by account ID.
- A pull request based in another repository is dropped. GitHub reports the
  author's association with the pull request's own repository, so a stranger
  is `OWNER` of a pull request in their own fork.
- The refusal builds its link from the repository and the comment's or pull
  request's number, and strips control characters from the holder's name, since
  both reach logs and clients.
- An outsider can still post enough to pass the read's bounds (1,000 comments
  or linked pull requests, or 16 MiB of one page, which some tens of
  maximum-length comments could reach), and the check then fails every time.
  That needs visible spam on one issue, and the owner can delete it, lock the
  issue, or submit the task as prose.

- A closing pull request that GitHub returns as null also fails the check. A
  private repository's pull request might appear that way to the App; none was
  found in a sample of issues read with a user's login. Skipping it would treat
  an incomplete answer as no claim.

Revisit when the daemon posts its own claims: a session and the daemon can
then see each other, and the remaining race could be closed by a reread.
