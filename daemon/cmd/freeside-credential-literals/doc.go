// Command freeside-credential-literals reports every line of the named files
// that matches a credential rule (internal/credentialpattern), so the
// repository can keep credential-shaped literals out of its tracked files.
//
// Freeside runs agents on its own repository. An agent that reads a tracked
// file echoes it into its transcript, which the export scan reads, and may
// quote it in a specification or a reply, which the importer screens. Both
// apply these rules, so one credential-shaped fixture in the tree can refuse
// a handoff that leaked nothing (#3305). Applying the same rules here, not a
// copy of their patterns, keeps the check and the gates from drifting.
//
// It reads NUL-separated paths on stdin, as `git ls-files -z` prints them:
//
//	git ls-files -z | freeside-credential-literals
//
// Each match prints as `path:line: rule-id` on stdout. The matched text is
// never printed: a real credential committed by mistake must not reach a CI
// log. Exit status: 0 when nothing matched, 1 when a line matched, 2 when a
// file couldn't be read.
package main
