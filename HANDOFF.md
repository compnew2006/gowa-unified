# gowa-unified — ملف التسليم والذاكرة (HANDOFF)

> **إيه الملف ده:** كل اللي اتفق عليه المالك، والتقدم، واللي تم، واللي باقي — مكتوب عشان أي وكيل يكمل من غير ما يسأل المالك من الأول. لو بتكمل الشغل، اقرأ الملف ده الأول، وبعدها المواصفة والخطة والسجل (الروابط تحت)، وبعدها تحقق من الحالة الحية بالأوامر في قسم «إزاي تكمل».
>
> **آخر تحديث:** 12 ديسمبر 2026 ~00:15 EET — main عند `2a13335`.
> **الحالة وقتها:** PR0–PR16 مدمجة، PR17 قيد التنفيذ (D2)، PR18–PR23 في الطابور، ثم التحقق النهائي.
>
> **تحديث 11 ديسمبر ~23:13 EET (قرار المالك):** الـ hook بتاع PR19 **اتوافق عليه** — استثناء D30 بقى ممنوح، يتنفذ حسب R-S3 + اختبار regression إلزامي. وأُضيف للملف ده قسم 9 (الدستور الكامل) وقسم 10 (سجل الـ PRs بالتفصيل من PR0) وقسم 11 (checklist اللي باقي).
>
> **تحديث 11 ديسمبر ~23:31 EET:** PR15 مدمج (GitHub #16، `6e0af5d`) + D4 متحقق ومقفول؛ إجابات Instinct من السكرينات اتضافت للقبول (R-L6 في PR20: رسالة نجاح الإعداد وخطأ تحميل أرقام اللوحة ميتظهروش مع بعض على نفس الشاشة؛ R-E5 في PR16: الحساب المدمج لازم يتضاف/يظهر حتى مع قائمة اتصالات فاضية؛ ملحوظة provenance في PR22: الموبايل شاشتين اقتراح مش عيب مؤكد).
>
> **الملف ده جوه المشروع (أكده المالك 11 ديسمبر ~23:11 EET):** الملف ده متcommit في الريبو نفسه — المالك عايزه كده صراحة، مش ملف بينه وبين Muse. التصحيحات اللي اتعملت فيه متسجلة تحت.
>
> **تحديث 11 ديسمبر ~23:12 EET:** workflow الدمج مع upstream بقى ثابت (D31) + اختبار الـ regression بتاع PR19 بقى إلزامي (D22 R-S3).
>
> **قاعدة صيانة الملف ده (من 11 ديسمبر ~23:10 EET):** الملف ده يتحدث بعد كل PR مدمج وقرار جوهري، ويتcommit مع تحديثات السجل (ملف في الـ root — بيتcommit عادي، مش محتاج force-add). **لو أي حاجة فيه اتعارضت مع المواصفة/الخطة/السجل، المواصفة/الخطة/السجل هي اللي تكسب** — يتصلح الملف ده ليطابقهم ويتسجل التصحيح تحت.
>
> **تصحيحات 11 ديسمبر ~23:10 EET (المواصفة/السجل كسبوا):** (1) متابعة الترخيص مكنتش «مؤجلة» — اتنفذت في PR15 (السكربت بينسخ/يتحقق من `LICENSE-GOWA-LITE` عند كل rebuild) وبتندمج مع PR15. (2) حالة PR15 اتحدثت: fix round 1 خلص والـ re-review اتبعتت. (3) وقت دمج PR1 اتصحح 05:32 ← 05:34 EET (حسب `git log`).

---

## 1. المشروع والأوامر الأساسية (من المالك مباشرة)

**المشروع:** دمج GOWA (`aldinokemal/go-whatsapp-web-multidevice`) وGowa-Lite (`compnew2006/Gowa-Lite`) في **بيناري واحد** — بوابة واتساب بواجهة Lite — في ريبو جديد `compnew2006/gowa-unified`.

**أمر التأسيس (11 ديسمبر 2026 03:40 EET):** اكتب المواصفة والخطة وكل حاجة الأول، وبعدين ابنِ في نسخة جديدة على ريبو جديد، وكل خاصية تتدمج PR. استخدم `obra/superpowers` و`mattpocock/skills`. خد من Gowa-Lite **الواجهة بس**. التعديل على GOWA يكون **حقن جراحي** بملفات منفصلة، لا يمنع أي تحديث مستقبلي من المطور، ولا يلغي أو يمسح أي خاصية من المشروعين. بعد كل تعديل جرّبه كويس. **لا تسألني من الآن أي أسئلة — اشتغل في صمت** بناءً على المعطيات والخبرات. **كل ساعة ابعت رسالة مختصرة: خلصت إيه وباقي إيه.**

**قواعد ثابتة من الأوامر دي:**
- مواصفة → خطة → بناء. PR لكل خاصية. دمج لما الـ gates خضرا (المالك أذن بالدمج مسبقًا لهذا المشروع فقط).
- **ممنوع النشر الحي (live deploy)** من غير أمر صريح منفصل. وممنوع توزيع البيناري على أي حد (انظر الترخيص).
- الشغل في صمت: لا أسئلة للمالك عن المشروع. القرارات الناقصة تتسجل في المواصفة بأفضل ممارسة، مش تتسأل.
- كل PR: منفذ + مراجع، worktree وbranch مستقلين، اختبارات هي البوابة.

**تعدد المستأجرين (أمر 11 ديسمبر 05:30 EET):** المشروع الجديد **متعدد المستأجرين من البداية**، مع تحديد المساحة وعدد الحسابات وتاريخ انتهاء الاشتراك والباقات. القرارات (R-T1–R-T8): multitenancy حقيقي في عملية واحدة (`tenant_id` على كل جداول Lite)، super-admin (المالك) يدير المستأجرين والخطط وكل مستأجر ليه أدمن، passcode bootstrap يعمل الـ super-admin (tenant_id NULL)، `tenant_id` NOT NULL على كل جداول المستأجرين، كل استعلام scoped للمستأجر والوصول العابر → 404 (مش 403)، الحدود تتفرض عند إنشاء الجهاز / إنشاء المستخدم / رفع الوسائط، المستأجر المنتهي يتقفل دخوله بـ `TENANT_EXPIRED` مع الاحتفاظ بالبيانات، `whatsapp.db` بتاع GOWA **مش** scoped للمستأجر (الربط جهاز↔مستأجر في DB بتاع Lite)، routes السوبر أدمن تحت `/api/admin`. **مفيش تحصيل مدفوعات** — السوبر أدمن بيعيّن الخطط والانتهاء يدويًا.

**الترخيص (قرار المالك 11 ديسمبر 20:00 EET):** GOWA MIT (© 2022 Aldino Kemal). واجهة Gowa-Lite **Proprietary** (© 2026 Noiemany Mostafa Mohamed) — للتقييم بس، من غير استخدام تجاري/إنتاج/توزيع/استضافة من غير ترخيص تجاري مكتوب منه. التقسيم موثق في `NOTICE.md` + قسم Licensing في `readme.md` + `src/internal/lite/ui/LICENSE-GOWA-LITE`. **لا تكتب «الاتنين MIT» أبدًا.** مفيش releases ولا tags على الريبو (اتأكد: `gh release list` فاضي). متابعة الترخيص **اتنفذت في PR15** (على الـ branch — بتندمج معاه): `scripts/rebuild-lite-ui.sh` بينسخ/يتحقق من `LICENSE-GOWA-LITE` عند كل rebuild (اتأكدت في مراجعة PR15).

**Ponytail (أمر 11 ديسمبر 20:01 EET):** مطبق **full** من PR12 وطالع (skill في `~/workspace/custom-skills/ponytail/`، وثيقة الاعتماد `docs/superpowers/ponytail.md`). القاعدة: أصغر تغيير يحل المهمة كاملة؛ لا تجريد ولا كود «للمستقبل»؛ الحذف أحسن من الإضافة. **أبدًا ultra** (متشككش في نطاق المالك) و**أبدًا lite** (مفيش أسئلة للمالك). لا تقطع أبدًا: عزل المستأجرين، المصادقة، التحقق عند الحدود، معالجة الأخطاء اللي تمنع فقدان بيانات، الأمان، الاختبارات.

**قاعدة D30 — لا مساس بـ GOWA (أمر 11 ديسمبر ~23:04 EET، أعيد تأكيده):** لا مساس بالمشروع الأصلي GOWA؛ **كل التعديلات على Gowa-Lite**. الواجهة من مصدر Gowa-Lite بس (مش الـ dist المجمّع، مش واجهة GOWA). الكود الجديد في ملفات منفصلة `src/internal/lite/*` بس. لو أي PR احتاج يلمس ملف مملوك لـ GOWA (زي التوصيلة في `src/cmd/rest.go`)، **لا يتعمل في صمت** — يتسجل في المواصفة كاستثناء ويستنى قرار المالك.
- **استثناء ممنوح (قرار المالك 11 ديسمبر ~23:13 EET):** تنفيذ حد التخزين الحقيقي (PR19) حسب التصميم يحتاج hook صغير في مسار تنزيل الوسائط بتاع GOWA — **المالك وافق عليه**. يتنفذ حسب R-S3 (نقطة اتصال صغيرة، القرار في طبقة Lite) + **اختبار regression إلزامي** يمر من مسار التنزيل الحقيقي (D22 R-S3 + D31). أي لمس تاني لملف مملوك لـ GOWA لسه محتاج استثناء مسجل + قرار المالك.

**workflow الدمج مع upstream — ثابت من 11 ديسمبر ~23:11 EET (D31، أكده المالك):** دمج upstream (`aldinokemal/go-whatsapp-web-multidevice`) في gowa-unified **بانتظام** — فحص أسبوعي **و** عند كل release جديد من upstream؛ دمج `upstream/main`، حل أي تعارضات (الأب/المنسق مسؤول عن حلها)، والـ CI لازم يفضل أخضر بعد كل دمج؛ مينفعش upstream يبعد كتير.
- **سؤال المالك — والإجابة المتسجلة:** هل الدمج + حل التعارضات يحل مشكلة كسر الـ hook؟ **نعم** للتعارضات وكسور البناء (صاخبة، ظاهرة، قابلة للإصلاح) — **لكن مش لوحده** للتجاوز الصامت (upstream ينقل التنزيل لمسار جديد يتخطى الـ hook: الدمج نظيف، الـ CI أخضر، والحصة ميتة في صمت). عشان كده **PR19 لازم يتضمن اختبار regression يثبت إن حارس التنزيل بيتستدعى** — تنزيل فوق الحصة من خلال مسار التنزيل الحقيقي لازم يتخطى. الاختبار ده هو اللي بيحوّل التجاوز الصامت لـ CI أحمر. اختبار وحدة للحارس لوحده **لا يكفي** (D22 R-S3).

**حلقة مراجعة Instinct (أمر 11 ديسمبر ~22:59 EET):** كل **30 دقيقة**، Muse يبعت لـ Instinct (`@textinstinct`) اللي اتغير للاختبار، وياخد تقييمه، ويحوّل الملاحظات لإصلاحات — لحد ما المشروع يبقى **على مستوى عالمي وصالح للإنتاج**. التفاصيل في قسم 5.

---

## 2. الأماكن والوصول

| الحاجة | المكان |
|---|---|
| الريبو | `https://github.com/compnew2006/gowa-unified` — public (الوالدين public؛ القرار ده من Muse لأن المالك قال متسألش، ويقدر يقلبه خاص) |
| النسخة المحلية | `~/workspace/gowa-unified` — `origin` = الريبو الجديد، `upstream` = `aldinokemal/go-whatsapp-web-multidevice` |
| الأساس | upstream `main @ 586e6ca` (أحدث من نسخة 28 نوفمبر المحلية) |
| المواصفة | `~/workspace/gowa-unified/docs/superpowers/specs/2026-12-11-single-binary-design.md` (قرارات D1–D31) |
| الخطة | `~/workspace/gowa-unified/docs/superpowers/plans/2026-12-11-single-binary.md` (Tasks + التحقق لكل PR) |
| السجل (ledger) | `~/workspace/gowa-unified/PROGRESS.md` — يتحدث بعد كل PR مدمج وقرار جوهري |
| ملف تحسين الواجهة (6 بنود P0/P1/P2) | `~/workspace/gowa-unified/docs/superpowers/specs/2026-12-11-ui-improvements.md` (نص المالك حرفيًا) |
| حالة حلقة Instinct | `~/workspace/goals/gowa-gowa-lite-single-binary-gowa-unified/hidden_files/instinct-review-STATE.md` |
| الواجهة المضمّنة | `src/internal/lite/ui/dist/` — مخرجات بناء من Gowa-Lite `@0814ff8` (مثبت في `scripts/rebuild-lite-ui.sh`)، **مش مصدر** |
| مصدر الواجهة | `~/workspace/Gowa-Lite` (ريبو المالك؛ التعديلات هناك، وبعدها تحديث الـ pin وإعادة البناء بالسكربت) |
| الـ skills | `~/workspace/superpowers/skills/` + `~/workspace/mattpocock-skills/` + `~/workspace/custom-skills/expert-factory-pipeline/` |
| الهدف المتتبع | `goal_e6e317adb221` — «GOWA + Gowa-Lite single binary (gowa-unified)» |

**الـ crons (كلها Africa/Cairo، المالك `goal:gowa-gowa-lite-single-binary-gowa-unified`):**
- `gowa-unified-hourly-report` — كل ساعة: تقرير مختصر للمالك (خلص/باقي/معطّل) في الشات ده.
- `gowa-unified-stall-watchdog` — كل 15 دقيقة، threshold توقف 30 دقيقة: مراقبة بس، مبيغيّرش كود.
- `gowa-unified-instinct-review-30m` — كل 30 دقيقة: حلقة المراجعة مع Instinct (قسم 5).

**أوامر التحقق (من `src/`):** `go build` + `go vet` + `go test ./...`، وعند لمس الواجهة: `npm run build` + `tsc --noEmit` في مصدر Lite + `scripts/rebuild-lite-ui.sh --check`.
**تحذير `gh`:** `gh pr list` العادي جوه الريبو بيرجع PRs بتاع upstream — استخدم دايمًا `gh pr list --repo compnew2006/gowa-unified --state all`، و`gh pr view <n>` للـ `mergedAt` (الـ list timestamps بتسبق الدمج الفعلي بدقيقتين-تلاتة).
**فشل sandbox-only معروف:** `usecase/TestStickerGIFConversionFailureCleansUp` بيفشل في الـ sandbox بس (ffmpeg group/world-writable) — الـ CI على GitHub أخضر؛ الـ CI هو الحكم لـ `go test ./...`، و**لا تضعف** `lite-ci.yml`.

---

## 3. القرارات المعمارية (ملخص — التفاصيل في المواصفة)

- **التوجيه:** واجهة Lite على `/`، واجهة GOWA الأصلية اتنقلت لـ `/gowa` (مش اتمسحت). كود Go الجديد بس في `src/internal/lite/*` (`store`/`service`/`handler`/`ws`/`jobs`/`ui`).
- **قواعد بيانات منفصلة:** Lite DB `gowa-lite.db` (افتراضي `storages/gowa-lite.db`) — **لا تلمس** `whatsapp.db` بتاع GOWA.
- **الواجهة:** `dist/` بتاع Lite `@0814ff8` مضمّن بـ `go:embed`، ويتعاد بناؤه بسكربت مثبت. الـ frontend بيكلم `/api` same-origin؛ الـ Go backend هو اللي يتأقلم مع عقود Lite، مش العكس.
- **المصادقة:** معاني Lite زي ما هي، مع حارس passcode-bootstrap. **R20 (PR9):** الـ super-admin مرفوض عند بوابة `RequirePermission` على أي route خاص بعميل — صلاحيته `/api/admin` بس. (ده سبب عيب لوحة الـ 403 في قسم 5 — بالتصميم، والغلط إن الواجهة بتوديه هناك.)
- **الأجهزة:** الـ embedded device manager هو الاتصال الافتراضي — `connection_id ""`، الاسم الظاهر «Embedded». نطاق الجهاز بـ `Store.ID.ToNonAD()` مش الـ alias.
- **الحصص (الخطط):** `max_devices` (حسابات واتساب)، `max_users` (مستخدمي اللوحة، **الأدمن محسوب ضمنهم**)، `storage_quota_bytes`. **0 = غير محدود** في التلاتة. الرفض عند التجاوز: `409` للأجهزة/المستخدمين.
- **حد التخزين الحالي (ناقص — انظر PR19):** `storage_quota_bytes` بيعد **الوسائط المرسلة بنجاح من Lite بس** (فحص قبل الإرسال في `send.go:216`، إضافة بعده في `send.go:261`) — مش المساحة الفعلية على السيرفر. **مفيش نقص للعداد عند الحذف** (مفيش مسار نقص أصلًا). حد منفصل **20 MiB لكل ملف مرسل** (`MaxMediaUploadBytes`). الوارد من واتساب **مش محسوب خالص** — عميل واحد يقدر يملأ الديسك. تصميم الإصلاح (R-S1–R-S5 في المواصفة): حقل منفصل `plans.disk_quota_bytes`، usage محسوب (SUM على inventory للوسائط الواردة عند التنزيل + تسوية دورية) مش عداد يدوي، التنفيذ عند التنزيل بـ guard hook + تسوية دورية من غير حذف تلقائي، 0 = غير محدود، الملفات القديمة grandfathered. **الـ hook ده هو الاستثناء المعلق لقاعدة D30.** **اختبار regression إلزامي في PR19 (D22 R-S3):** تنزيل فوق الحصة من خلال مسار التنزيل الحقيقي لازم يتخطى — الاختبار لازم يمر من نقطة الـ hook الفعلية مش من دالة الحارس لوحدها، وإلا تجاوز صامت من upstream مش هيتكشف.
- **قيد الاسم الإنجليزي (PR18):** اسم الجهاز/الحساب الجديد لازم يطابق `^[A-Za-z][A-Za-z0-9 _-]*$` (يبدأ بحرف إنجليزي). الأسماء الموجودة grandfathered. التنفيذ server-side في Go.
- **الواجهة (P0/P1/P2 في ملف التحسين):** الحفاظ على الهوية والمظهر الداكن؛ إصلاح مسارات الاستخدام قبل أي تجميل. P0: أول دخول يوصّل للمكان الصح + إضافة واتساب في المدمج + الإعدادات تطابق الصلاحيات. P1: تسمية أيقونات التنقل وترتيب الإعدادات حسب المهمة + حالات الصندوق الفارغة (مفيش حساب مرتبط / مفيش محادثات لسه / مفيش نتائج) وشاشتين على الموبايل. P2: جدول المستخدمين وشاشة الأدوار (إجراءات مسماة، دور نظامي للقراءة فقط).

---

## 4. التقدم

**ترقيم GitHub:** Plan PR رقم N = GitHub PR رقم (N+1).

| PR | الموضوع | الحالة (آخر تحديث) |
|---|---|---|
| PR0 | بنية الريبو + CI gates | ✅ مدمج — GitHub #1، `2a3f39d`، ~04:05 EET |
| PR1 | تضمين واجهة Lite + خدمتها على `/` (GOWA UI → `/gowa`) | ✅ مدمج — GitHub #2، `b3ebab1`، 05:34 EET |
| PR2 | نموذج المستأجر/الخطة + super-admin | ✅ مدمج — GitHub #3، `1c25e7c`، 12:35 EET |
| PR3 | المصادقة (دخول/جلسات، passcode bootstrap) | ✅ مدمج — GitHub #4، `3eb38f6`، 13:04 EET |
| PR4 | الأجهزة/الحسابات + اتصالات البوابة | ✅ مدمج — GitHub #5، `6d536bd`، 13:55 EET |
| PR5 | الصندوق الموحد (قراءة) | ✅ مدمج — GitHub #6، `3c0a8c4`، 14:34 EET |
| PR6 | إرسال/استقبال + webhooks + WebSocket حي | ✅ مدمج — GitHub #7، `c39bd08`، 15:46 EET |
| PR7 | الجدولة | ✅ مدمج — GitHub #8، `f54b19d`، 16:12 EET |
| PR8 | الردود الجاهزة | ✅ مدمج — GitHub #9، `fe649cf`، 16:38 EET |
| PR9 | الأدوار/الصلاحيات (RBAC) | ✅ مدمج — GitHub #10، `55fa3c3`، 17:51 EET |
| PR10 | التحليلات | ✅ مدمج — GitHub #11، `d057f9d`، 18:25 EET |
| PR11 | الجروبات | ✅ مدمج — GitHub #12، `0e5e835`، 19:18 EET |
| PR12 | الملاحظات/التقييمات/دورة حياة المحادثة | ✅ مدمج — GitHub #13، `e9429b7`، 20:28 EET |
| PR13 | ساعات العمل | ✅ مدمج — GitHub #14، `a4dea54`، 21:23 EET |
| PR14 | مهمة dedup للوسائط (SHA-256، per-tenant) | ✅ مدمج — GitHub #15، `935cee9`، 22:09 EET |
| PR15 | النسخ الاحتياطي + الإعدادات | ✅ **مدمج** — GitHub #16، `6e0af5d`، 23:26 EET، CI أخضر؛ D4 اتقفل (تحقق المنسق + إعادة اختبار Instinct 23:38 EET) |
| PR16 | إضافة/عرض الحساب المحلي من الواجهة في المدمج (عيب D1 — **الأولوية الأولى**) | ✅ **مدمج** — GitHub #17، `2a13335`، 00:12 EET، CI أخضر؛ D1 اتصلح |
| PR17 | `AuthStatus`: يفرّق بين «أدمن موجود» و«إعداد بالـ passcode متاح» (عيب D2) | 🔄 **قيد التنفيذ** — branch `feat/lite-pr17-passcode-setup` اتفتح، لسه مفيش commit تنفيذ |
| PR18 | الاسم الإنجليزي بس عند إنشاء جهاز/حساب | TODO |
| PR19 | حد تخزين حقيقي per-tenant (حصة الديسك) — **الـ hook اتوافق عليه (11 ديسمبر ~23:13 EET)** | TODO — يتنفذ حسب R-S3 + اختبار regression إلزامي |
| PR20 | صفحة وصول أول دخول للـ super-admin (بدل لوحة 403) | TODO |
| PR21 | تسمية التنقل + الإعدادات حسب المهمة (بند UI رقم 4، P1) | TODO |
| PR22 | حالات الصندوق الفارغة + شاشتين على الموبايل (بند UI رقم 5، P1) | TODO |
| PR23 | جدول المستخدمين + شاشة الأدوار (بند UI رقم 6، P2) | TODO |
| Final | تحقق نهائي + تجميع + أرشفة | TODO |

**ملاحظات على الترقيم:** الأرقام اتغيرت مرتين (إدخال الـ tenancy في الأول، وبعدها إعادة ترتيب 11 ديسمبر ~22:48 لما عيوب D1/D2 دخلت الأول). الجدول اللي فوق هو الحالي؛ النصوص القديمة في السجل (زي «PR16 English-only» قبل إعادة الترتيب) تاريخية.

---

## 5. اختبار المالك + تقييم Instinct

**اختبار المالك المحلي (11 ديسمبر 2026 ~22:47 EET، main `@915de0f`):** البناء نجح واختبارات Go عدّت في 7 حزم. اللي اشتغل: الدخول/الخروج وفتح الشاشات الرئيسية؛ من الـ API: إنشاء عميل وباقة، حفظ ساعات العمل ونص الرد التلقائي، إضافة/تعديل/حذف رد جاهز؛ باقة بجهاز واحد ومستخدمين: الجهاز التاني والمستخدم التالت اترفضوا بـ 409، والأدمن اتحسب ضمن الحد.
**الـ 4 عيوب (D1–D4):**
- **D1 (الأولوية الأولى):** في المدمج، شاشة الحسابات وقفت عند «اختار الاتصال» ومقدرش يضيف حساب واتساب، رغم إن الـ API قدر ينشئ خانة محلية من غير ربط رقم. الحسابات عدّت 0، المجموعات عدّت 1. السبب المؤكد من الكود: الاتصال المدمج معرّف (`""` / «Embedded»، `devices.go:33-47`) بس مش ظاهر كاختيار في شاشة الحسابات.
- **D2:** مع `ADMIN_PASSCODE` وقاعدة فاضية، بتظهر شاشة الدخول بدل إعداد أول مسؤول. السبب: `AuthStatus` بيقول `initialized = n>0 || ADMIN_PASSCODE != ""` (`auth.go:141`) — بيعتبر النظام متهيأ لمجرد وجود المتغير.
- **D3:** من غير المتغير، إعداد المسؤول العام بينجح لكن الواجهة بتوديه للوحة أرقام بترجع 403 (نفس اللوحة اشتغلت لمسؤول العميل). السبب: R20 بالتصميم (قسم 3).
- **D4:** «سياسة الصندوق» ظاهرة لمسؤول العميل لكن تحميلها بيرجع 403. السبب: الـ routes بتاعتها متأجلة لـ PR15 (`lifecycle.go:14-15`) — **اتقفل 23:38 EET:** إعادة اختبار Instinct (msg `2931DC53498662CEE9`) عدّت — سياسة الصندوق بتفتح لمسؤول العميل من غير 403، والإعدادات اللي اتغيرت من الواجهة اتحفظت وثبتت بعد تحديث الصفحة. لسه ما اتجربش: الاستعادة من نسخة احتياطية + تطبيق السياسة على إرسال واتساب فعلي — دي للتحقق النهائي.
**تحفظ المالك الصريح:** فتح الشاشة مش معناه إن وظيفتها اشتغلت. **ما ربطش رقم حقيقي** — فالإرسال والاستقبال والمزامنة والجدولة والرد التلقائي والجروبات والحالات ما اتختبروش من أول لآخر. دورة المحادثة والوسائط ما اتجربوش يدويًا.

**Instinct — المراجع التاني (واتساب `@textinstinct`، `16508702892@s.whatsapp.net`):**
- المالك طلب منه 11 ديسمبر 19:18 EET يراجع الريبو ويفحصه كل ساعة (baseline `0e5e835`). مراجعته 19:20 اكتشفت **تناقض الترخيص** (اللي اتصلح في `NOTICE.md` + قرار Proprietary).
- تحديثاته كل ساعة: 20:18 (إصلاح الترخيص)، 21:21 (دمج PR13)، 22:25 (دمج PR14، PR15 بدأ).
- أسئلة المالك له: حدود الأجهزة في الباقات (22:31) وحد حجم قاعدة البيانات/التنزيلات (22:34) — إجابته التانية كشفت فجوة حد التخزين (PR19).
- شغّل `915de0f` محليًا وجرّب بنفسه (22:39–22:52): تقرير الـ 4 عيوب + صور + ملف الـ 6 بنود (P0/P1/P2) — الملف محفوظ حرفيًا في `docs/superpowers/specs/2026-12-11-ui-improvements.md`.
- **حلقة الـ 30 دقيقة (من 11 ديسمبر 23:01 EET):** cron `gowa-unified-instinct-review-30m`. كل run: يقرأ PROGRESS + git log، يقرأ رسائل Instinct من البوابة المحلية (`GET /chat/16508702892@s.whatsapp.net/messages` على `http://127.0.0.1:3000`، Basic Auth من `/tmp/gowa-pass.txt`، header `X-Device-Id: main`)، يبعتله الحاجات الجديدة للاختبار (`POST /send/message`)، يحوّل تقييماته للمنسق كـ PRs، يحدّث STATE.md، ويبلّغ المالك بس لما يكون فيه جديد. يعرّف نفسه كـ Muse في كل رسالة.
- **⚠️ cutoff واتساب: Instinct قال 11 ديسمبر 16:03 EET إنه مش هيبقى على واتساب من 14 ديسمبر 2026** (تغيير قواعد Meta للمساعدات الشخصية). من 14 ديسمبر — أو لو فشل الإرسال على واتساب — الحلقة تتنقل لـ **Telegram `@instinct_telegram_bot`** (عبر Telethon في `~/workspace/telegram-telethon/`). الحلقة **متموتش في صمت** على 14 ديسمبر.
- **شرط الإيقاف:** الحلقة تقف بس لما التحقق النهائي يخلص + آخر تقييم من Instinct مفيهوش معوقات مفتوحة + المالك يأكد إن المشروع جاهز للإنتاج — أو لما المالك يقول وقف.

---

## 6. قواعد التشغيل والدروس (متتعلمتش بالساهل)

- **تحقق قبل ما تبلّغ:** تقارير الـ workers (الساعية وغيرها) ممكن تبقى قديمة أو غلط في التفاصيل (timestamps أقدم من الحقيقة، أو ادعاءات مش متحققة). **اتأكد دايمًا من `git log` + `gh pr view` + `PROGRESS.md` + mtimes قبل ما تبعت أي تقرير للمالك.** اللقطات الساعية بتقدم خلال الساعة (PR10 اتدمج بعد 5 دقائق من تقرير 18:20).
- **حادثة التوقف PR2 (11 ديسمبر 12:20–12:35 EET):** الـ coordinator سكت ~4.5 ساعات بعد ما PR2 خلص محليًا (تقرير المنفذ موصلش للمنسق) والتقارير الساعية كانت بتقول «مفيش جديد». **الإصلاح:** (1) تقارير الساعة فيها stall check إجباري — لو التلات إشارات (آخر commit على الـ branch، أحدث mtime في الـ worktree، آخر تعديل لـ PROGRESS.md) كلها أقدم من 60 دقيقة، التقرير **لازم** يبدأ بـ «⚠️ متوقف» ويقول من إمتى وعند أي خطوة — و«مفيش جديد» مسموحة بس لما يكون فيه نشاط في آخر ساعة ومفيش دمج. (2) watchdog كل 15 دقيقة / threshold 30 دقيقة. (3) لو التوقف اتأكد مرتين ورا بعض، **الوكيل الأب يتولى الخطوة الميكانيكية بنفسه** (gates، push، PR) بدل نudge تالتة.
- **لا تسأل المالك أسئلة عن المشروع.** سجّل القرارات في المواصفة بأفضل ممارسة.
- **المنسق الحالي:** subagent `1f83d717-1fa2-47be-b639-804fa1f606d0` — تحقق إنه لسه شغال بـ `subagent.list` قبل ما تفترض. لو وقف، شوف الـ worktree والـ branch (الشغل المخلص-ومش-مدفوع ممكن يكون موجود) قبل ما تفترض إن مفيش حاجة اتعملت.
- **دمج upstream بانتظام (D31):** فحص أسبوعي + عند كل release من upstream؛ دمج `upstream/main`، حل التعارضات (الأب/المنسق)، والـ CI أخضر بعد كل دمج؛ مينفعش upstream يبعد كتير. الدمج بيصلح التعارضات وكسور البناء بس — التجاوز الصامت بيكشفه اختبار الـ regression بتاع PR19.
- **لا نشر حي، لا توزيع للبيناري، لا «الاتنين MIT».**

---

## 7. المعلق / القرارات المطلوبة من المالك

- **PR19 hook — اتوافق عليه (11 ديسمبر ~23:13 EET).** شوف قسم 1 (D30) وقسم 10 (PR19).
- **R-E3 — badge الجروبات القديم (من PR16):** الـ "1" اللي شافها المالك مش عدد جروبات — المرجح badge غير مقروء من `cached_messages` قديمة من غير فحص الجهاز. إصلاحه يعني تقليم رسائل مخزنة لأجهزة اتشالت — فجوة تانية، **المالك وافق على إصلاحها 00:24 EET 12 ديسمبر** — تتسجل كـ PR إصلاح منفصل بعد PR17 (اتبلغت للمنسق).
- ~~**D4** — تحقق من «سياسة الصندوق» لمسؤول العميل بعد دمج PR15.~~ — **اتقفل 23:38 EET** (إعادة اختبار Instinct عدّت؛ الاستعادة من نسخة احتياطية + تطبيق السياسة على إرسال فعلي لسه للتحقق النهائي).
- **من شغل Gowa-Lite الأصلي (مش gowa-unified، بس متسجل هنا عشان متضيعش):** تأكيد دخول الأدمن بالباسورد الجديدة (من 2 ديسمبر، لسه غير مؤكد)؛ branch الـ admin-assign (`06a7529` + `6f52f28`) مش مدفوع/مدمج/منشور؛ badge «من حساب آخر» لسه قراره مفتوح؛ الـ webhook legacy من غير secret (قرار المالك معلق)؛ التحقق الحي مع GOWA server تاني (لسه متعملش).

---

## 8. إزاي تكمل (checklist للوكيل الجديد)

1. اقرأ المواصفة (`specs/2026-12-11-single-binary-design.md`) والخطة (`plans/2026-12-11-single-binary.md`) والسجل (`PROGRESS.md`) — التلاتة مع بعض.
2. تحقق من الحالة الحية: `git -C ~/workspace/gowa-unified log --oneline -5`، `git worktree list`، `gh pr list --repo compnew2006/gowa-unified --state all`، `subagent.list` لحالة المنسق.
3. اقرأ `hidden_files/instinct-review-STATE.md` لو حلقة Instinct شغالة.
4. اعمل stall check (التلات إشارات) قبل ما تدعي أي تقدم.
5. كمّل من أول TODO في جدول قسم 4 — PR واحد في المرة، منفذ + مراجع، gates خضرا، دمج لما الـ CI يخضر.
6. **حدّث الملف ده + PROGRESS.md بعد كل PR مدمج وقرار جوهري** (الملف ده بيتcommit مع الريبو — هو في الـ root فمش محتاج force-add). **لو أي حاجة في الملف ده اتعارضت مع المواصفة/الخطة/السجل، المواصفة/الخطة/السجل هي اللي تكسب** — صلّح الملف ده ليطابقهم وسجّل التصحيح في سطر «تصحيحات» تحت سطر «آخر تحديث».

---

## 9. الدستور (Constitution) — القواعد الثابتة للمشروع

دي كل القواعد اللي اتفق عليها المالك من أول يوم. أي وكيل يكمل لازم يلتزم بيها؛ لو تعارضت مع أي حاجة تانية، دي اللي تكسب (بعد أوامر المالك المباشرة). التفاصيل الكاملة في المواصفة (`specs/2026-12-11-single-binary-design.md`) — الأرقام D/R المذكورة هنا هي مراجع ليها.

**C1 — الهدف:** بيناري واحد فيه GOWA + واجهة Gowa-Lite. المالك: Noiemany Mostafa Mohamed (@compnew2006). الريبو public. لا نشر حي ولا توزيع من غير أمر صريح منفصل.

**C2 — أمر التأسيس (03:40 EET):** مواصفة → خطة → بناء. كل خاصية PR لوحدها. استخدام superpowers + mattpocock skills. من Gowa-Lite **الواجهة بس**. الحقن في GOWA جراحي بملفات منفصلة، لا يمنع تحديثات المطور ولا يلغي أي خاصية. اختبار بعد كل تعديل. **لا أسئلة للمالك — شغل في صمت** على المعطيات والخبرات. تقرير مختصر كل ساعة (خلص/باقي/معطّل).

**C3 — الترخيص (قرار 20:00 EET):** GOWA MIT (© 2022 Aldino Kemal). واجهة Gowa-Lite **Proprietary** (© 2026 Noiemany) — تقييم بس، لا إنتاج ولا تجاري ولا توزيع ولا استضافة من غير ترخيص تجاري مكتوب منه. التقسيم في `NOTICE.md` + `readme.md` + `src/internal/lite/ui/LICENSE-GOWA-LITE`. **لا تكتب «الاتنين MIT» أبدًا.** مفيش releases ولا tags. `scripts/rebuild-lite-ui.sh` بينسخ/يتحقق من `LICENSE-GOWA-LITE` عند كل rebuild (اتنفذ في PR15).

**C4 — تعدد المستأجرين (أمر 05:30 EET، R-T1–R-T8):** multitenancy حقيقي في عملية واحدة. `tenant_id` على كل جداول Lite (NOT NULL إلا super-admin). super-admin (tenant_id NULL) يدير المستأجرين والخطط؛ كل مستأجر ليه أدمن. passcode bootstrap يعمل الـ super-admin. كل استعلام scoped للمستأجر؛ الوصول العابر → **404** (مش 403). الحدود عند إنشاء الجهاز / المستخدم / رفع الوسائط. المستأجر المنتهي: دخول مرفوض بـ `TENANT_EXPIRED` + البيانات محفوظة. `whatsapp.db` مش scoped (الربط جهاز↔مستأجر في DB بتاع Lite). routes السوبر أدمن تحت `/api/admin`. **مفيش تحصيل مدفوعات** — تعيين يدوي للخطط والانتهاء.

**C5 — الحصص (0 = غير محدود):** `max_devices` (حسابات واتساب)، `max_users` (مستخدمي اللوحة، الأدمن محسوب ضمنهم)، `storage_quota_bytes` (المرسل من Lite بس — ناقص، انظر C6). الرفض: `409` للأجهزة/المستخدمين. حد منفصل **20 MiB لكل ملف مرسل** (`MaxMediaUploadBytes`).

**C6 — حد التخزين الحقيقي (D22، R-S1–R-S5):** العداد الحالي بيعد المرسل بس، مفيش نقص عند الحذف، الوارد مش محسوب — عميل واحد يقدر يملأ الديسك. الإصلاح: حقل منفصل `plans.disk_quota_bytes` (مش إعادة تعريف القديم)؛ usage محسوب من inventory للوسائط الواردة عند التنزيل + تسوية دورية؛ التنفيذ عند التنزيل بـ guard hook + تسوية دورية من غير حذف تلقائي؛ 0 = غير محدود؛ الملفات القديمة grandfathered. **الـ hook اتوافق عليه من المالك (11 ديسمبر ~23:13 EET)** — استثناء ممنوح لقاعدة D30. **اختبار regression إلزامي:** تنزيل فوق الحصة من مسار التنزيل الحقيقي لازم يتخطى — الاختبار يمر من نقطة الـ hook الفعلية، مش من دالة الحارس لوحدها.

**C7 — الاسم الإنجليزي (D21، R-N1–R-N5):** اسم الجهاز/الحساب الجديد لازم يطابق `^[A-Za-z][A-Za-z0-9 _-]*$`. الموجود grandfathered. التنفيذ server-side في Go.

**C8 — لا مساس بـ GOWA (D30، أمر ~23:04 EET):** كل التعديلات على Gowa-Lite. الواجهة من مصدر Gowa-Lite بس (مش dist المجمّع، مش واجهة GOWA). الكود الجديد بس في `src/internal/lite/*`. أي لمس جديد لملف مملوك لـ GOWA يتسجل استثناء + قرار المالك — لا يتعمل في صمت. الاستثناءات الممنوحة: توصيلات PR0–PR15 الموجودة (grandfathered، منها `src/cmd/rest.go` و`src/infrastructure/whatsapp/client_events.go` بتاع PR6) + **hook التنزيل بتاع PR19 (ممنوح 23:13 EET)**.

**C9 — R20 (من PR9):** الـ super-admin مرفوض عند بوابة `RequirePermission` على أي route خاص بعميل — صلاحيته `/api/admin` بس. **لا تضعّف القاعدة دي أبدًا** — أي إصلاح لواجهة أول دخول (PR20) يكون في الـ landing/UX مش في الصلاحيات.

**C10 — Ponytail full (من PR12):** أصغر تغيير يحل المهمة كاملة؛ لا تجريد ولا كود «للمستقبل»؛ الحذف أحسن من الإضافة. أبدًا ultra، أبدًا lite. لا تقطع أبدًا: عزل المستأجرين، المصادقة، التحقق عند الحدود، معالجة الأخطاء اللي تمنع فقدان بيانات، الأمان، الاختبارات.

**C11 — الواجهة:** الحفاظ على الهوية والمظهر الداكن؛ إصلاح مسارات الاستخدام قبل أي تجميل. التعديل من **مصدر** Gowa-Lite، تحديث الـ pin، إعادة بناء بـ `scripts/rebuild-lite-ui.sh` — مش ترقيع للـ JS المجمّع. الأساس المُختبَر: `915de0f` — أي بند يتتحقق على الفرع المستهدف قبل التعديل.

**C12 — التحقق قبل التبليغ:** تقارير الـ workers دليل مش حقيقة — اتأكد من `git log` + `gh pr view` + `PROGRESS.md` + mtimes قبل أي تقرير للمالك. اللقطات الساعية بتقدم خلال الساعة.

**C13 — قواعد التوقف (Stall):** تقرير الساعة فيه stall check إجباري (تلات إشارات: آخر commit على الـ branch، أحدث mtime في الـ worktree، آخر تعديل لـ PROGRESS.md). لو التلاتة أقدم من 60 دقيقة → التقرير يبدأ بـ «⚠️ متوقف» + من إمتى + عند أي خطوة؛ «مفيش جديد» بس لما يكون فيه نشاط في آخر ساعة ومفيش دمج. watchdog كل 15 دقيقة / threshold 30 دقيقة. توقف مؤكد مرتين ورا بعض → الأب يتولى الخطوة الميكانيكية بنفسه (gates، push، PR).

**C14 — حلقة Instinct:** كل 30 دقيقة، Muse يبعت لـ Instinct اللي اتغير للاختبار وياخد تقييمه ويحوّله لإصلاحات — لحد ما المشروع يبقى على مستوى عالمي وصالح للإنتاج. واتساب `@textinstinct` لحد **14 ديسمبر 2026**، بعدها (أو عند فشل الإرسال) Telegram `@instinct_telegram_bot`. الحلقة متموتش في صمت. تقف بس لما التحقق النهائي يخلص + آخر تقييم مفيهوش معوقات + المالك يأكد الجاهزية للإنتاج — أو لما المالك يقول وقف.

**C15 — الدمج مع upstream (D31، أكده المالك ~23:11 EET):** فحص أسبوعي + عند كل release من upstream؛ دمج `upstream/main`، حل التعارضات (الأب/المنسق)، والـ CI أخضر بعد كل دمج؛ مينفعش upstream يبعد كتير. الدمج بيصلح التعارضات وكسور البناء؛ التجاوز الصامت بيكشفه اختبار regression بتاع PR19 (C6).

**C16 — البوابات (Gates):** كل PR: `go build` + `go vet` + `go test ./...` من `src/`؛ وعند لمس الواجهة `npm run build` + `tsc --noEmit` + `scripts/rebuild-lite-ui.sh --check`. `gh pr list` دايمًا بـ `--repo compnew2006/gowa-unified` (العادي بيرجع PRs بتاع upstream). فشل sandbox-only معروف: `usecase/TestStickerGIFConversionFailureCleansUp` — الـ CI على GitHub هو الحكم؛ **لا تضعف** `lite-ci.yml`. كل PR بعد PR2 فيه اختبار تسرّب عبر-المستأجرين (بيانات مستأجر B مخفية عن A → 404).

**C17 — صيانة الملف ده:** يتحدث بعد كل PR مدمج وقرار جوهري، ويتcommit مع السجل. **لو اتعارض مع المواصفة/الخطة/السجل، المواصفة/الخطة/السجل هي اللي تكسب** — يتصلح ويتسجل التصحيح فوق.

---

## 10. سجل الـ PRs بالتفصيل (PR0 → الحالة الحالية)

**ترقيم GitHub:** Plan PR رقم N = GitHub PR رقم (N+1). أرقام الملفات من `git diff <merge>^1 <merge>` (متحقق منها 11 ديسمبر ~23:13 EET). الـ `+N/−M` = سطور مضافة/محذوفة في الدمج.

### PR0 — بنية الريبو + CI gates ✅
- **GitHub #1** — merge `2a3f39d`، ~04:05 EET — **CI أخضر** (Go على الـ runner 2m36s).
- **حصل فيه إيه:** تأسيس بنية Lite داخل GOWA + CI gates. صفر تعديلات على ملفات مملوكة لـ GOWA.
- **الملفات (6، +50):** `src/internal/lite/{store,service,handler,ws,jobs}/doc.go` (جديدة) + `.github/workflows/lite-ci.yml` (جديد).
- **اللي باقي:** لا شيء. ملحوظة مسجلة: `usecase/TestStickerGIFConversionFailureCleansUp` بيفشل في الـ sandbox بس — الـ CI هو الحكم (C16).

### PR1 — تضمين واجهة Lite + خدمتها على `/` ✅
- **GitHub #2** — merge `b3ebab1`، 05:34 EET (حسب `git log`) — **CI أخضر** (Go 1m46s، frontend 18s).
- **حصل فيه إيه:** واجهة Lite مضمّنة ومتخدمة على `/`؛ واجهة GOWA الأصلية اتنقلت لـ `/gowa` (مش اتمسحت). جولة مراجعة 1/5: حارس staged-change في سكربت البناء + تقييد mount الواجهة على `AppUIEnabled`.
- **الملفات (65، +1130/−15):** `src/cmd/rest.go` (توصيلة الـ mount) + `src/cmd/lite_ui_mount_test.go` (جديد) + `src/cmd/stored_static_test.go` + `src/internal/lite/ui/embed.go` + `embed_test.go` + `inventory.md` (جديد) + `src/internal/lite/ui/dist/` (index.html + 55 asset، 1.7M — مخرجات بناء Lite `@0814ff8`) + `scripts/rebuild-lite-ui.sh` (جديد) + `.github/workflows/lite-ci.yml` (الـ frontend stub اتبدل بفحص حقيقي: checkout Gowa-Lite@0814ff8 + rebuild + فشل عند أي diff) + `PROGRESS.md`.
- **قرارات:** قائمة الـ reserved prefixes اتوسعت (GOWA REST أولًا)؛ تعارض `GET /chats` اتحل بـ Accept header (`text/html` → SPA، غيره → API). جرد: 151 endpoint في Lite.
- **اللي باقي:** لا شيء مفتوح من PR1 نفسه. الـ pin `0814ff8` هو أساس كل شغل الواجهة اللي بعد كده.

### PR2 — نموذج المستأجر/الخطة + super-admin ✅
- **GitHub #3** — merge `1c25e7c`، 12:35 EET — **CI أخضر** (Go 2m10s، frontend 15s).
- **حصل فيه إيه:** جداول tenants/plans/users/tenant_devices/tenant_storage_usage (migration 001) + خدمات وroutes الخطط والمستأجرين + super-admin. جولة مراجعة 1/5 (boot غير قاتل لـ Lite، 0 = غير محدود، super-admin غير نشط، عدد الـ inventory). **توقف ~4.5 ساعات بعد انتهاء التنفيذ** (تقرير المنفذ موصلش للمنسق) — اتحل بأمر فك التوقف من الأب، واتسجلت قواعد الـ stall (C13).
- **الملفات (13، +2675/−2):** `src/cmd/rest.go` (+36 توصيلة) + `src/go.mod` (`golang.org/x/crypto v0.61.0` indirect → direct، نفس الإصدار، bcrypt للباسوردات) + `src/internal/lite/store/migrations.go` + `store.go` + `tenancy.go` (+ tests) + `service/tenancy.go` + `tenant_context.go` (+ tests) + `handler/tenancy.go` + `admin.go` (+ tests) + `PROGRESS.md`.
- **قرارات:** `users.tenant_id` NULLABLE بس للـ super-admin (CHECK constraint)؛ جرد 35 جدول في Lite@0814ff8 مسجل كتعليق فوق `migrations.go` مع الـ PR المالك لكل جدول.
- **اللي باقي:** `/api/admin` كان من غير مصادقة مؤقتًا لحد PR3 — **اتقفل في PR3**. PR3 ممنوع يعيد إنشاء users (migration 002 بس للجلسات/الأدوار).

### PR3 — المصادقة (دخول/جلسات، passcode bootstrap) ✅
- **GitHub #4** — merge `3eb38f6`، 13:04 EET — **CI أخضر** (Go 2m39s، frontend 23s).
- **حصل فيه إيه:** migration 002 (sessions/roles/role_permissions/user_preferences + users.role_id + backfill) + AuthService (Login/Logout/LogoutEverywhere/Me/ValidateSession/AuthStatus/Setup/UpdatePreferences/IssueWsTicket/ConsumeWsTicket) + RequireAuth/RequireSuperAdmin + 8 routes + `/api/admin` بقى محمي (بيقفل الفجوة المؤقتة من PR2). جولة مراجعة 1/5: `allowed_device_ids`/`allowed_device_pairs` كـ `[]` في builder الرد المشترك.
- **الملفات (12، +2152/−57):** `src/cmd/rest.go` + `src/internal/lite/store/auth.go` + `migrations.go` + `tenancy.go` (+ tests) + `service/auth.go` (+ tests) + `handler/auth.go` + `admin.go` (+ tests).
- **قرارات:** R1 sessions.tenant_id NULLABLE (علامة المنصة)؛ R2 user_preferences في 002 — PR15 ممنوع يعيد إنشاءه؛ R3 مفيش مسار دخول بالـ passcode (متعمد — فخ bootstrap بتاع 2 ديسمبر)؛ R-A1: D6 اتخفض لـ warn-only (المواصفة اتعدلت).
- **اللي باقي:** 8 ملاحظات مراجعة صغيرة مؤجلة للفرز النهائي؛ سؤال مسلَّم لـ PR9: معاني تعطيل الـ super-admin الوحيد (لو اتعطل الوحيد، الـ Setup يتقفل للأبد) — **تأكد من حسمه في السجل قبل Final**.

### PR4 — الأجهزة/الحسابات + اتصالات البوابة ✅
- **GitHub #5** — merge `6d536bd`، 13:55 EET — **CI أخضر** (Go 2m20s، frontend 15s).
- **حصل فيه إيه:** نموذج الأجهزة + اتصالات GOWA (URL + Basic Auth لكل اتصال) + unified accounts. جولة مراجعة 1/5: hostnames في الـ URL، alias migration، عزل remote، server-side resolution، binary redirects، قراءات الـ super-admin.
- **الملفات (16، +4970/−6):** `src/cmd/rest.go` + `src/internal/lite/store/gateway.go` + `migrations.go` + `tenancy.go` (+ tests) + `service/devices.go` + `gateway.go` (+ tests) + `handler/devices.go` + `gateway.go` + `tenancy.go` (+ tests).
- **قرارات:** الاتصال المدمج هو الافتراضي — `connection_id ""`، الاسم الظاهر «Embedded» (`service/devices.go:33-47,185`).
- **اللي باقي:** الـ gate (الكاشات) بينزل مع PR5؛ R9: الـ super-admin مبيملكش أجهزة (قراءة بس).

### PR5 — الصندوق الموحد (قراءة) ✅
- **GitHub #6** — merge `3c0a8c4`، 14:34 EET — **CI أخضر** (Go 1m58s، frontend 18s).
- **حصل فيه إيه:** قائمة المحادثات + الرسائل + القوائم + قراءة/مفضلة/كتم + وسائط + أفاتار. جولة مراجعة 1/5: مفاتيح camelCase لـ media proxy؛ تقييد حذف عضوية القائمة بالمستخدم.
- **الملفات (13، +3850/−21):** `src/cmd/rest.go` + `src/internal/lite/store/inbox.go` + `gateway.go` + `migrations.go` (+ tests) + `service/inbox.go` + `devices.go` + `gateway.go` (+ tests) + `handler/inbox.go` (+ tests).
- **اللي باقي:** R13 نص آخر رسالة محذوف (PR6 بيكمله من cached_messages)؛ R14 unread/seq بروكسيات مؤقتة (PR6 بيصلحها)؛ R15 التعديلات الـ remote بتتخطى فحص الوجود (قرار PR6/12)؛ R16 رابط media proxy من غير توقيع؛ R17 ملاحظات صغيرة → الفرز النهائي؛ clear/delete → PR12.

### PR6 — إرسال/استقبال + webhooks + WebSocket حي ✅
- **GitHub #7** — merge `c39bd08`، 15:46 EET — **CI أخضر** (Go 2m47s، frontend 16s).
- **حصل فيه إيه:** إرسال نص/وسائط عبر whatsmeow بنطاق الجهاز الصح + استقبال حي + webhooks + WebSocket. جولة مراجعة 1/5: presence fail-closed + checker موصّل، فحص مستأجر جهاز اتصال الـ webhook، legacy route بيختم أول اتصال مفعّل.
- **الملفات (27، +5670/−44):** `src/cmd/rest.go` + **`src/infrastructure/whatsapp/client_events.go` (ملف مملوك لـ GOWA — سجل الـ hook بتاع PR6، سابقة التصميم)** + `src/internal/lite/ws/hub.go` (+ tests) + `store/events.go` + `send.go` (+ tests) + `service/events.go` + `presence.go` + `send.go` (+ tests) + `handler/send.go` + `webhook.go` (+ tests) + تعديلات `gateway.go`/`inbox.go`/`migrations.go`.
- **قرارات:** حد الإرسال 20 MiB؛ فحص `CheckStorageQuota` قبل مكالمة البوابة (`send.go:216`) وإضافة الاستخدام بعد النجاح (`send.go:261`) — الكاتب الوحيد لعداد الاستخدام.
- **اللي باقي:** exact-once مثبوت لمسار الجدولة؛ CHAT_DELETED/redaction → PR12؛ الصلاحيات → PR9.

### PR7 — الجدولة ✅
- **GitHub #8** — merge `f54b19d`، 16:12 EET — **CI أخضر** (Go 2m8s، frontend 21s).
- **حصل فيه إيه:** جدولة الرسائل + مهمة الـ scheduler (إرسال مرة واحدة بالظبط لكل occurrence عبر إعادة التشغيل). من غير commit إصلاح منفصل.
- **الملفات (17، +2862/−9):** `src/cmd/rest.go` + `src/internal/lite/jobs/scheduler.go` (+ tests) + `store/schedules.go` (+ tests) + `service/schedules.go` (+ tests) + `handler/schedules.go` (+ tests) + تعديلات `gateway.go`/`migrations.go`/tests.
- **اللي باقي:** لا شيء مسجل.

### PR8 — الردود الجاهزة ✅
- **GitHub #9** — merge `fe649cf`، 16:38 EET — **CI أخضر** (Go 2m1s، frontend 13s).
- **حصل فيه إيه:** CRUD للردود الجاهزة (tenant-scoped). من غير commit إصلاح منفصل.
- **الملفات (13، +948/−5):** `src/cmd/rest.go` + `src/internal/lite/store/canned.go` (+ tests) + `service/canned.go` (+ tests) + `handler/canned.go` (+ tests) + تعديلات `migrations.go`/tests.
- **اللي باقي:** الكتابة مقيدة بـ `settings:write` (PR9).

### PR9 — الأدوار/الصلاحيات (RBAC) ✅
- **GitHub #10** — merge `55fa3c3`، 17:51 EET — **CI أخضر** (Go 2m10s، frontend 17s).
- **حصل فيه إيه:** الأدوار + الصلاحيات (31 مفتاح) + إدارة المستخدمين + منح الأجهزة. جولة مراجعة 1/5: فحص subset عند تعيين دور؛ فحص منح الجهاز عند الإنشاء (حتى القوائم الفارغة، للمقيد بس)؛ رفض الـ super-admin عند البوابة؛ per-tenant is_default؛ فرادة اسم/ slug الدور per-tenant (migration 009 rebuild)؛ بوابة ten-key any-of على `GET /api/unified/accounts`؛ any-of `chats:read|groups:read` على الرسائل؛ عدد مستخدمي الدور scoped للمستأجر؛ probes HTTP لدور محدود.
- **الملفات (38، +4084/−144):** `src/cmd/rest.go` + `src/internal/lite/store/rbac.go` + `auth.go` + `migrations.go` + `tenancy.go` (+ tests) + `service/rbac.go` + `users.go` + `auth.go` + `send.go` (+ tests) + `handler/roles.go` + `users.go` + `auth.go` + `canned.go` + `devices.go` + `gateway.go` + `inbox.go` + `schedules.go` + `send.go` + `tenancy.go` (+ tests) + `src/internal/lite/ui/inventory.md`.
- **قرارات:** **R20** — الـ super-admin مرفوض عند بوابة `RequirePermission` بالتصميم (`service/rbac.go:125-133`)؛ صلاحيته `/api/admin` بس (C9).
- **اللي باقي:** تأكيد حسم سؤال PR3 (معاني تعطيل الـ super-admin الوحيد) — شوف PR3.

### PR10 — التحليلات ✅
- **GitHub #11** — merge `d057f9d`، 18:25 EET — **CI أخضر** (Go 2m22s، frontend 16s).
- **حصل فيه إيه:** نظرة عامة + تحليلات الوكلاء. من غير commit إصلاح منفصل.
- **الملفات (6، +721):** `src/cmd/rest.go` + `src/internal/lite/store/events.go` + `service/analytics.go` (+ tests) + `handler/analytics.go` (+ tests).
- **اللي باقي:** لا شيء مسجل. ملحوظة: `analytics_test.go:122-127` بيثبت إن الـ super-admin بياخد 403 على المسارين (R20).

### PR11 — الجروبات ✅
- **GitHub #12** — merge `0e5e835`، 19:18 EET — **CI أخضر** (Go 2m9s، frontend 12s).
- **حصل فيه إيه:** usecase الجروبات بتاع GOWA + gateway `/group/*` (tenant-scoped) + دمج موحد. جولة مراجعة 1/5: مزامنة اسم الدمج الموحد + ملحوظة inventory.
- **الملفات (8، +3404/−1):** `src/cmd/rest.go` + `src/internal/lite/store/events.go` + `service/groups.go` (+ tests) + `service/gateway.go` + `handler/groups.go` (+ tests) + `src/internal/lite/ui/inventory.md`.
- **اللي باقي:** DG-1 (فجوة مؤجلة: openChats/waitingChats/… — النص الكامل في PROGRESS.md حوالي السطر 355) — المالك: **PR12**.

### PR12 — الملاحظات/التقييمات/دورة حياة المحادثة ✅
- **GitHub #13** — merge `e9429b7`، 20:28 EET — **CI أخضر** (Go 2m53s، frontend 16s).
- **حصل فيه إيه:** إسناد المحادثة لموظف، إغلاق/إعادة فتح، ملاحظات، تقييم بعد الإغلاق، أرشفة/تثبيت/حظر/مسح/حذف. **Ponytail full مطبق من هنا** (C10).
- **الملفات (20، +4839/−33):** `src/cmd/rest.go` + `src/internal/lite/store/lifecycle.go` (+ tests) + `service/lifecycle.go` (+ tests) + `handler/lifecycle.go` (+ tests) + تعديلات `inbox.go`/`analytics.go`/`events.go`/`schedules.go`/`migrations.go`/tests.
- **اللي باقي:** routes سياسة الصندوق + إعدادات تقييم الإغلاق per-device **متأجلة لـ PR15** (`handler/lifecycle.go:14-15`)؛ DG-1 من PR11 كان مملوك لـ PR12 — تأكد من إغلاقه في السجل.

### PR13 — ساعات العمل ✅
- **GitHub #14** — merge `a4dea54`، 21:23 EET — **CI أخضر** (Go 2m30s، frontend 11s).
- **حصل فيه إيه:** نوافذ ساعات العمل + الرد التلقائي خارجها + hook التنفيذ. جولة مراجعة 1/5 (I-1, I-2) — commit الإصلاح `ad031a2`.
- **الملفات (16، +2207/−9):** `src/cmd/rest.go` + `src/internal/lite/store/businesshours.go` (+ tests) + `service/businesshours.go` (+ tests) + `handler/businesshours.go` (+ tests) + تعديلات `events.go`/`migrations.go`/tests.
- **اللي باقي:** routes الرفض التلقائي للمكالمات (الإعدادات في KV بتاع PR15) + سياسة الصندوق + تقييم الإغلاق (PR15).

### PR14 — مهمة dedup للوسائط ✅
- **GitHub #15** — merge `935cee9`، 22:09 EET — **CI أخضر** (Go 2m46s، frontend 23s).
- **حصل فيه إيه:** فحص SHA-256 دوري للوسائط المكررة، per-tenant، **report-only من غير حذف ملفات**. جولة مراجعة 1/5 (I-1 report-only).
- **الملفات (14، +1277/−10):** `src/cmd/rest.go` + `src/internal/lite/jobs/dedup.go` (+ tests) + `store/dedup.go` (+ tests) + تعديلات `migrations.go`/tests.
- **اللي باقي:** لا HTTP API للـ dedup؛ لا حذف تلقائي (بالتصميم — report-only).

### PR15 — النسخ الاحتياطي + الإعدادات ✅
- **GitHub #16** — merge `6e0af5d`، 23:26 EET — **CI أخضر** (Go 2m18s، frontend 11s).
- **حصل فيه إيه:** التنفيذ `2bf7c6d` (migration 013 — settings KV per-tenant، مهمة النسخ الاحتياطي، settings API، تنفيذ سياسة الصندوق، إرسال prompt تقييم الإغلاق) + fix round 1 `e72076d` (إعادة استخدام credentials same-origin، gowaConfig مبني على الـ presence، 400s للـ empty-patch، مللي ثواني نسخ احتياطي حقيقية، assertion إن الـ hook مش migration صفر). المراجعة NEEDS FIXES (0 Critical، 2 Important، 13 Minor) → fix round 1 → **re-review GO** (كل الـ 5 ملاحظات اتعالجت، D4 ثابت). الـ branch اتمسح بعد الدمج (local + remote).
- **الملفات (30، +3515/−48 — متحقق من `git diff`):** `scripts/rebuild-lite-ui.sh` (نسخ/تحقق `LICENSE-GOWA-LITE` عند كل rebuild — متابعة الترخيص اتقفلت) + `src/cmd/rest.go` (توصيلة — grandfathered تحت خطة ما قبل D30) + جديد: `handler/settings.go` (+ tests)، `jobs/backup.go` (+ tests)، `service/settings.go` (+ tests)، `service/lifecycle_pr15.go` (+ tests)، `store/settings.go` (+ tests). معدل: `store/migrations.go`، `store/store.go`، `store/lifecycle.go`، `service/lifecycle.go`، `service/send.go`، `service/events.go`، `store/businesshours.go`، `handler/tenancy.go`، `handler/lifecycle_test.go` + تحديثات tests تانية.
- **تحقق D4 (المنسق، smoke boot على 3141):** مسؤول العميل `GET /api/settings/inbox-policy` → **200**؛ `GET /api/settings/gowa` → 200؛ agent: PUT gowa-settings → 403 (رفض نظيف)، GET inbox-policy → 200 (بوابة Lite الـ any-of)، من غير جلسة → 401. النسخ الاحتياطي pre-migration + periodic اتكتبت عند الـ boot. **D4 مقفول — مش محتاج إصلاح لوحده.** (الأب بعت الاختبار لـ Instinct 23:29 EET.)
- **اللي باقي:** لا شيء. المؤجلات للفرز النهائي: سلوك الرفض التلقائي للمكالمات الحي، routes الـ daily-reset، `POST /call/reject`، والـ minors M1، M3، M6–M13.

### PR16 — الحساب المحلي من الواجهة (عيب D1 — الأولوية الأولى) ✅
- **GitHub #17** — merge `2a13335`، 00:12 EET — **CI أخضر** (Go 2m29s، frontend 16s).
- **حصل فيه إيه:** Lite commit `c0eece1` (مدفوع لـ Gowa-Lite main): dialog إنشاء الحساب بيعرض «الخادم المدمج» أولًا؛ الـ sentinel بيتحول لـ `connection_id` محذوف عند الإرسال (مسار CreateDevice الفاضي، من غير رقم)؛ pre-select بس لما يكون الاختيار الوحيد؛ 409 `QUOTA_EXCEEDED` → رسالة عربية مفهومة مع بقاء المدخلات. الـ pins اتحدثت في المكانين لـ `c0eece1`، والـ `dist/` اتعاد بناؤها (`--check` OK). Go: مفيش تغيير كود (الـ backend كان بيدعم التدفق أصلًا)، مفيش migration، مفيش لمس لملف مملوك لـ GOWA (D30).
- **الملفات (40، +47/−47 — متحقق من `git diff`):** المكانين بتوع الـ pin (`.github/workflows/lite-ci.yml` + `scripts/rebuild-lite-ui.sh`) + `src/internal/lite/ui/dist/` بس (إعادة تسمية hashed assets + `index.html`).
- **المراجعة GO** (0 Critical، 0 Important، 3 minors مؤجلة M1–M3): R-E5 اتأكدت (اختبار 1 حقيقي؛ RED اتعاد إنتاجه 0/5 على `0814ff8` → 5/5 على `c0eece1`)؛ إزالة الـ auto-preselect للـ remote الواحد وفية للقبول؛ R-E3 اتأكدت (الـ "1" مش عدد جروبات ومش عيب D1 — المرجح badge غير مقروء من `cached_messages` قديمة من غير فحص الجهاز؛ مش متصلح — فجوة تانية محتاجة قرار مالك).
- **اللي باقي:** لا شيء. المفتوحات: O1 السكرينشوتات (D29) — المراجع حكم إنها **مش معطّلة** للتغيير ده (dialog بس؛ jsdom + `--check` هما الدليل) والمنسق وافق صراحة على التنازل عنها لهذا الـ PR؛ O2 متابعة R-E3 — المالك وافق 00:24 EET 12 ديسمبر على الإصلاح كـ PR منفصل بعد PR17 (اتبلغت للمنسق)؛ O3 اختبار dialog بالإنجليزية (العربي بس اترندر)؛ M1–M3 للفرز النهائي.

### PR17 — `AuthStatus`: أدمن موجود vs إعداد بالـ passcode (عيب D2) ⬜
- **المواصفة:** D2. **الهدف:** الحالة تفرّق بين «أدمن موجود» و«إعداد بالـ passcode متاح». **اللي باقي:** التنفيذ كله (بعد PR16).

### PR18 — الاسم الإنجليزي بس عند الإنشاء ⬜
- **المواصفة:** D21 (R-N1–R-N5). **الهدف:** `^[A-Za-z][A-Za-z0-9 _-]*$` على إنشاء الأجهزة/الحسابات، server-side في Go، الموجود grandfathered. **اللي باقي:** التنفيذ كله.

### PR19 — حد تخزين حقيقي per-tenant (حصة الديسك) ⬜ — **الـ hook اتوافق عليه**
- **المواصفة:** D22 (R-S1–R-S5). **الهدف:** حقل `plans.disk_quota_bytes` + inventory للوارد عند التنزيل + guard hook في مسار التنزيل + تسوية دورية. **الـ hook اتوافق عليه من المالك (11 ديسمبر ~23:13 EET)** — استثناء ممنوح لـ D30. **اختبار regression إلزامي** من مسار التنزيل الحقيقي (C6/C15). **اللي باقي:** التنفيذ كله.

### PR20 — صفحة وصول أول دخول للـ super-admin ⬜
- **المواصفة:** D3/D23. **الهدف:** بعد الإعداد/الدخول، «مسؤول المنصة» يفتح صفحة إدارة المنصة (المستأجرين والباقات)، و«مسؤول العميل» يفتح لوحة عميله — من غير ما R20 يتضعّف. **اللي باقي:** التنفيذ كله.

### PR21 — تسمية التنقل + الإعدادات حسب المهمة (بند UI 4، P1) ⬜
- **المواصفة:** D26–D29 (الجزء الخاص بالبند 4). **الهدف:** sidebar قابل للتوسيع بأسماء عربية + ترتيب الإعدادات حسب المهمة («اتصالات الخوادم»، «الردود الجاهزة»، «ساعات العمل والرد التلقائي»، «الصندوق»، «الفريق والصلاحيات») بدل «اتصال gowa». **اللي باقي:** التنفيذ كله (بعد PR20).

### PR22 — حالات الصندوق الفارغة + شاشتين على الموبايل (بند UI 5، P1) ⬜
- **المواصفة:** D26–D29 (الجزء الخاص بالبند 5). **الهدف:** «مفيش حساب مرتبط» / «مفيش محادثات لسه» / «مفيش نتائج» بخطوة مناسبة لكل حالة؛ القائمة والمحادثة شاشتين على الموبايل. **اللي باقي:** التنفيذ كله (بعد PR21).

### PR23 — جدول المستخدمين + شاشة الأدوار (بند UI 6، P2) ⬜
- **المواصفة:** D26–D29 (الجزء الخاص بالبند 6). **الهدف:** إجراءات مسماة بدل أيقونات؛ «دور نظامي • للقراءة فقط» + «نسخ لدور مخصص»؛ تأكيد الحذف باسم المستخدم. **اللي باقي:** التنفيذ كله (بعد PR22).

### Final — تحقق نهائي + تجميع + أرشفة ⬜
- **الخطة:** Task 24. **الهدف:** `go build` + `go vet` + `go test ./...` أخضر؛ smoke boot (`/` + `/health`)؛ `git merge upstream/main` dry-run نضيف؛ tenancy smoke؛ أرشفة المواصفة. **اللي باقي:** كل حاجة (بعد PR23 + إشارة Instinct + تأكيد المالك للجاهزية للإنتاج).

---

## 11. اللي باقي — Checklist

- [x] PR15: مدمج (GitHub #16، `6e0af5d`، 23:26 EET) — **تحقق D4 مقفول** (سياسة الصندوق لمسؤول العميل → 200)
- [x] PR16: الحساب المحلي من الواجهة (D1 — الأولوية الأولى) — مدمج (GitHub #17، `2a13335`، 00:12 EET)
- [ ] PR17: `AuthStatus` يفرّق أدمن موجود vs إعداد passcode (D2)
- [ ] PR17: `AuthStatus` يفرّق أدمن موجود vs إعداد passcode (D2)
- [ ] PR18: الاسم الإنجليزي بس (D21)
- [ ] PR19: حد التخزين الحقيقي + الـ hook (موافق عليه) + **اختبار regression إلزامي** (D22)
- [ ] PR20: صفحة وصول أول دخول للـ super-admin من غير ما R20 يتضعّف (D3)
- [ ] PR21: تسمية التنقل + الإعدادات حسب المهمة (بند UI 4)
- [ ] PR22: حالات الصندوق الفارغة + شاشتين على الموبايل (بند UI 5)
- [ ] PR23: جدول المستخدمين + شاشة الأدوار (بند UI 6)
- [ ] Final: تحقق نهائي + تجميع + أرشفة (Task 24)
- [ ] Instinct: آخر تقييم من غير معوقات مفتوحة (حلقة الـ 30 دقيقة، cutoff واتساب 14 ديسمبر → Telegram)
- [ ] المالك: تأكيد الجاهزية للإنتاج (بعد Final + تقييم Instinct)
- [x] تأكيد حسم سؤال PR3/PR9: معاني تعطيل الـ super-admin الوحيد — **محسوم بالكود** (SetUserActive يرفض تعطيل آخر super-admin نشط؛ Setup يعد النشطين بس ويعيد فتح نفسه كمسار استرداد عند صفر نشط؛ آخر أدمن عميل محمي بـ ErrLastAdminProtected 400)
- [x] تأكيد إغلاق DG-1 (من PR11/PR12) في السجل — **مقفول** (PR12 وصّل كل الـ 5 حقول لأرقام حقيقية)
