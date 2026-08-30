# GT CORE — Server-Authoritative MMO Onurğası (PART 1)

Bu layihə **Texniki İş Tapşırığı — Part 1**-in tam funksional həllidir:
mərkəzi arxitektura, şəbəkə (networking), verilənlər bazası və təhlükəsizlik.
Heç bir vizual dizayn və ya oyun mexanikası yoxdur — yalnız **ağ ekran və
kublardan ibarət test mühiti** (milestone tələbi kimi).

```
┌─────────────────────────────────────────────────────────────────┐
│  Dil:        Go 1.22 (multi-threaded, GC donmaları < 1ms)       │
│  Protokol:   UDP + WebSocket, ikisi də BAYT səviyyəsində        │
│  Baza:       PostgreSQL (davamlı data) + Redis (canlı data)     │
│  Təhlükəsizlik: Argon2id + JWT + HWID ban + Rate Limiting       │
│  Simulyasiya: 30Hz server-authoritative, client prediction      │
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

---

## Milestone qəbul testi (sifarişçi üçün addım-addım)

1. **İki (və ya daha çox) kompyuterdən** test mühitinə daxil olun
   (brauzer, 2 tab da işləyir) — `http://<server>:8080/`
2. Hər birində hesab yaradın (qeydiyyat) — kublar ağ ekranda görünəcək
3. **A/D** ilə hərəkət edin — digər ekranda eyni vaxtda görünür (30 snapshot/san)
4. HUD-da **PING** və server avtoritet təsdiqini izləyin
5. **"Speedhack simulyasiya"** düyməsini yandırın — kub irəli atılır və server
   tərəfindən **geri çəkilir** (rubberband sayğacı artır)
6. Bloklara 3 dəfə kliklə vurub qırın; **"Uzaqdan vurma hacki"** ilə uzaq
   bloka vurğunca blokun **yerinə qayıtdığını** görün
7. `http://<server>:8080/status` panelində canlı log, paket/san,
   sessiya siyahısı və save statistikasını görün
8. Server terminalında gələn paketlərin loglandığını yoxlayın

Ətraflı: `docs/MILESTONE.md`

---

## Sınaqlar (avtomatlaşdırılmış)

```bash
go test ./...
```

* `internal/protocol` — bütün paketlərin encode/decode roundtrip + pozulmuş paketlərin rəddi
* `internal/game` — **sürət limiti testi** (10 saniyə davamlı hərəkət → maks. 30 blok), cazibə, divar toqquşması, blob roundtrip
* `internal/auth` — Argon2 hash/verify, JWT (oğurlanmış token rəddi, vaxt bitməsi), rate limiter
* `internal/server` — **E2E**: WS + UDP login, server-authoritative hərəkət, iki klientin bir-birini görməsi, punch rollback, rate-limit kick, HWID ban, token reconnect, world save persistence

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
webapp/static/       brauzer test klienti (ağ ekran + kublar) və status paneli
deploy/              docker-compose (postgres+redis+server), sxem
docs/                arxitektura, protokol spesifikasiyası, milestone
vendor/              asılılıqlar (offline build üçün)
scripts/             toolchain/vendor qurma skriptləri
```

## Ətraflı sənədlər

* `docs/ARCHITECTURE.md` — arxitektura, threading modeli, miqyaslanma yolu
* `docs/PROTOCOL.md` — bayt-bayt protokol spesifikasiyası
* `docs/MILESTONE.md` — qəbul testi və sübutlar
