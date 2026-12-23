# CI Mac Runners

How pull requests get a Mac for their checks, and what to do when one never
arrives.

## Where Mac Jobs Run

| Work | Runner | Why |
| --- | --- | --- |
| Unapproved and fork pull requests | GitHub's hosted `xcode-27` | Each job gets a throwaway machine, so unreviewed code reaches no machine we own. |
| Pull requests labeled `approved` or `needs-rework` | `fleet-mini` | The owner's two minis clear work that is landing. |
| Pushes to `main` | `fleet-mini` | The code has landed. |

`select` in `.github/workflows/pull-request.yml` makes this choice when a run
starts. A rerun keeps its run's original choice.

## Recover a Mac Check That Never Started

**Symptom:** a Mac job shows `cancelled` after about 15 minutes, with no steps
and no log, and `required` is red. The job's annotation says "The job was not
acquired by Runner of type hosted even after multiple attempts".

**Cause:** GitHub had no free hosted Mac, and it drops a job it can't place
in about 15 minutes. The pull request's code never ran.

**Recovery:** run this in the background from any checkout with an
authenticated `gh`, and leave it until it exits:

```sh
python3 -I scripts/rerun-unassigned-macs.py <pull request number>
```

It waits for the run to finish, then reruns only the jobs GitHub never placed,
on the same hosted label, until the checks pass. `--dry-run` names the rerun
without requesting it.

| Exit | Meaning | Next step |
| --- | --- | --- |
| 0 | The checks passed. | Hand off the pull request. |
| 1 | It stopped, and its last line says why: a job really failed, the head moved, the pull request closed or conflicts with its base, the landing batch owns it, or GitHub's API kept failing. | Fix the named failure, or run it again for the new head. |
| 3 | GitHub still placed no Mac after this command's 10 reruns, over about two and a half hours. | Run it again later. Losses cluster between 13:00 and 24:00 UTC. |

**Don't work around it.** Don't add `approved` or `needs-rework` to get a mini,
change a pull request's `runs-on`, or drop a check from `required`. Each one
runs unreviewed code on the owner's machines or lands untested code.

**Approved pull requests** are left to the landing batch, which reruns such
jobs itself. It reruns a run at most twice, counting earlier reruns, so
approve a pull request after its checks pass. A new push starts the count
over.

## If the Shortage Outlasts Reruns

These need the owner, because each spends money or widens a trust limit:

- **Paid Macs:** GitHub's larger `xcode-27-xlarge` runner draws on separate
  capacity. It needs a paid GitHub plan and bills by the minute, even for a
  public repository.
- **Automatic reruns:** a `workflow_run` workflow could call the same script
  without anyone watching. It needs a token that can write, so the project's
  trust profile must first allow `read_write` for
  `pr_github_token_permissions`. Until then Freeside refuses to publish.

The evidence and the rejected routes are in
[`devlog/2026-12-23-1445-rerun-unassigned-macs.md`](../devlog/2026-12-23-1445-rerun-unassigned-macs.md).
