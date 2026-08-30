# MILESTONE — PART 5: Anti-Bot, RBAC, Audit və Operasiya

**Status: TAMAMLANDI** · Protokol v5 · Bütün testlər yaşıl.

Part 5 TDD sənədinin §1-§5 tələbləridir: bot əleyhinə qoruma (interval
analizi, auto-farm, dinamik captcha), klient anti-cheat (bütövlük hash-i,
XOR yaddaş qoruması), 5 dərəcəli RBAC + admin əmrləri, audit log + wealth
alert, hot-reload və texniki fasilə rejimi.

---

## Qəbul meyarları ↔ nəticə

| TDD tələbi | Nəticə | Sübut |
|---|---|---|
| ≥20 eyni-ms punch intervalı → BOT SUSPECT + dondurma | ✅ `antibotOnPunch`: ms dəqiqliyində interval izi; punch cooldown-dan ƏVVƏL işləyir (cooldown botu gizlədə bilmir) | `TestPart5BotSuspectIntervalCaptcha`, `TestPart5E2EAutoClickerCaptchaKick` |
| İnsan jitter-i captcha TETİKLEMİR | ✅ ms-də dəyişkən interval sayğıcı sıfırlayır | `TestPart5HumanJitterNoCaptcha` |
| 30 dəq eyni tile auto-farm → captcha | ✅ `farmTx/farmTy/farmSince` izi (reason=1) | `TestPart5AutoFarmCaptcha` |
| Dinamik captcha: vizual, 3 rəqəm | ✅ `CAPTCHA(0x96)`: ağac + kod; kod random, OCR-i çətinləşdirən fırlanma/ofset | `TestPart5BotSuspectIntervalCaptcha` |
| Yanlış cavab → xəbərdarlıq | ✅ `NOTIFY(16)` + captcha qalır | `TestPart5E2EAutoClickerCaptchaKick` |
| 60s cavabsız → kick | ✅ `simulate()` hər tick yoxlayır → KICK | `TestPart5CaptchaTimeoutKick`, `TestPart5E2EAutoClickerCaptchaKick` |
| Düzgün cavab → azadlıq | ✅ dondurma + captcha vəziyyəti sıfırlanır | `TestPart5E2ECaptchaCorrectAnswerUnfreezes` |
| Eyni IP-dən max 3 hesab | ✅ `IPGuard.Join/Leave`; rədd edilən login slot oğurlamır | `TestPart5E2EIPLimit` |
| >30 paket/san (INPUT istisna) → 1s IP ban | ✅ `AllowAction` sürüşən pəncərə; ban → həmin IP-nin bütün sessiyaları Kick | `IPGuard` (kickAllFromIP hook) |
| SHA-256 klient hash verify; modifikasiya → rədd | ✅ `CLIENT_HASH=auto` = client.js-in öz hash-i; uyğuşmazlıq → KICK 12 | `TestPart5E2EClientHashModified/Valid` |
| XOR memory qoruması (gems/koordinat) | ✅ klientdə `SecMem` — HUD şifrəli nüsxədən oxuyur | `webapp/static/client.js` (`SecMem`, `secureGems`) |
| Teleport d=v×t yoxlaması | ✅ server-authoritative (koordinat paketi struktural yox) + rubberband sayğacı HUD-da | `TestWSMovementIsServerAuthoritative` |
| RBAC: Player/VIP/Moderator/Admin/Developer | ✅ `User.Role` → LoginOK + snapshot extra + ChatMsg role; badge + ad rəngi | `TestPart5RoleInLoginAndSnapshot` |
| /ban [ad][səbəb][müddət] hesab+HWID | ✅ `adminBan`: BanAccount + HWID ban + kick + audit + staff alert | `TestPart5BanAccountAndHWID` |
| /mute /unmute /kick /tp | ✅ mute manager səviyyəsində (dünya keçidində də qüvvədə) | `TestPart5Mute`, `TestPart5Teleport` |
| /invisible (gizli izləmə) | ✅ adi oyunçuların snapshot-ından yoxdur; heyət GÖRÜR; /find gizlədir | `TestPart5Invisible`, `TestPart5E2EModToolbox…` |
| /spawnitem (yalnız admin) | ✅ Admin+ qapısı, item DB yoxlaması, drop artığı yerə düşür | `TestPart5RBACGates` |
| Audit: trade kim-nəyə, drop/pickup, store, ban/mute — IP+HWID | ✅ `audit ring` (256) — 13 event növü | `TestPart5AuditDrop`, `TestPart5E2EAdminHTTP…` |
| >10000 WL → SUSPICIOUS alert | ✅ `checkWealth` → bütün heyətə + audit `wealth_alert` | `TestPart5WealthAlert` |
| /reload hot-reload | ✅ `POST /admin/reload` → `ItemDB.SwapFrom` pointer-swap (oyun dayanmır) | `TestPart5HotReload`, `TestPart5E2EAdminHTTP…` |
| /maintenance on: save + yumşaq kick, mod/admin daxil | ✅ `POST /admin/maintenance` → evMaintenance → zərif kick; login qapısı | `TestPart5Maintenance`, `TestPart5E2EMaintenance` |

---

## MILESTONE ssenariləri (sifarişçi üçün)

1. **Mod hesabı ilə görünməz izləmə** — `/invisible` → oyunçu sizi
   görmür, `/find` tapa bilmir; heyət görür və `/tp` ilə yanına gedə bilir.
2. **Mute** — `/mute oyunçu 10m` → hədəf chatda yaza bilmir (NOTIFY 15 +
   sistem mesajı ilə qayıdır), `/unmute` açır.
3. **Ban + Hardware Ban** — `/ban oyunçu çekilik 60m` → hədəf atılır;
   **eyni kompyuterdən yeni hesabla** girmək → LOGIN_FAIL kod 4
   ("cihaz qadağan edilib"); başqa cihazdan giriş azaddır.
4. **Auto-clicker təsdiqi** — eyni-ms intervalda vurğu → BOT YOXLAMASI
   modalı → yanlış kod → xəbərdarlıq → cavabsızlıq → kick ("bot" səbəbi).
5. **IP limiti** — 3-cü hesab eyni IP-dən → LOGIN_FAIL kod 10.
6. **Maintenance** — admin panelindən açılır → oyunçular zərif çıxarılır,
   yalnız heyət daxil olur; status.json-da görünür.
7. **Admin konsolu** — `GET /admin/audit` (token) → canlı audit axını;
   `POST /admin/reload` → qiymət dəyişikliyi dərhal tətbiq olunur.

---

## Arxitektura qeydləri

* **Anti-bot otaq aktyoru içindədir** (`room_part5.go`): `antibotOnPunch`
  punch cooldown yoxlamasından ƏVVƏL çağırılır — bot punch-ları rədd
  edilsə belə interval izi saxlanılır. Heyət (Moderator+) analizdən azaddır.
* **Captcha vəziyyəti** `playerEnt`-dədir (kod, bitmə vaxtı, dondurma);
  `simulate()` hər tick vaxtın bitməsini yoxlayır → KICK.
* **IPGuard** (`server/ipguard.go`) transport qatındadır: Join/Leave
  sessiya sayı, AllowAction 1 saniyəlik sürüşən pəncərə; INPUT(0x02) və
  PING(0x03) sayılmır (30Hz simulyasiya dizayn üzrədir). Ban baş verəndə
  `OnBan` hook-u həmin IP-nin bütün sessiyalarını Kick edir.
* **RBAC rolu axını**: DB (`User.Role`) → auth nəticəsi → `Session.role` →
  `playerEnt.role` → LoginOK/snapshot/ChatMsg. Canlı dəyişim: `/setrole`
  (Developer) → `evSetRole` eventi ilə otaqda dərhal yenilənir.
* **Audit ring** manager səviyyəsində (bütün dünyalar), 256 qeyd,
  `store.AuditWriter` varsa DB-yə də yazılır. Hər qeyddə aktor adı + IP +
  HWID var.
* **Hot-reload** `SwapFrom` ilə atomik pointer köçürməsidir: yeni ItemDB
  tam qurulur, sonra write-lock altında bütün istinadlar dəyişdirilir —
  oyunçular heç nə hiss etmir.
* **Maintenance** `atomic.Bool` + `evMaintenance` eventidir: açılan kimi
  hər otaq adi oyunçuları save-dən sonra zərif çıxarır; Join qapısı
  auth-dan SONRA yoxlanır (rol lazımdır).

## Yeni konfiqurasiya (env)

| Env | Default | Təsvir |
|---|---|---|
| `CLIENT_HASH` | `""` (deaktiv) | Gözlənilən klient SHA-256; `auto` = client.js-in öz hash-i |
| `IP_MAX_SESSIONS` | `3` | Eyni IP-dən paralel hesab limiti |
| `IP_ACTION_PPS` | `30` | ACTION paket/san limiti (INPUT/PING istisna) |
| `IP_BAN_DURATION` | `1h` | IP ban müddəti |

## Yeni HTTP endpoint-lər

| Endpoint | Metod | Təsvir |
|---|---|---|
| `/admin/reload` | POST | items.json hot-reload |
| `/admin/maintenance?on=1\|0` | POST | texniki fasilə rejimi |
| `/admin/audit?limit=100` | GET | son audit qeydləri (JSON) |
| `/status.json` | GET | `part5`: maintenance, captcha/bot/wealth/mute/IP-ban sayğacı, audit örnəyi |
