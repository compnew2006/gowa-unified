# README PR — implementer report

- **Branch / worktree:** `docs/readme-instinct-draft` in `~/workspace/gowa-unified-readme`, base `2b51e8a`.
- **Commit:** `3d00d975fa332c3048b545d0a228a66fef5cb8c5` — "docs: replace upstream readme with gowa-unified README (Instinct draft, C1-C7)". One commit, NOT pushed, no PR opened (coordinator owns push/PR/merge).
- **What was done:** replaced the worktree root `readme.md` (upstream GOWA readme, 65,282 B) with Instinct's draft (`README-instinct-draft.md`, 13,779 B) verbatim except corrections C1–C7 from `task-readme-review.md`. Result: 13,595 B, 282 lines. A `diff -u` of draft vs final shows exactly the C1–C7 hunks and nothing else. Docs only; `NOTICE.md` and `src/.env.example` untouched; draft input file not committed.

## Exact final wording of each correction

- **C1:** `As of 2026-12-12 (main @ \`2854839\`), the project is under active construction, one` (was `21e95a0`).
- **C2:** `**Merged (PR0-PR19):**` and the merged list now ends: `onboarding from the UI, AuthStatus setup gating, the Groups unread-badge prune / for removed devices, and the Setup passcode field when \`ADMIN_PASSCODE\` is set.`
- **C3:** `**Next:** PR20 v0.0.1 release prep (spec D35).` (replaces the "In progress: PR19 …" paragraph).
- **C4:** `**Queued:** PR21-PR27 (statuses/channels / availability notice, English-only device names, real per-tenant disk quota, / super-admin landing page, UI navigation and inbox-empty states, users table and / roles screen), then final verification.` (PR20 clause removed, parenthetical unchanged).
- **C5:** `(currently \`b79c7ee\`).` Verified before applying: `scripts/rebuild-lite-ui.sh` `PINNED_COMMIT="b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b"` and `.github/workflows/lite-ci.yml:45` `ref: b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b`.
- **C6a:** Known-limitations bullet about API-only bootstrap / no passcode field deleted entirely; the section now starts with the super-admin landing bullet.
- **C6b:** Quick-start note now reads: `- Set \`ADMIN_PASSCODE\` to gate the first-run bootstrap with a passcode; the / setup screen shows the «رمز الإعداد» field when a passcode is required.`
- **C7:** `- Device pairing by QR code (pairing codes are available through the GOWA / REST/MCP API, not the Lite UI). The embedded device manager is the / default connection (display name "Embedded"); external GOWA gateways can also / be connected.` (rest of bullet unchanged).

## Gate results (all run in the worktree, pre-commit; commit stat confirms)

1. `git diff --stat`: `readme.md | 1125 +++...---  1 file changed, 248 insertions(+), 877 deletions(-)` — only `readme.md`. `ls readme.md` OK; `ls README.md` → "No such file or directory". Working tree clean after commit.
2. Relative links mechanically extracted and `test -e`-checked: 19 occurrences, 16 unique targets, **all resolve** (AGENTS.md, HANDOFF.md, LICENCE.txt, NOTICE.md, PROGRESS.md, docs/chatwoot.md, docs/interactive-messages.md, docs/mcp-oauth.md, docs/media-storage.md, docs/openapi.yaml, docs/superpowers/plans/2026-12-11-single-binary.md, docs/superpowers/specs/2026-12-11-single-binary-design.md, docs/superpowers/specs/2026-12-11-ui-improvements.md, docs/webhook-payload.md, src/.env.example, src/internal/lite/ui/LICENSE-GOWA-LITE). Note: the review said 17 links; the mechanical count is 16 unique `./...` targets (19 with repeats) — all present either way.
3. Present (grep, with line numbers): `2854839` (23), `PR0-PR19` (27), `**Next:** PR20 v0.0.1 release prep (spec D35).` (35), `b79c7ee` (121), «رمز الإعداد» (166), `not the Lite UI` (72). Absent: no `21e95a0`, no `758002f`, no "Until PR19 merges", no "has no passcode field" (also no "In progress:", no "PR0-PR18").
4. Markdown structure: 15 headings intact (`# gowa-unified` + 11 `##` + 3 `###`); Configuration table 10 rows, uniform 4 pipes/row; Repository layout table 10 rows, uniform 3 pipes/row. Visual check of status/features/limitations/quick-start sections done.

## Open items

- Coordinator: push + open PR + CI + merge (not done here, per brief).
- Known follow-ups already queued separately (not touched): NOTICE.md stale pin, `src/.env.example` missing Lite vars (that PR must also update the README's "(they are not in `src/.env.example`)" parenthetical).
- Skipped per ponytail/docs-only scope: no app tests (Markdown-only change), no renderer check, no link following.
