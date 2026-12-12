# README docs PR — reviewer verdict

- **Verdict: GO** — mergeable as-is. No Critical, no Important, no Minor
  findings against the PR itself.
- **Reviewed:** worktree `~/workspace/gowa-unified-readme`, branch
  `docs/readme-instinct-draft`, head `3d00d97`, base `2b51e8a` (1 commit,
  `readme.md` only). Acceptance: `task-readme-review.md` corrections C1–C7
  plus the hard rules in the review brief. Implementer report:
  `task-readme-report.md` (claims re-verified independently below, not taken
  on trust).
- **Reviewer scope honored:** no file in the worktree changed, nothing
  committed, pushed, or opened; this review file is the only write, in the
  main repo's SDD dir, uncommitted.

## Findings

- **Critical:** none.
- **Important:** none.
- **Minor:** none against this PR. Deferred items (already queued as
  separate PRs, not this PR's scope) are listed at the end.

## Diff draft-vs-final hunk inventory (acceptance 1)

`diff -u README-instinct-draft.md <worktree>/readme.md` → **5 hunks**, every
hunk is a C-correction, every C1–C7 is present, no other wording, formatting,
or content change anywhere in the 13,779 B draft → 13,595 B final:

| # | Hunk (draft lines) | Correction(s) | What changed |
|---|---|---|---|
| 1 | `@@ -20,22 +20,21 @@` | C1 + C2 + C3 + C4 | Status line `21e95a0` → `2854839`; `Merged (PR0-PR18)` → `Merged (PR0-PR19)` and merged list now ends "…the Groups unread-badge prune for removed devices, and the Setup passcode field when `ADMIN_PASSCODE` is set."; "In progress: PR19…" paragraph → `**Next:** PR20 v0.0.1 release prep (spec D35).`; Queued drops the PR20 clause → `**Queued:** PR21-PR27 (…)` with the parenthetical byte-identical to the draft |
| 2 | `@@ -69,7 +68,8 @@` | C7 | "Device pairing by QR code or pairing code." → "Device pairing by QR code (pairing codes are available through the GOWA REST/MCP API, not the Lite UI)." Rest of bullet unchanged |
| 3 | `@@ -84,9 +84,6 @@` | C6 (first half) | Known-limitations bullet "With `ADMIN_PASSCODE` set, first-admin bootstrap works only through the API… The setup screen has no passcode field yet (PR19 in progress)." deleted entirely; section now starts with the super-admin landing bullet |
| 4 | `@@ -121,7 +118,7 @@` | C5 | Pin `(currently \`758002f\`)` → `(currently \`b79c7ee\`)` |
| 5 | `@@ -165,9 +162,8 @@` | C6 (second half) | Quick-start "Until PR19 merges, use the API for that case: `POST /api/auth/setup`…" replaced with "Set `ADMIN_PASSCODE` to gate the first-run bootstrap with a passcode; the setup screen shows the «رمز الإعداد» field when a passcode is required." |

## Gates run (exact results)

1. **Commit shape (acceptance 2):** `git log --oneline -3` → `3d00d97` on top
   of `2b51e8a` on top of `2854839` (PR19 merge). `git diff --stat HEAD~1..HEAD`
   → `readme.md | 1125 … 1 file changed, 248 insertions(+), 877 deletions(-)`.
   `git diff --name-status HEAD~1..HEAD` → `M readme.md` only.
   `git diff HEAD~1..HEAD -- NOTICE.md src/.env.example` → empty (0 lines).
   Working tree clean. Root listing: `readme.md` exists (13,595 B),
   `README.md` → "No such file or directory"; `ls | grep -i '^readme'`
   returns exactly one entry — no case-only duplicate.
2. **C1–C7 present (acceptance 3):** grep hits — `2854839` line 23,
   `PR0-PR19` line 27, merged list ends with the passcode field line 33,
   `**Next:** PR20 v0.0.1 release prep (spec D35).` line 35,
   `**Queued:** PR21-PR27 (statuses/channels` line 37 with parenthetical
   unchanged (hunk 1 above), `not the Lite UI` line 72, `b79c7ee` line 121,
   «رمز الإعداد» line 166.
3. **Absent-text check (acceptance 3):** grep for `21e95a0`, `758002f`,
   `Until PR19 merges`, `has no passcode field` (plus `PR0-PR18`,
   `In progress`) → no hits, exit 1.
4. **Pin cross-check (acceptance 3, C5):** `scripts/rebuild-lite-ui.sh:34`
   `PINNED_COMMIT="b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b"` and
   `.github/workflows/lite-ci.yml:45`
   `ref: b79c7eeacb8b5d21c4b0ed5f867f7fcf28b9409b` — both match the README's
   `b79c7ee`.
5. **C6/C7 spot-verified in code (acceptance 3):** «رمز الإعداد» is present
   in the vendored UI bundle (`src/internal/lite/ui/dist/assets/i18n-*.js`)
   and `passcode_required` is served by `src/internal/lite/handler/auth.go:166`.
   No `PairingCode`/`LoginWithCode`/`login-code`/`login_code` anywhere under
   `src/internal/lite/` (Lite login is `LoginQR` only,
   `handler/devices.go:135`); pairing codes exist upstream only:
   REST `GET /app/login-with-code` (`src/ui/rest/app.go:23`, handler :122)
   and `POST /devices/:device_id/login/code` (`src/ui/rest/device.go:27`),
   MCP `login_code` (`src/ui/mcp/app.go:79`). The README bullet's
   qualification is factually correct. (Note: the coordinator review named
   the REST path `/app/login-code`; the actual route is
   `/app/login-with-code`. The README does not name the path, so this is not
   a PR finding.)
6. **Relative links (acceptance 4):** mechanically extracted all Markdown
   link targets: 24 total, 19 relative occurrences, 16 unique — **all 16
   resolve** (`test -e` equivalent): `./AGENTS.md`, `./HANDOFF.md` (×2),
   `./LICENCE.txt`, `./NOTICE.md`, `./PROGRESS.md` (×2),
   `./docs/chatwoot.md`, `./docs/interactive-messages.md`,
   `./docs/mcp-oauth.md`, `./docs/media-storage.md`, `./docs/openapi.yaml`
   (×2), `./docs/superpowers/plans/2026-12-11-single-binary.md`,
   `./docs/superpowers/specs/2026-12-11-single-binary-design.md`,
   `./docs/superpowers/specs/2026-12-11-ui-improvements.md`,
   `./docs/webhook-payload.md`, `./src/.env.example`,
   `./src/internal/lite/ui/LICENSE-GOWA-LITE`. (The coordinator review said
   17 links; mechanical count is 16 unique / 19 occurrences, matching the
   implementer's note — all present either way. `./storages`, `./whatsapp`,
   `./...` in the text are code mentions, not links.)
7. **Markdown structure (acceptance 5):** 15 headings (`# gowa-unified` +
   11 `##` + 3 `###`, lines 1–278), same count as the draft. Configuration
   table lines 174–183: 10 rows, uniform 4 pipes/row. Repository-layout
   table lines 246–255: 10 rows, uniform 3 pipes/row. No trailing
   whitespace, no CRLF, final newline present, 282 lines.
8. **No upstream product pitch / no download links (acceptance 5):** intro
   describes gowa-unified itself; upstream GOWA appears as attribution
   (repo link, `#configuration` reference, "Upstream engine" + GOWA docs in
   Links). External URLs are only: upstream repo (×2 + `#configuration`),
   whatsmeow, Gowa-Lite (×2), `gowa-unified.git` clone (×2), GOWA docs,
   `localhost:3000`. No `releases/download` or release URLs; the only
   "download" hits are prose (`media-download` hook, `WHATSAPP_AUTO_DOWNLOAD_MEDIA`,
   "downloaded media").
9. **Ponytail (acceptance 6):** the commit is exactly the replacement +
   C1–C7 — one file, no drive-by edits, no reformatting of untouched draft
   text (proven by the 5-hunk inventory). Nothing unnecessary to flag;
   nothing in scope missing.

## Deferred minors for final triage (not this PR)

- `NOTICE.md` stale pin (`0814ff8`) — already queued as its own PR after
  this one (coordinator review note (a)).
- `src/.env.example` missing the 8 Lite vars — already queued after the
  NOTICE fix; that PR must also update the README's "(they are not in
  `src/.env.example`)" parenthetical (coordinator review note (b)).
- The status line's `main @ 2854839` will be one merge behind once this PR
  lands — inherent to a docs PR describing pre-merge main, accepted by the
  C1 wording; refresh it in a later docs touch if desired, not a blocker.
- Coordinator review file's REST path typo (`/app/login-code` vs actual
  `/app/login-with-code`) — documentation-of-record nit only; README is
  unaffected.

Skipped (ponytail, docs-only): app tests and renderer check — Markdown-only
change, structure verified mechanically above; no external link was followed.
