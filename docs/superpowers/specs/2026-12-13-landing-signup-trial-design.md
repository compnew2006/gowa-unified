# Landing page + self-service registration + trial + pricing plans

Owner orders 2026-12-13 07:53 EET (feature, AR+EN, design direction).
Status: spec recorded by coordinator; implementation queued after PR #74,
forward-into-pending pin, Docker-workflow investigation.

Owner's words: «وعايز صفحة هبوط علشان لما يدخل المستخدمين يقدروا يسجلوا
ويعملوا حسابات تجريبية لمدة احددها انا كل فترة علي حسب العروض والمدة
التجريبية تكون عدد حسابات معين ومساحة معينة وعدد مستخدمين معين وفيها
خطط الاسعار اللي انا احددها جوة برضه» + «عربي وانجليزي» + «الصفحة تكون
جذابة بدون صور انما شكل الواجهة يكون مرسوم html زي الواجهة الحقيقة
بالوضع الداكن والوضع الفاتح».

## GitHub-first research (2026-12-13)

Searched GitHub for SaaS starter/boilerplate with landing+signup+trial:
thedevdojo/wave ★6544 MIT (Laravel), boxyhq/saas-starter-kit ★4974
Apache-2.0 (Next.js, multi-tenant), nextacular/nextacular ★1399 MIT,
fogbender/b2b-saaskit ★685 MIT. All are full-stack starters in other
stacks — adopting code makes no sense inside a Go binary + vendored React
UI (D30, Ponytail). Patterns borrowed (not code): pricing table driven by
plan records, trial as a plan with expiry, signup creates workspace+owner
in one transaction, abuse rate-limit on signup. Our existing tenancy model
(plans, tenant expiry TENANT_EXPIRED, quotas, CreateTenantWithAdmin)
already covers the hard parts; this feature is display fields + trial
settings + public routes + landing UI.

## Decisions recorded (no questions to owner)

- D-L1 Landing is a public route in the Lite UI (hash route `#/welcome`
  or root for logged-out visitors; exact route decided in plan, must not
  break existing login/setup flow or D2 AuthStatus semantics). AR RTL +
  EN LTR with language switcher, existing i18n patterns. Dark + light
  mode toggle, system preference default.
- D-L2 NO images/photos/AI images. Product visual = HTML/CSS-drawn mockup
  of the real inbox interface (chat list, conversation pane, assignment
  states, badges) built with divs/text mirroring actual UI identity.
  Must render correctly in dark+light and AR+EN.
- D-L3 Plans gain display fields (migration): name_ar, name_en,
  description/features_ar, features_en, price_amount, price_currency,
  price_period (month/year/once), visible_on_landing, sort_order,
  is_trial. Fallback: show whichever language is filled. Existing Name
  stays the internal/admin name. Super-admin edits these in admin UI.
- D-L4 Trial settings (super-admin, platform settings table): enabled,
  duration_days, max_devices, max_users, storage_quota_bytes,
  disk_quota_bytes. Owner changes anytime for promotions; changes affect
  NEW trials only — existing trial tenants keep the plan snapshot/expiry
  they signed up with (recorded assumption).
- D-L5 Signup API: public `POST /api/public/signup`
  {tenant_name, username, password, display_name?, email?} → creates
  tenant on trial plan (materialized from trial settings) + tenant admin
  via CreateTenantWithAdmin path, expiry = now + duration_days. Returns
  session (auto-login) or login redirect — decide in plan, prefer
  auto-login. Public `GET /api/public/plans` → visible plans only,
  display fields only (no internal quota internals beyond what owner
  wrote in features text; max_devices/max_users/storage may be shown as
  they are the offer). Public `GET /api/public/trial` → trial terms for
  landing CTA. Public routes registered BEFORE admin group; L-12 AST pin
  stays green (update pin only if legitimately needed, record why).
- D-L6 Abuse guards: reuse L-06 rate limiter (per-IP + global signup
  caps, 429 + Retry-After), username uniqueness (existing), password
  strength validation (existing rules; if none, min 10 chars recorded),
  signup can never create super-admin (tenant_id always set), tenant
  name validation, honeypot field optional. Email verification:
  OPTIONAL/configurable, default OFF — no guaranteed SMTP; signup never
  blocks on unconfigured mail. If email collected, store unverified.
- D-L7 No payment collection (standing decision): landing CTA = start
  free trial; paid plans CTA = start trial / contact owner. Super-admin
  assigns/extends plans manually as today. Trial expiry reuses
  TENANT_EXPIRED + renewal notice; data retained.
- D-L8 Trial plan materialization: one hidden system plan row
  (is_trial, not visible_on_landing unless owner flips it) updated from
  trial settings, OR per-signup plan snapshot. Plan phase decides;
  snapshot semantics required so changing settings never retroactively
  changes existing trials' quotas. Simplest correct: create/update trial
  plan row on settings change + copy quotas onto tenant at signup if
  tenant-level overrides exist; otherwise per-signup plan row. Record
  chosen mechanism in plan PR.
- D-L9 D30: UI only in Gowa-Lite source (pin bump + rebuild), Go only
  src/internal/lite/*. Cross-tenant leak tests on every PR (public plans
  endpoint leaks nothing tenant-scoped; signup tenant isolation).
- D-L10 Screenshots 390/1280, AR/EN, dark/light for landing + signup +
  admin plan/trial settings UI PRs.

## PR sequence (one feature per PR, sequential)

1. Plans display fields + trial settings backend (migration, store,
   service, admin API) + tests.
2. Public API: plans/trial/signup + rate limit + isolation tests.
3. Admin UI: plan display fields + trial settings screen (Lite source,
   pin bump, screenshots).
4. Landing + signup UI: HTML/CSS inbox mockup, AR/EN, dark/light,
   pricing from public API (Lite source, pin bump, screenshots).

Each merge: ledger entry with exact Instinct test list; loop sends it.
No live deploy, no release without owner order.
