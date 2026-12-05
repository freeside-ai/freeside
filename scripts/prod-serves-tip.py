#!/usr/bin/env python3
"""Say whether the installed `prod` can serve one repository's tip.

Exit-run preparation runs this for a proof on the installed `prod`, before
the owner's go-ahead, so a `prod` whose image or approved recipe lags the
run's tip is a listed blocker rather than a hold after launch (#4064).

Usage, from the repository root:

  python3 -I scripts/read-prod.py | python3 -I scripts/prod-serves-tip.py \\
    --repository OWNER/NAME --tip SHA --recipe PATH

stdin is one read-prod.py report; its `project_images` section is the
`freesided inspect images` read `prod` serves over its control socket.
--recipe is the verification recipe file at --tip; its digest is `sha256:`
plus the SHA-256 of its exact bytes, as daemon/internal/verify/recipe.go
(RecipeDigest) computes it.

The verdict is `serves` only when all of these hold for the first project
whose repository matches (case-insensitively):

- `prod` records an admitted image for the repository;
- no image-upkeep refusal at the tip, measured from that image, is
  unanswered;
- the tip's recipe digest is in the repository's effective approved set;
- the admitted image's recipe digest is the tip's;
- the project's `approved_recipe` section is the tip's digest, because
  readiness's writer-image check (CheckWriterImage in
  daemon/internal/daemoncompose/claude_image_selection.go) compares the
  image with that section alone and ignores adopted digests (#4089).

Before those, a `project_images` section read-prod.py could not read is
`no_control` when `prod` advertises no control socket, and `unreadable`
for any other reason, such as a `prod` build older than #4064, which has
no GET /project-images.

Otherwise it is `blocked`, with the first failing reason in the order the
script checks them and the owner action that clears it. It doesn't decide
whether the image's dependency inputs serve the tip: that needs the tip's
tree, which `prod`'s upkeep and readiness read inside the daemon. It
reports whether upkeep has measured the tip.

It runs no command and opens no file but --recipe.

Output: one JSON object with `verdict`, `reason` (null when it serves),
`owner_action` (null when it serves), and `evidence`.

Exit codes:
  0  serves
  1  blocked
  2  usage error, or a report or recipe it can't read
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys

ADOPTION_NEEDS_4063 = ('; the adoption card opens only on a prod build that includes #4063\'s fix, '
                       'so update prod to one first if no card is open')
REFUSAL_ACTIONS = {
    'policy': 'answer the image-policy adoption card in a paired client' + ADOPTION_NEEDS_4063,
    'repair': ('land the image-repair maintenance task the daemon opens for it, '
               'or fix the repository\'s image inputs at the tip'),
    'host_fault': ('repair the builder or container runtime the refusal names; '
                   'upkeep retries the tip on its next pass'),
    'go_module_delta': ('change the repository\'s inputs or the project image so a rebuild accepts the tip; '
                        'the daemon opens no task for it'),
    'unsupported_npm_input': ('change the repository\'s inputs or the project image so a rebuild accepts the tip; '
                              'the daemon opens no task for it'),
    'swift_package_delta': ('change the repository\'s inputs or the project image so a rebuild accepts the tip; '
                            'the daemon opens no task for it'),
}
RERUN = ', then run this check again'
NO_CONTROL = 'not read: prod advertises no control socket'


class ReportError(Exception):
    pass


def recipe_digest(path: str) -> str:
    with open(path, 'rb') as f:
        return 'sha256:' + hashlib.sha256(f.read()).hexdigest()


def find_project(projects: list, repository: str) -> dict | None:
    for project in projects:
        if not isinstance(project, dict):
            raise ReportError('a project_images entry is not an object')
        name = project.get('repository')
        if isinstance(name, str) and name.lower() == repository.lower():
            return project
    return None


def blocked(reason: str, action: str, evidence: dict) -> dict:
    return {'verdict': 'blocked', 'reason': reason, 'owner_action': action, 'evidence': evidence}


def verdict(report: object, repository: str, tip: str, digest: str) -> dict:
    if not isinstance(report, dict) or 'project_images' not in report:
        raise ReportError('the report has no project_images section; is it read-prod.py output?')
    installed = report.get('installed')
    evidence: dict = {
        'repository': repository,
        'tip': tip,
        'tip_recipe_digest': digest,
        'prod_build_commit': installed.get('build_commit') if isinstance(installed, dict) else None,
    }
    section = report['project_images']
    if isinstance(section, str):
        evidence['project_images'] = section
        if section == NO_CONTROL:
            return blocked('no_control', 'start prod so it advertises its control socket' + RERUN, evidence)
        return blocked('unreadable',
                       f'clear what read-prod.py reports ({section}); a prod build older than #4064 serves no '
                       'GET /project-images, so update prod to the run\'s build' + RERUN, evidence)
    if not isinstance(section, list):
        raise ReportError('project_images is neither a list nor a not-read string')
    project = find_project(section, repository)
    if project is None:
        return blocked('no_project', f'onboard {repository} on prod (the owner\'s onboarding approval)' + RERUN,
                       evidence)
    image = project.get('admitted_image')
    tip_record = project.get('tip')
    refusal = project.get('latest_refusal')
    approved = project.get('approved_recipes')
    if not isinstance(approved, list):
        raise ReportError('the project lists no approved_recipes')
    evidence.update({
        'project_id': project.get('project_id'),
        'image': None if image is None else {
            'image_ref': image.get('image_ref'),
            'commit_sha': image.get('commit_sha'),
            'recipe_digest': image.get('recipe_digest'),
        },
        'approved_recipe': project.get('approved_recipe'),
        'digest_approved': digest in approved,
        'upkeep_measured_tip': isinstance(tip_record, dict) and tip_record.get('upkeep_tip_sha') == tip,
        'refusal': refusal,
    })
    if image is None:
        return blocked('no_image', 'let prod\'s image upkeep run at the tip' + RERUN
                       + '; if it still records no image, ask the owner', evidence)
    if isinstance(refusal, dict) and refusal.get('tip_sha') == tip \
            and refusal.get('measured_from_image_id') == image.get('id') and not refusal.get('answered'):
        action = REFUSAL_ACTIONS.get(refusal.get('class'),
                                     'run `freesided inspect images` on prod and answer the refusal')
        return blocked('refused', action + RERUN, evidence)
    if digest not in approved:
        return blocked('recipe_not_approved',
                       'approve the tip\'s recipe digest: answer the adoption card once prod records a policy '
                       'refusal for this tip' + ADOPTION_NEEDS_4063 + ', or approve it through onboarding' + RERUN,
                       evidence)
    if image.get('recipe_digest') != digest:
        return blocked('image_not_built', 'let prod\'s image upkeep build the tip\'s image' + RERUN, evidence)
    if project.get('approved_recipe') != digest:
        return blocked('approved_recipe_differs',
                       f'set project {project.get("project_id")}\'s approved_recipe to {digest} on prod '
                       '(`freesided settings set -project`), because readiness compares the image with that '
                       'section alone (#4089)' + RERUN, evidence)
    return {'verdict': 'serves', 'reason': None, 'owner_action': None, 'evidence': evidence}


def main() -> int:
    parser = argparse.ArgumentParser(description='Say whether prod can serve a repository tip.')
    parser.add_argument('--repository', required=True, help='OWNER/NAME')
    parser.add_argument('--tip', required=True, help='the run tip, a full commit SHA')
    parser.add_argument('--recipe', required=True, help='the verification recipe file at the tip')
    args = parser.parse_args()
    if not re.fullmatch(r'[^/\s]+/[^/\s]+', args.repository):
        parser.error(f'--repository {args.repository!r} is not OWNER/NAME')
    if not re.fullmatch(r'[0-9a-f]{40}', args.tip):
        parser.error(f'--tip {args.tip!r} is not a full lowercase commit SHA')
    try:
        digest = recipe_digest(args.recipe)
    except OSError as error:
        print(f'prod-serves-tip: read --recipe: {error}', file=sys.stderr)
        return 2
    try:
        result = verdict(json.load(sys.stdin), args.repository, args.tip, digest)
    except (ValueError, ReportError, AttributeError) as error:
        print(f'prod-serves-tip: unreadable report: {error}', file=sys.stderr)
        return 2
    json.dump(result, sys.stdout, indent=2)
    sys.stdout.write('\n')
    return 0 if result['verdict'] == 'serves' else 1


if __name__ == '__main__':
    sys.exit(main())
