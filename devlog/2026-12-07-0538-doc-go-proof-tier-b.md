# Allow Proven `doc.go` Package-Doc Edits at Tier B

## Bottom Line

The owner chose, on 2026-12-07 (#4295), to allow pure `doc.go` package-doc
edits on Tier A paths and in shared contract packages to run at Tier B
without `kind:contract`, backed by an opt-in `--allow-package-doc` flag on
`freeside-comment-proof` (`gocomment.CompareWithOptions` with
`CompareOptions{AllowPackageDoc: true}`). Default `freeside-comment-proof`
and `gocomment.Strip` stay unchanged so comment-strip PRs still cannot
remove a package doc. The rule lives in `AGENTS.md` under Code Comments,
Assurance Tiers (Classification), and Coordination (Contract Changes).

## Evidence

Measured at `1c29a72f5` across `daemon/`:

- All 82 `daemon/**/doc.go` files hold only comments and `package <name>`.
- Default `gocomment.Compare` treats a `doc.go` file's package doc as a
  whole-group survivor so comment-strip units cannot silently drop package
  documentation. Because of that rule, editing prose in a Tier A or
  shared-package `doc.go` failed `freeside-comment-proof` and triggered
  full Tier A and `kind:contract` gates even though no compiled tokens or
  tool directives changed.
- Under `CompareOptions{AllowPackageDoc: true}`, `doc.go`'s `file.Doc` is
  not added as a whole-group survivor, so its lines fall through to the
  per-comment survivor checks. Prose edits pass, while every compiled
  token, tool directive (including directives and `#nosec` groups inside
  `doc.go`'s package doc), cgo preamble, generated-file marker, carriage
  return, and non-`M` or non-`.go` file status check still fails.

## Owner Decision

- **Opt-in proof flag:** `freeside-comment-proof --allow-package-doc`
  proves that a change touched only non-directive comments and `doc.go`
  package-doc prose, with zero compiled token or tool-directive changes.
- **Tier B and non-contract classification:** a change to a Tier A path
  that passes `freeside-comment-proof --allow-package-doc` is Tier B, and
  such a change to a shared package needs no `kind:contract` unit. A proof
  that fails or did not run leaves the change at its path's tier.
- **Unchanged defaults:** `freeside-comment-proof` without
  `--allow-package-doc`, `gocomment.Compare`, and `gocomment.Strip` keep
  treating a `doc.go` package doc as a survivor. Because
  `--allow-package-doc` allows deleting a `doc.go` package doc as well as
  editing it, comment-drain and comment-strip units still prove with the
  default command without the flag.

## Rejected Options

- **Relaxing default `gocomment.Compare` or `freeside-comment-proof`.**
  Comment-drain PRs rely on default `freeside-comment-proof` to prove they
  did not delete a `doc.go` package doc; changing the default would remove
  that protection.
- **Keeping pure `doc.go` prose edits at Tier A and `kind:contract`.**
  Package-doc prose compiles to nothing and grants, screens, and changes
  the shape of nothing, so requiring Tier A review bars and contract
  serialization adds friction with no safety benefit.
- **A path-only carve-out for `doc.go` without a mechanical proof.** Go
  compiles `doc.go` into its package like any other `.go` file, so a
  `doc.go` edit could add declarations or tool directives (`//go:build`,
  `//go:embed`, `//nolint`, `#nosec`) without detection. A mechanical proof
  keeps the Tier B rule grounded in verified bytes rather than filename
  trust.

## Revisit When

Revisit when `doc.go` files routinely hold compiled declarations or tool
directives that must change alongside package-doc prose, or when
`app/CommentTools` encounters the same Tier A or contract friction on
Swift package documentation.
