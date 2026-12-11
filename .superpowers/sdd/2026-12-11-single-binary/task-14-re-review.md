# Task 14 scoped re-review — PR14 fix round 1/5 (report-only)

- Reviewer: scoped re-reviewer (subagent)
- Date: 2026-12-11
- Review package: `.superpowers/sdd/2026-12-11-single-binary/review-report-only-b00203a..fix1.diff` (182 lines)
- Previous review: `task-14-review.md` (NEEDS FIXES: I-1 report-only, M-1 deferred)
- PR branch: `feat/lite-pr14-dedup`, commit `b00203a`, base `main @ 960634b`
- Worktree: `~/workspace/gowa-unified-pr14`
- Report under review: `.superpowers/sdd/2026-12-11-single-binary/task-14-report.md`

## Verdict: GO

Both reviewer claims (I-1) are confirmed against the GOWA code, the
exhaustiveness grep holds, the deferred decision is recorded as specified,
and the change is report-only. Four minor nits are recorded below (N-1 to
N-4); none of them changes a §3/§10 fact or the report-only nature, so no
further fix round is demanded. N-1 (wrong location in the appendix's proof
paragraph) should be corrected in the ledger/final triage record.

## 1. Claim 1(a) — scheduled sends live in `storages/`, not `statics/media` — CONFIRMED

Verified myself in the worktree (`~/workspace/gowa-unified-pr14`, `b00203a`):

- `src/usecase/schedule.go:193`: `dir := filepath.Join(s.mediaRoot, "scheduled", jobID)` inside `persistAssets`. CONFIRMED.
- Constructor arg: `src/usecase/schedule.go:67-68` — `NewScheduleService(..., mediaRoot string)` is the 4th argument. CONFIRMED.
- Only production construction site for the GOWA usecase: `src/cmd/root.go:860` — `usecase.NewScheduleService(chatStorageRepo, baseSendUsecase, dm, config.PathStorages)`. The other `NewScheduleService` hits are the unrelated Lite service (`src/internal/lite/service/schedules.go:122`, constructed at `src/cmd/rest.go:474`) and a comment (`src/internal/lite/jobs/scheduler.go:13-14`) that itself records the `PathStorages` construction. CONFIRMED.
- `src/config/settings.go:54`: `PathStorages = "storages"`. CONFIRMED. (Also `:53` `PathMedia = "statics/media"`, `:57` `DBURI = "file:storages/whatsapp.db"`.)
- Deletion after dispatch: `cleanupAssets` is `schedule.go:665-667` (`os.RemoveAll(filepath.Join(s.mediaRoot, "scheduled", job.ID))`), called at exactly `:288, :310, :495, :581, :606, :645` (verified by grep — all six sites). CONFIRMED.
- Create-failure cleanup at `schedule.go:87` (`os.RemoveAll(... "scheduled", jobID)` in the `cleanupOnError` defer). CONFIRMED.
- Orphan GC: `garbageCollectAssets` removes dirs under `<mediaRoot>/scheduled` not owned by a live job. The function is defined at `schedule.go:403` (comment at `:401`, called at `:379`) — the report cites `:404`, off by one (nit N-2). Behaviour as claimed. CONFIRMED in substance.
- Corrected §3 scheduled-sends row (`task-14-report.md:150`) now reads `storages/scheduled/<jobID>/`, transient, deleted after dispatch, with the full citation chain. It matches the code. CONFIRMED.

## 2. Claim 1(b) — incoming images also downloaded to `storages/`, no cleanup — CONFIRMED

Verified myself in the worktree:

- `src/infrastructure/whatsapp/event_message_handler.go:142`: `handleImageMessage` calls `extract(ctx, client, config.PathStorages, img)` at `:150`. CONFIRMED.
- Call chain: `handleMessage` passes `utils.ExtractMedia` as the `extract` argument at `:55`; the live event handler invokes `handleMessage` on every `*events.Message` at `src/infrastructure/whatsapp/event_handler.go:60`. CONFIRMED.
- Gate: `shouldIgnoreImageDownload` at `:125-137` — returns true only when `WhatsappAutoDownloadMedia` is false or (status media ignored and the chat is a status broadcast). `src/config/settings.go:62`: `WhatsappAutoDownloadMedia = true` (default). No other gate. CONFIRMED.
- Flat name shape: `src/pkg/utils/whatsapp.go:1271` — `MediaPath = fmt.Sprintf("%s/%d-%s-%s", storageLocation, time.Now().Unix(), uuid.NewString(), ...)` — the file lands directly under the passed root, i.e. `storages/<unix>-<uuid>-<name>`. CONFIRMED.
- "No cleanup anywhere": I grepped every `os.Remove` / `os.RemoveAll` / `utils.RemoveFile` site in `src/` (excluding tests). Every site targets something else — QR images (`usecase/app.go:118`), `senditems` forwards (`usecase/forward.go:136`), `os.MkdirTemp` working dirs (`usecase/send.go:1051, 1878`), temp audio/PDF/PNG (`usecase/send.go:1462, 1503, 557, 793, 796`), sticker webp output (`usecase/sticker_gif.go:43`), scheduled dirs incl. the orphan GC (`usecase/schedule.go:87, 423, 666`), failed-write cleanup inside `StoreMediaBytes` (`pkg/utils/whatsapp.go:1206`, removes only on `WriteFile` error) and temp download files (`pkg/utils/whatsapp.go:1109`, error path only), Chatwoot temp attachments (`infrastructure/chatwoot/sync.go:697, 783` — `downloadMedia` writes to `os.CreateTemp`, and the expired-media recovery path is passed `os.TempDir()`), UI-cache temps (`infrastructure/uiasset/cache.go:95, 99`), staged REST documents (`infrastructure/whatsapp/chatwoot_rest_send.go:184`), and dedup duplicates inside the swept tree (`internal/lite/jobs/dedup.go:548, 561, 570`). None removes a successfully stored `storages/` flat image. The durable-images conclusion is CONFIRMED. (The report's parenthetical enumeration of the `usecase/` removal sites is non-exhaustive — nit N-3; the conclusion still holds.)
- Chatwoot REST staging: `src/infrastructure/whatsapp/chatwoot_rest_send.go:137` `StoreMediaBytes(config.PathStorages, …)`; removed via `removeStagedRESTDocument` (called at `:149, :161, :169, :183`; defined at `:184` with `os.Remove`). Transient as claimed. CONFIRMED.
- History-sync dumps: `src/infrastructure/whatsapp/history_sync.go:30` — `history-<startup>-<device>-<id>-<syncType>.json` under `config.PathStorages`. Not media. CONFIRMED.
- The new "writers that do not land in `statics/media`" table (§3, report lines ~146-159) is accurate: scheduled assets, durable `storages/` incoming images, transient Chatwoot staging, history-sync JSONs. CONFIRMED.

## 3. Exhaustiveness of the §3 `statics/media` table — CONFIRMED

I ran the `config.PathMedia` grep across `src/` myself (excluding tests):

- Writers, exactly three: `src/infrastructure/whatsapp/event_message.go` (9 `ExtractMedia` call sites: `:480, 498, 517, 536, 554, 573, 637, 644, 651`), `src/usecase/message.go:793-794` (re-download; `dateDir` under `PathMedia`, `ExtractMedia` called at `:808` via `service.extractMedia`), `src/usecase/newsletter.go:303` (`dateDir`, `ExtractMedia` at `:308`). CONFIRMED.
- All other hits are non-writers: `src/cmd/rest.go:460` (comment), `:539-546` (dedup-dir resolution), `src/cmd/root.go:823` (`CreateFolder` — creates the directory, writes no media file; the appendix's "read-only uses" enumeration omits it — nit N-4), `src/config/settings.go:53` (definition), `src/internal/lite/jobs/dedup.go:112` (comment), `src/ui/mcp/message.go:152-156` (reads), `src/ui/rest/app.go:48` (advertises the path). CONFIRMED.
- No literal `"statics/media"` string exists anywhere else in `src/` (grep, excluding tests). I also checked all `ExtractMedia` / `StoreMediaBytes` callers: the only other roots are `config.PathStorages` (live image path, Chatwoot staging), `config.PathSendItems` (forwards) and `os.TempDir()` (Chatwoot recovery). No further writer into `statics/media` was missed. CONFIRMED.
- §3 states the table is exhaustive for writes into the swept tree (report line 159: "§3 table above is now exhaustive for writes into the swept tree"). CONFIRMED as stated.

## 4. Deferred decision recorded (§10) — CONFIRMED

`task-14-report.md:414-426` records the `storages/` media coverage gap as a
deferred design decision and states all of the following:

- Durable `storages/` flat images sit outside the sweep's `statics/media` tree; an incoming image can exist as two identical copies and this job collapses only the `statics/media` one.
- Sweeping `storages/` wholesale is NOT the fix, with the correct reason: it holds `whatsapp.db` (`src/config/settings.go:57`), `gowa-lite.db` (`src/internal/lite/store/store.go:35` — `DefaultLiteDBPath` returns `filepath.Join("storages", "gowa-lite.db")`), history-sync JSONs and the UI cache.
- Covering it needs an owner/design decision on the media layout, alongside the per-tenant media roots; no owning PR yet; candidate: the per-tenant media-roots work or a follow-up dedup-scope PR.
- The sweep tree (`statics/media`) is the defensible reading of the plan's "GOWA's media directory", so no code change is demanded in this PR.

All present. The §5 parenthetical correction (`storages/scheduled/<jobID>`, report line 234) is consistent with §3. CONFIRMED.

## 5. Scope — report-only — CONFIRMED (with a state change from the brief)

- The brief expected the fix as an uncommitted modification in the main checkout (137 insertions, 4 deletions). By review time the coordinator had already committed it as `a8e2af0` ("docs: ledger — PR14 fix round 1/5 DONE (report-only, I-1 verified), scoped re-review dispatched"). The main checkout is now clean (`git status --porcelain` empty).
- The committed change to `task-14-report.md` is byte-identical to the review package: I applied `review-report-only-b00203a..fix1.diff` to the pre-fix version (`a8e2af0^`) in a scratch repo and diffed the result against the committed file — identical. `git diff --numstat a8e2af0^ a8e2af0` gives 137 insertions / 4 deletions for the report (file 397 → 530 lines, net +133), matching the brief. (Note: `git show --stat` renders "141" for this file while its own total, 371, equals the numstat sum 26+182+26+137 — numstat and the byte-identical reconstruction agree on 137/4; the `--stat` figure is an unexplained display quirk, not a content difference.)
- The commit touches only documentation/ledger files (`progress.md`, the review diff, the re-review brief, `task-14-report.md`) — no code. The worktree `~/workspace/gowa-unified-pr14` is clean at `b00203a` on `feat/lite-pr14-dedup`. CONFIRMED.
- M-1 left untouched: the appendix says so, and there is no code change at all, so there is nothing to check in code. CONFIRMED.

## 6. No code gates needed — not run

Per the brief, no build/test gates were run (report-only fix). Only read-only greps and file reads were used. Nothing in the worktree or the main checkout was modified by this review.

## Nits (not blocking)

- **N-1 — appendix proof paragraph names the wrong location.** The "Proof of report-only change" paragraph says "`git diff --stat` in worktree `~/workspace/gowa-unified-pr14` (branch `feat/lite-pr14-dedup`): only …`task-14-report.md` modified." The worktree is clean and the report lives on main, not on the PR branch — the change was made (and has since been committed as `a8e2af0`) in the main checkout. Substance (report-only, no code) is true; the location as written is wrong. Correct in the ledger/final triage record; no new fix round needed for this alone.
- **N-2 — `garbageCollectAssets` line citation.** Cited as `schedule.go:404`; the function is defined at `:403` (comment `:401`, called at `:379`). Off by one; behaviour as claimed.
- **N-3 — "no cleanup" enumeration is non-exhaustive.** The §3 table and appendix say the `usecase/` removal sites clean "senditems forwards (`forward.go:136`) and `os.MkdirTemp` working dirs (`send.go:1051, 1878`) only". That omits `app.go:118` (QR images), `send.go:1462, 1503` (temp audio), `sticker_gif.go:43` (webp output), `schedule.go:423` (orphan scheduled-dir GC) and `send.go:557, 793, 796` (`RemoveFile` temp files). I verified none of these removes the `storages/` flat images, so the durability conclusion stands — only the parenthetical list is incomplete.
- **N-4 — "Further sweep" enumeration omits `cmd/root.go:823`.** `CreateFolder` creates the `PathMedia` directory; it writes no media file, so it is not a missed writer, but the appendix's list of non-writer hits does not mention it.

## Not checked

- The Lite oracle (`~/workspace/Gowa-Lite @ main@0814ff8`) — the brief's items did not require a Lite comparison beyond the code citations already verified; no Lite behaviour was asserted or relied on in this verdict.
- M-1 in code — nothing to check: no code changed.
- Live runtime behaviour — all verification was static (source + grep); no server was run, per the report-only scope.
