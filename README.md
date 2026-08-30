# GT CORE — Server-Authoritative MMO (PART 1-5)

Bu layihə **Texniki İş Tapşırığı**nin aşağıdakı hissələrinin həllidir:

* **Part 1** — mərkəzi arxitektura, şəbəkə (UDP+WS), baza, təhlükəsizlik
* **Part 2** — blok dünyası: qatlaşmış grid, qırma/drop/inventar, hazard
* **Part 3** — əkmə/calaq/harvest, slotlu atomik inventar, xarici item DB
* **Part 4** — kilidlər, atomik ticarət, mağaza/compress, chat, qapılar
* **Part 5** — anti-bot (captcha), RBAC, audit log, hot-reload, maintenance

```
┌─────────────────────────────────────────────────────────────────┐
│  Dil:        Go 1.22 (multi-threaded, GC donmaları < 1ms)       │
│  Protokol:   UDP + WebSocket, ikisi də BAYT səviyyəsində (v2)   │
│  Baza:       PostgreSQL (davamlı data) + Redis (canlı data)     │
│  Təhlükəsizlik: Argon2id + JWT + HWID ban + Rate Limiting       │
│  Simulyasiya: 30Hz server-authoritative, client prediction      │
│  Part 2:     100×60 × 3-layer dünya, hits sistemi, drop/inventar│
│  Part 3:     toxum/calaq/harvest, 16-slot inventar, items.json   │
│  Part 4:     kilidlər (O(1) icaze), atomik trade, store, /bc,    │
│              qapılar + dünya keçidi — protokol v4                │
│  Part 5:     anti-bot captcha, RBAC + audit, IP guard,           │
│              hot-reload, maintenance — protokol v5               │
└─────────────────────────────────────────────────────────────────┘
```

---

## Sürətli başlanğıc

### A) Sadə rejim (dev — heç bir xidmət tələb olunmur)

```bash
./gameserver                       # PostgreSQL/Redis yoxdursa fayl rejiminə düşür
# Brauzerdə: http://localhost:8080/
# Status paneli: http://localhost:8080/status
```

### B) Tam rejim (PostgreSQL + Redis — produksiya konfiqurasiyası)

```bash
docker compose -f deploy/docker-compose.yml up -d   # postgres + redis + gameserver
# və ya mövcud bazaya:
DATABASE_URL="postgres://user:parol@localhost:5432/gtcore" \
REDIS_ADDR="localhost:6379" \
ADMIN_TOKEN="gizli-admin-token" \
./gameserver
```

### C) Native UDP klient (bot / yükləmə testi)

```bash
go run ./cmd/udpbot -addr localhost:8080 -name demo          # 1 kub
go run ./cmd/udpbot -addr localhost:8080 -n 100 -quiet -duration 60s   # yükləmə testi
```

Bot **saf UDP** üzərindən eyni binar protokolla danışır və terminalda
canlı statistika göstərir — UDP yolunun işlədiyinin sübutu.

---

## TDD Tələblərinin Yerinə Yetirilməsi (Xülasə Cədvəl)

| TDD bölməsi | Tələb | Harada / necə |
|---|---|---|
| **1. Server-Authoritative** | Klientə güvənmə | Klient yalnız *input mask* (niyyət) göndərir. Protokolda "mən bu koordinatdayam" paketi **mövcud deyil** — koordinat saxtalaşdırmaq struktural olaraq mümkün deyil |
| | Rubberbanding | Server hər oyunçunu öz fizikası ilə simulyasiya edir (maks. **3 blok/san**). Speedhack simulyasiya düyməsi klientdə 10 blok/san "göstərir", server isə kubu dərhal geri çəkir (`RUBBERBAND` sayğacı HUD-da) |
| **2. Texnoloji stack** | Multi-threading | Go runtime: hər dünya öz goroutine-unda (actor model), hər sessiya üçün ayrıca oxu/yazı goroutine-ları, GC pauzaları sub-millisaniyə |
| | Mikroservisə keçid | Bütün komponentlər interfeyslərin arxasındadır (`store.Users`, `store.Worlds`, `game.Manager`...) — Login/Chat/World servisrlərinə bölünmə kod dəyişikliyi tələb etmir (bax `docs/ARCHITECTURE.md`) |
| **3. Networking** | UDP oyun üçün | Hərəkət/zərbə/ping **UDP** (port 8080/udp). TCP yalnız WS qapısı + HTTP üçün |
| | Bayt sıxılması | Heç bir JSON yoxdur. INPUT paketi **10 bayt**, snapshot **~17 bayt** (1 oyunçu), dünya datası 5404 bayt → **62 bayt** zlib. Koordinatlar int16 |
| | Client-side prediction | Klient bloq qırılmasını dərhal göstərir; server təsdiq etməsə blok **yerinə qayıdır** (qırmızı işıq + rollback). Uzaqdan vurma "hacki" düyməsi ilə bunu canlı görmək olar |
| | Lag compensation | 150ms ping-də belə hərəkət axıcıdır: prediction + reconciliation + 100ms interpolyasiya |
| **4. Verilənlər bazası** | PostgreSQL (MySQL yox) | `internal/store/postgres.go` — pgx sürücüsü, avtomatik miqrasiya |
| | Redis | `internal/store/redisc.go` — canlı presence (kim onlaydı, hansı dünyada), öz mini RESP klienti |
| | Binary Blobbing | 1 dünya = **1 sətir = 1 BYTEA hüceyrə**. 100×54=5400 blok zlib ilə sıxılır (ölçüdən asılı olaraq ~1-3%). 6000 sətir YOX |
| | Async Save | Dünya aktiv olanda tamamilə RAM-dadır; blok vurulması baza sorğusu yaratmır. Save hər 10 dəqiqədən bir və ya dünyanın boşalmasında **asinxron** (oyun donmur) |
| **5. Təhlükəsizlik** | Argon2id | `$argon2id$v=19$m=65536,t=2,p=2$...` (PHC format, salt-lanmış, constant-time müqayisə) |
| | JWT | HS256, 12h TTL, HWID-ə bağlı (oğurlanmış token başqa cihazda İŞLƏMİR) |
| | HWID ban | Ban hesabı deyil, **cihazı** bağlayır — haker yeni hesab açsa da o cihazdan gire bilmir (`POST /admin/ban`) |
| | Rate limiting | Token bucket: sessiya üzrə 90 paket/san (burst 180). 500 paket/san göndərən klient **aninda kəsilir** və logda `RATE LIMIT` görünür |
| | Brute-force qoruması | İstifadəçi adı üzrə 5 cəhd / 20 saniyə |
| **6. Anti-bot** | Timing analizi | ≥20 dalbadal eyni-**ms** vurğu intervalı → BOT SUSPECT → oyunçu dondurulur + vizual captcha (ağac + 3 rəqəm) |
| | Auto-farm | 30 dəqiqə eyni xanada qırma/qoyma → dinamik captcha; 60s cavabsız → kick |
| | Multi-boxing | Eyni IP-dən maks. 3 paralel hesab (`IP_MAX_SESSIONS`); 4-cü login rədd |
| | IP paket seli | ACTION paketləri (INPUT/PING istisna) 30/san/IP → 1 saatlıq IP ban, həmin IP-nin bütün sessiyaları atılır |
| | Captcha | Vizual (ağac üzərində kod), server tərəfindən yaradılır, 60s vaxt, 3 yanlış cəhdən sonra kick |
| **7. Klient anti-cheat** | Bütövlük hash-i | Klient öz SHA-256 hash-ini göndərir; `CLIENT_HASH=auto` = göndərilən client.js-in öz hash-i. Modifikasiya → **rədd** (kod 12) |
| | XOR memory qoruması | Gems sayı və koordinatlar yaddaşda XOR açarı ilə saxlanılır (Cheat Engine-in sadə axtarışı sürülür); HUD şifrəli nüsxədən oxuyur |
| | Teleport yoxlaması | Server-authoritative fizika + rubberband metrikləri (koordinat paketi struktural olaraq mövcud deyil) |
| **8. RBAC** | Rollar | Player(0) / VIP(1) / Moderator(2) / Admin(3) / Developer(4) — LoginOK-da, snapshot entity-də və chat-də daşınır; badge + ad rəngi |
| | Əmrlər | `/ban /unban /mute /unmute /kick /tp /invisible /spawnitem /setrole /reload /maintenance` (rola görə qapılı) |
| **9. Audit log** | Kim-nə-etdi | trade/drop/pickup/store/spawnitem/ban/mute/tp/world_switch — IP + HWID ilə; ring buffer + `GET /admin/audit` |
| | Wealth alert | Bir itemdən ≥10000 → `SUSPICIOUS ITEM WEALTH ALERT` bütün heyətə + audit |
| **10. Operasiya** | Hot-reload | `POST /admin/reload` — items.json canlı yenidən yüklənir (pointer swap, oyun dayanmır) |
| | Maintenance | `POST /admin/maintenance?on=1` — save + yumşaq kick; yalnız Moderator+ daxil olur |

---

## Milestone qəbul testi (sifarişçi üçün addım-addım)

### Part 1 (onurğa)

1. **İki (və ya daha çox) kompyuterdən** test mühitinə daxil olun
   (brauzer, 2 tab da işləyir) — `http://<server>:8080/`
2. Hər birində hesab yaradın (qeydiyyat) — oyunçular dünyada görünəcək
3. **A/D** ilə hərəkət edin — digər ekranda eyni vaxtda görünür (30 snapshot/san)
4. HUD-da **PING** və server avtoritet təsdiqini izləyin
5. **"Speedhack simulyasiya"** düyməsini yandırın — kub irəli atılır və server
   tərəfindən **geri çəkilir** (rubberband sayğacı artır)
6. `http://<server>:8080/status` panelində canlı log, paket/san,
   sessiya siyahısı və save statistikasını görün

### Part 2 (blok dünyası)

7. Qeydiyyatdan sonra **hotbar**-da StarterKit görünür: 20 torpaq, 10 daş,
   2 lava, 10 divar
8. **Sol klik** ilə bloq qırın: torpaq 1 zərbə, daş 3, obsidian 10 —
   zərbələr arası **çatlar** görünür, 5 saniyə gözləsəniz çatlar yox olur
9. Qırılan blok **item kimi yerə düşür**, maqnitlə yığılır və hotbar-da
   sayı artır; **Q** ilə itemi geri yerə ata bilərsiniz
10. **1-9** ilə item seçib **sağ klik** ilə boş xanaya qoyun (divar itemi
    arxa plana gedir); öz üstünə qoymaq mümkün deyil
11. **Lava** hovuzlarına diqqət — qırmızı flash + itələmə
12. **"Uzaqdan vurma hacki"** açıq ikən uzaq bloka vurun — blok qırılır
    kimi görünür, amma server rədd edir → blok **yerinə qayıdır**

### Part 5 (müdafiə zirehi)

13. **Auto-clicker** saxlayın (məs. makros ilə eyni ms intervalda vurğun) →
    ekranda **BOT YOXLAMASI** modalı açılır (ağac + 3 rəqəmli kod, geri sayım)
14. Kodu **yanlış** yazın → xəbərdarlıq; **60 saniyə** cavab verməsəniz oyunçu
    atılır. Düzgün cavab → dondurma qalxır
15. **Moderator** hesabı ilə `/invisible` → adi oyunçu sizi görmür, `/find`
    axtarışında çıxmırsınız (gizli izləmə)
16. `/mute <ad> 10m` → oyunçu chatda yaza bilmir ( bildiriş + sistem mesajı);
    `/unmute` ilə açılır
17. `/ban <ad> <səbəb> 60m` → hədəf atılır, **hesab + HWID (cihaz)** banlanır.
    Eyni kompyuterdən **yeni hesabla** girmək cəhdi → "cihaz qadağan edilib"
18. **3-cü hesabı** eyni brauzerdən açın → login rədd ("bu IP-dən artıq 3
    hesab qoşulub")
19. `POST /admin/maintenance?on=1` → oyunçular zərif şəkildə çıxarılır, yeni
    loginlər rədd; moderator daxil ola bilir; `on=0` ilə qayıdır
20. `GET /admin/audit` (admin token ilə) → trade/drop/ban qeydləri IP+HWID ilə;
    `POST /admin/reload` → items.json dəyişikliyi canlı tətbiq olunur

Ətraflı: `docs/MILESTONE.md`, `docs/MILESTONE-PART2.md`, `docs/MILESTONE-PART5.md`

---

## Sınaqlar (avtomatlaşdırılmış)

```bash
go test ./...
```

* `internal/protocol` — bütün paketlərin encode/decode roundtrip + pozulmuş paketlərin rəddi
* `internal/game` — **sürət limiti testi** (10 saniyə davamlı hərəkət → maks. 30 blok), cazibə, divar toqquşması, 3-layer blob roundtrip + v1 miqrasiya, blok reyestri
* `internal/auth` — Argon2 hash/verify, JWT (oğurlanmış token rəddi, vaxt bitməsi), rate limiter
* `internal/server` — **E2E**: WS + UDP login, server-authoritative hərəkət, iki klientin bir-birini görməsi, punch rollback, **place rəddləri, drop→maqnit→pickup, zədə reseti, lava hazard**, rate-limit kick, HWID ban, token reconnect, world save persistence, **Part 3 calaq/harvest milestone**, **Part 4 milestone: WL icazə zənciri, 10 WL↔500 torpaq atomik ticarət, disconnect rollback, store+compress, chat+world switch (5 canlı WS testi)**, **Part 5: anti-bot interval/farm/captcha (dondurma, yanlış cavab, timeout kick), RBAC qapıları, mute/ban+HWID, görünməz izləmə, wealth alert, maintenance, IP limiti, client hash, admin HTTP (audit/reload) — 14 unit + 8 e2e testi**

---

## Repozitoriya strukturu

```
cmd/gameserver/      server binary (HTTP + WS + UDP bir prosesdə)
cmd/udpbot/          native UDP test klienti / yükləmə aləti
internal/protocol/   binar protokol (bayt səviyyəsində, little-endian)
internal/game/       dünya, fizika, room actor (server-authoritative sim)
internal/auth/       Argon2id, JWT, HWID ban, brute-force limiti
internal/ratelimit/  token bucket (paket seli qoruması)
internal/store/      PostgreSQL, Redis, dev-fayl implementasiyaları
internal/server/     transportlar, sessiyalar, status/admin HTTP
webapp/static/       brauzer klienti (3-layer render, hotbar, çatlar, drop) və status paneli
deploy/              docker-compose (postgres+redis+server), sxem
docs/                arxitektura, protokol spesifikasiyası, milestone
vendor/              asılılıqlar (offline build üçün)
scripts/             toolchain/vendor qurma skriptləri
```

## Ətraflı sənədlər

* `docs/ARCHITECTURE.md` — arxitektura, threading modeli, miqyaslanma yolu
* `docs/PROTOCOL.md` — bayt-bayt protokol spesifikasiyası
* `docs/MILESTONE.md` — Part 1 qəbul testi və sübutlar
* `docs/MILESTONE-PART2.md` — Part 2 qəbul testi və sübutlar
* `docs/MILESTONE-PART3.md` — Part 3 qəbul testi və sübutlar
* `docs/MILESTONE-PART4.md` — Part 4 qəbul testi və sübutlar
