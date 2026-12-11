# Ponytail adoption — gowa-unified

Source: [DietrichGebert/ponytail](https://github.com/DietrichGebert/ponytail)
(MIT; 209,141 stars, 2026-12-11). Installed locally as skill `ponytail`
(`~/workspace/custom-skills/ponytail/SKILL.md`, verbatim copy).
Adopted by owner order 2026-12-11 ~20:01 EET: "use Ponytail with the project".

## What it is

"Lazy senior dev" rules: the best code is the code never written. Solve
the whole task with the least new code. The skill's ladder, in order:

1. Does it need to exist? Skip features/options/flexibility nobody asked for.
2. Already in this codebase (helper, service, pattern)? Use it the way the
   surrounding code does.
3. Standard library or platform feature? Use it.
4. An installed dependency? Use it; never add one for a few lines.
5. Can it be one line a reader gets at a glance? One line.
6. Otherwise: the minimum code that works.

Plus: deletion beats addition; keep the codebase's existing structure;
bug fix = grep every caller, fix the root cause once in shared code;
new non-trivial logic leaves one small test; comment only the why.

## Level: full (default) — NOT ultra, NOT lite

- **full**: the rules above.
- **ultra** (question the request) is NOT used: the owner's ordered scope
  is not to be second-guessed by implementers.
- **lite** (name the smaller option and let the user pick) is NOT used:
  this project runs silent with no questions to the owner.

## How it applies here (PR12 onward)

- Ponytail applies **inside** the plan's task boundaries: the plan still
  names the files per PR; Ponytail decides the *smallest implementation*
  of those files.
- Reuse-first, GOWA-flavoured: before writing a new Lite service/helper,
  check GOWA's existing `usecase/`, `domains/` and `infrastructure/`
  helpers — use the existing primitive the way surrounding code does.
- The reviewer in every PR must flag unnecessary new code (new file,
  new abstraction, new option, "for later" code) and send it back.
- **Never cut** (Ponytail's own rule, and it overlaps our hard rules):
  tenant-isolation checks, auth/session checks, validation at trust
  boundaries, error handling that prevents data loss, security, and
  tests for non-trivial logic. The surgical-injection rule and the
  tenant-isolation acceptance criteria outrank any size saving.
- Ponytail's benchmark numbers (-53% code, -45% tokens, etc.) are the
  author's own Claude Code benchmark, not a promise for this project.
  The expected gain here is smaller diffs and reuse-first reviews,
  which should also cut tokens on the remaining PRs (PR12–PR15 + final).
