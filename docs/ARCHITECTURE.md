# ARXİTEKTURA — Texniki Dizayn Sənədi (Part 1-5)

Bu sənəd TDD-nin 5 modulunun kodda HARADA və NECƏ həll olunduğunu izah edir
və gələcək hissələr (Part 2+) üçün miqyaslanma yolunu göstərir.

---

## 1. Ümumi sxem

```
                          ┌───────────────────────────────────────────┐
                          │            GAMESERVER (Go, 1 proses)      │
                          │                                           │
  Brauzer klienti ──WSS──▶│  HTTP mux ──▶ /ws  (WebSocket gateway) ──┐│
  (test mühiti:           │           ──▶ /     (statik klient)      ││
   ağ ekran+kublar)       │           ──▶ /status, /status.json     ││
                          │           ──▶ /admin/*  (token)         ││
                          │                                        ▼│
  Native klient  ──UDP───▶│  UDP reader ─────────────┐         Session│
  (udpbot / gələcək       │  (hərəkət, zərbə, ping)  │        idarəsi │
   Unity/Godot klient)    │                          ▼             ││
                          │                    handlePacket         ││
                          │                    (rate limit +        ││
                          │                     HWID doğrulama)     ││
                          │                          │              ││
                          │                          ▼              ││
                          │   ┌────────────────────────────────┐    ││
                          │   │  ROOM ACTOR ("start" dünyası)  │    ││
                          │   │  · 30Hz server-authoritative   │    ││
                          │   │    fizika (öz goroutine-u)     │    ││
                          │   │  · input queue → sim → snapshot│    ││
                          │   │  · punch/place → hits/zədə RAM │    ││
                          │   │  · drop fizikası + maqnit      │    ││
                          │   │  · inventar RAM + save         │    ││
                          │   │  · async save worker           │    ││
                          │   └────────────────────────────────┘    ││
                          │        │                  │              ││
                          │        ▼                  ▼              ││
                          │   PostgreSQL          Redis             ││
                          │   (users, bans,      (presence:        ││
                          │    worlds blob)        gt:online)       ││
                          └───────────────────────────────────────────┘
```

## 2. Server-Authoritative prinsipi (TDD §1)

**Əsas qaydanın texniki tərcüməsi:** protokolda klientin mövqe bildirə biləcəyi
POLL YOXDUR. Klientin göndərə bildiyi yeganə şey:

```
C2SInput = [id][sessionId][seq][inputMask]   ← "sağa getmək İSTƏYİRƏM"
```

Server bu niyyəti ÖZ fizikasında tətbiq edir və nəticəni snapshot-la geri
göndərir. Cheat Engine ilə sürəti artıran oyunçu klientdə "sürətli hərəkət
GÖRÜR", amma server 3 blok/san limitini riyazi olaraq tətbiq edir və
reconciliation kubu geriyə çəkir (rubberbanding). Bu, anti-cheat-in ən
güclü formasıdır: saxtaklıq **struktural olaraq mümkün deyil**, aşkarlanma
problemi yoxdur.

Fizika sabitləri (`internal/game/physics.go`):
| Parametr | Dəyər | TDD əlaqəsi |
|---|---|---|
| WalkSpeed | 96 px/s = **3 blok/san** | "server yalnız 3 blok hesablamalıdır" |
| Gravity | 1800 px/s² | platformer hissi |
| JumpVelocity | −540 px/s | ~2.6 blok hündürlük |
| Sim rate | 30 Hz (sabit dt) | determinizm |

Eyni `Step` funksiyası klientdə (JS) proqnoz üçün eyni sıra ilə icra olunur —
nəticə bit-uyğun olduğu üçün "ghost" rubbərlərin minimal yerdəyişməsi baş verir.

## 3. Threading modeli (TDD §2 — multi-threading)

Go runtime M:N scheduler üzərində işləyir; oyun kodu locksuz hot-path
dizaynı ilə bütün nüvələrdən istifadə edir:

| Komponent | Goroutine sayı | Rol |
|---|---|---|
| UDP reader | 1 | bütün datagramları oxuyur |
| WS read pump | hər sessiya üzrə 1 | socket oxuma |
| Session out pump | hər sessiya üzrə 1 | socket yazma (yeganə yazıcı) |
| **Room actor** | **hər dünya üzrə 1** | dünya vəziyyətinin TƏK sahibi |
| Save worker | ehtiyac üzrə | zlib + baza yazması (oyun donmur) |
| Login workers | ≤4 (semaphore) | Argon2 (yaddaş sınırı) |
| Stats sampler | 1 | /status rəqəmləri |

**Aktor modeli:** bir dünyanın bütün vəziyyəti (tiles, oyunçular, zədələr)
yalnız onun aktyoruna məxsusdur — hot-path-də **sıfır mutex**. Paketlər
kanallarla aktyora çatır. 10,000 CCU hədəfində dünya sayı artdıqca aktyorlar
nüvələr üzrə avtomatik paylanır (GOMAXPROCS). Go GC-nin pauzaları
sub-millisaniyədir — "lag spike" mənbəyi deyil.

**Ölçülmüş (bu sandbox, 2 nüvə):** 150 oyunçu, ~4,000 paket/san, CPU ~20%,
heap 3MB, snapshot AOI filtri ilə 2.1 MB/s çıxış.

**Mikroservisə yol (TDD §2):** bütün davamlılıq `store.Users / store.Worlds /
store.HWIDBans / store.Presence` interfeysləri arxasındadır; oyun nüvəsi
transport haqqında heç nə bilmir (`game.SessionRef`). Login Service, Chat
Service və ya World Node ayrı prosesə çıxarılarkən yalnız interfeys
implementasiyası dəyişir (məs. Redis üzərindən RPC). Node-arası sinxron
üçün world "ownership" Redis-də saxlanıla bilər (Part 2+ planı).

## 4. Şəbəkə qatı (TDD §3)

**İki transport, bir protokol:** UDP (native klientlər) və WebSocket
(brauzer test klienti) eyni binar paketləri daşıyır. Gələcəkdə Unity
klienti birbaşa UDP-yə qoşulacaq; brauzer klienti WS qapısını istifadə edir.
İkisi də eyni `handlePacket`-dən keçir — eyni anti-cheat, eyni rate limit.

**Bayt optimallaşdırması:**
| Paket | Ölçü | Müqayisə |
|---|---|---|
| C2SInput | **10 bayt** | JSON-da ~90 bayt olardı |
| S2CSnapshot (1 oyunçu) | **17 bayt** | JSON-da ~250 bayt |
| WorldData (100×54) | **~62 bayt** (zlib) | raw 5,404 bayt |
| C2SPing | 6 bayt | — |

Koordinatlar `int16` (dünya 3200×1728 px), bütün ədədlər little-endian.
Interest management (AOI): 48 tayl radius, maks. 60 entity — bant genişliyi
oyunçu sayı ilə xətti ARTMIR (bax status panelində pps qrafiki).

**Lag kompensasiyası (üç qat):**
1. **Client-side prediction** — klient input-u dərhal lokal tətbiq edir;
   serverdən gözləmir (150ms ping-də oyun "donmur").
2. **Server reconciliation** — snapshot-da `lastInputSeq` + avtoritet
   mövqe gəlir; klient təsdiqlənməmiş input-ları yenidən oynayır,
   fərq > 56px isə SNAP (rubberband) + sayğac.
3. **Entity interpolyasiyası** — digər kublar 100ms buffer ilə iki snapshot
   arası interpolasiya olunur (əyriliksiz hərəkət).

**Blok proqnozu:** punch göndərilən kimi blok qırılır "göstərilir";
`BLOCK_UPDATE(0)` gəlirsə təsdiq, gəlmirsə 400ms sonra blok yerinə qayıdır
(TDD: "server təsdiq etməsə, blok yenidən yerində peyda olmalıdır").

## 4b. Part 2: qatlaşmış dünya, qırma/drop/inventar axını

**Üç layer:** hər xana üç baytdan ibarətdir — foreground (qatı, collision),
background (divarlar, collision-a girmir), overlay (qapı kimi obyektlər).
Blob v2 = `[u16 w][u16 h][u8 3][fg][bg][ov]` (zlib) — eyni blob həm
`WORLD_DATA` paketidir, həm bazadakı `worlds.data`. Köhnə v1 blob-lar
uzunluq fərqi ilə tanınıb avtomatik miqrasiya olunur (bedrock çərçivə +
qapı əlavə olunur).

**Blok reyestri (`game/blocks.go`):** hər id üçün layer, solid-lik, hits
(vuruş sayı), hazard, dropSelf. Server üçün AVTORİTET cədvəl; klient yalnız
render üçün eyniləyir. Blok id-ləri eyni zamanda item id-ləridir.

**Qırma axını (hamısı aktyor daxilində, sıfır mutex):**
```
C2S Punch ─▶ cooldown(200ms) + layer + reach(5×5) + hits yoxlaması
        ├─ rədd  → BLOCK_UPDATE(cari id)  [klient rollback tetikləyir]
        └─ qəbul → damage map RAM-da {hits, lastHit}
                 ├─ hits < lazımlı → TILE_DAMAGE(faiz) broadcast [çatlar]
                 └─ hits = lazımlı → blok = hava + DROP_SPAWN
                                    (def.DropSelf item kimi düşür)
5 saniyə toxunulmazsa → TILE_DAMAGE(0) [bərpa]
```

**Drop fizikası:** item 12px bədəndir — cazibə, tile collision, 40px
maqnit radiusu (ən yaxın oyunçuya çəkilir), 22px pickup radiusu. **Pickup
qərarını yalnız server verir**: bir drop-u yalnız BİR oyunçu qazanır,
digərlərinə `DROP_REMOVE` gedir — iki klient eyni frame-də "götürdüm"
desə belə dupe struktur olaraq mümkün deyil. Despawn 1 saat, dünya üzrə
maks 200 drop.

**Inventar:** `store.Inventory` interfeysi (PG: `users.inventory` JSON
sütunu; file-store: `inventory.json`). Aktyorda RAM map; hər 5 saniyə və
çıxışda save. Yeni hesaba StarterKit (20 torpaq, 10 daş, 2 lava, 10 divar)
— placement/pickup demo dərhal işləsin.

**Placement validasiyası (hamısı server tərəfində):** item inventarda
varmı → layer düzgündürmü → xana boşdursa → FG üçün overlay da boşdur →
solid blok heç bir oyunçunun AABB-si ilə kəsişmir (öz xanasına "divar
hacki" qadağan). Hər pozuntu `BLOCK_UPDATE(cari)` ilə rədd edilir.

## 5. Verilənlər bazası (TDD §4)

**PostgreSQL sxemi** (avtomatik miqrasiya olunur, `internal/store/postgres.go`):
```sql
users(id, username, username_lc UNIQUE, password_hash, created_at,
      last_login_at, last_hwid, inventory TEXT) -- hesablar + cihaz + itemlər
hwid_bans(hwid PK, reason, banned_by, banned_at)   -- CIHAZ banları
worlds(name PK, owner_id, data BYTEA, revision, updated_at)  -- 1 dünya = 1 sətir!
```

**Binary Blobbing:** dünya → `[u16 w][u16 h][u8 3][fg][bg][ov]` → **zlib** →
`BYTEA`. 100×60×3-layer dünya = 18,005 raw bayt → ~400-900 bayt (məzamə görə).
10,000 dünya ≈ 8MB baza həcmi. "6000 blok = 6000 sətir" yanaşması mövcud deyil.

**RAM-əsaslı iş:** aktiv dünyanın bütün tiles-ları aktyorun yaddaşındadır.
Blok vurma **heç bir baza sorğusu tetiklemir** — yalnız `damage map`
(RAM) dəyişir. Save yalnız: (a) hər 10 dəqiqə dirty-dirsə, (b) dünya
boşalanda, (c) shutdown-da — və həmişə asinxron (aktyor copy götürüb
worker-a verir, özü simulyasiyaya davam edir).

**Redis (canlı qat):** `gt:online` SET + `gt:user:<id>:world` (TTL 180s).
Node çökəndə TTL öz-özünə təmizləyir. Redis yoxdursa server in-memory
fallback-a düşür və dayanmır (graceful degradation). Klient ~150 sətirlik
öz RESP implementasiyasıdır — xarici asılılıq minimal.

**Dev fallback:** `DATABASE_URL` boş olduqda eyni semantika fayl üzərində
(`data/users.json`, `data/worlds/start.bin`) — tək binary ilə lokal test.

## 6. Təhlükəsizlik (TDD §5)

| Təhdid | Qorum | Yer |
|---|---|---|
| Şifrə oğurluğu (DB sızmaları) | Argon2id (m=64MB, t=2, p=2), unikal salt, PHC formatı, constant-time müqayisə | `internal/auth/password.go` |
| Şifrə brute-force | istifadəçi üzrə 5 cəhd/20s bucket + mövcud olmayan hesabda da eyni vaxt yandırma (timing oracle yoxdur) | `internal/auth/service.go` |
| Token oğurluğu | JWT HWID claim-i ilə bağlı — başqa cihazda `token device mismatch` | `internal/auth/jwt.go` |
| Haker qayıdışı | HWID ban: cihaz ID-si bazada, YENİ hesabla da giriş qadağan | `store.HWIDBans` + `/admin/ban` |
| Uzaqdan qırma / qoyma | reach = oyunçu tile-ından Çebışev ≤ 2 (5×5); server mövqeyi əsasında | `game/room.go inReach` |
| Divar hacki (özünə qoyma) | placementdə oyunçu AABB overlap yoxlaması | `game/room.go playerOverlapsTile` |
| Item dupe | pickup qərarı TƏK aktyorda; drop-u bir qalib alır | `game/room.go pickup` |
| Inventar saxtakarlığı | say yalnız serverdə artır/azalır; klient yalnız `0x8B` alır | `game/room.go` |
| Paket seli / DDoS | Token bucket 90 paket/san (burst 180) → anında kick + log | `internal/ratelimit` |
| UDP spoofing | Hər UDP paketdə sessionId yoxlanılır (yalnış → sayılır + drop) | `server.handlePacket` |
| Protokol pozuntusu | Naməlum paket ID / oversize / pozulmuş struktura → kick | `internal/protocol` |
| Login seli | MaxLoginWorkers semaphore (Argon2 yaddaş sınırı) | config |

**HWID (brauzer klienti üçün qeyd):** veb klient localStorage-da sabit
təsadüfi cihaz ID-si saxlayır (brauzer MAC/IMEI oxuya bilmir). Native
klient (Part 2) real platform identifikatorlarını (machine GUID / Android
ID / IDFV kombinasiyası) göndərəcək — server tərəfi hazırdır və HWID-ni
opak sətir kimi davam edir.

## 6b. Part 4: kilid zənciri, ticarət və World Router

**Kilidlər (TDD Part 4 §1).** Dünya obyektində `lockGrid
map[int][]*Lock` — hər tile üçün örtüşən kilidlər. `EffectiveLockAt`
dünyada WL olduqda kiçik kilidləri nəzərə almır (passivləşmə tələbi).
Punch/place yolu: `LockAtTile → owner/access?` — hamısı O(1) hash
baxışı; rədd `TILE_DENY` + `NOTIFY(8)` ilə.

**Ticarət (TDD §4).** `tradeState` cütü hər iki sessiya id-sində
qeydiyyatdadır (`Room.trades map[uint32]*tradeState`). executeTrade
**verify-then-transfer** edir: əvvəl hər iki tərəfin itemi və yerini
yoxlayır, sonra tək mutex altında transfer. Disconnect → `remove()`
→ `endTrade(PartnerLeft)` → rollback + inventar resync. Item
itkisi/kopyalanması struktural olaraq mümkün deyil.

**World Router (TDD §6).** `Manager.SwitchPlayer(srcRoom, sess, world,
doorID)`: köhnə otaqda sync save → leave; hədəf Room tap/yarat
(LRU-ya görə otaqlar yaddaşda saxlanılır); sessiya **rebind** olunur
(`SetRoom`) — WS/UDP transportu bağlantını qorumadan paketlər yeni
otaya yönəlir. Klientə yeni `LOGIN_OK` + `WORLD_DATA` gedir.

**Chat (TDD §5).** `cmdChat` prosessoru: lokal yayım radiusu ~20 tile
(bubble + jurnal), `/bc` bütün otaqlara (`Manager` Broadcast),
`broadcast_cost` gems server tərəfində çıxılır.

## 6c. Part 5: anti-bot, RBAC, audit və operasiya qatı

```
WS/UDP paket → handlePacket
                 ├─ authed? ─── LOGIN → doWSLogin → registerSession
                 │                                ├─ maintenance qapısı (rola görə)
                 │                                └─ IPGuard.Join (max 3/IP)
                 ├─ ACTION paketi → IPGuard.AllowAction (30/san/IP)
                 │                    └─ aşma → IP ban → kickAllFromIP
                 └─ CLIENT_HASH → sha256 müqayisə → KICK 12 (modifikasiya)

Room aktyoru (hər dünya):
  punch/place → antibotOnPunch/Place (cooldown-dan ƏVVƏL)
                 ├─ eyni-ms interval ≥ 20 → triggerCaptcha(reason 0)
                 └─ eyni xana 30 dəq → triggerCaptcha(reason 1)
  simulate() → captcha vaxtı bitdi → KICK ("bot")
  chat() → mute qapısı → adminCommand (RBAC) → audit

Manager:
  sessIdx (sessiya reyestri: rol, dünya, invisible)
  audit ring (256, IP+HWID ilə) → /admin/audit
  alertStaff → evStaffAlert → yalnız Moderator+ snapshot-a çatır
  SetMaintenance → evMaintenance → zərif kick; Join qapısı
  ReloadItems → ItemDB.SwapFrom (atomik pointer dəyişimi)
```

Rol axını: `User.Role (DB)` → auth → `Session.role` → `playerEnt.role` →
LoginOK(son bayt) + snapshot `extra` + ChatMsg `role` → klient badge/rəng.
Canlı dəyişim `/setrole` (Developer) — `evSetRole` eventi otaqda dərhal
tətbiq olunur.

Ətraflı: `docs/MILESTONE-PART5.md`.

## 7. Nəzərdən keçiriləcək risklər / gələcək plan

* UDP üzərində şifrələmə: produksiyada DTLS və ya QUIC (+HMAC seq) — planlaşdırılıb
* Snapshot delta-kompressiyası (hazırda full-AOI; 10k CCU üçün delta lazım olacaq)
* Dünya şardinqi (bir dünyanın seqmentləri ayrı aktyorlarda)
* Login/Chat ayrı servis kimi (interfeyslər hazır)
* Fizika tick-rate 60Hz-ə qaldırıla bilər (config: `SIM_RATE`)
* Part 5: anti-bot (interval analizi, captcha), klient anti-cheat hash,
  RBAC rollar + admin komandaları, audit log + wealth alert, /reload
