# MILESTONE QƏBUL TESTİ — PART 1

TDD-də göstərilən nəticə: *"qrafikası olmayan, ağ ekran və kublardan ibarət
test mühiti; iki və ya daha çox kompyuterdən qoşulma; kubların eyni vaxtda,
pingsiz hərəkəti; server terminalında paketlərin loglanması."*

Aşağıda hər tələbin **necə sübut olunduğu** var.

---

## A. Canlı test (sifarişçi tərəfindən icra olunur)

1. **Qoşulma** — test mühitinin URL-i brauzerdə açılır (2 ayrı kompyuter,
   telefon, və ya 2 tab). Qeydiyyat → avtomatik daxil olma.
2. **Sinxron hərəkət** — A/D basın: digər ekranda kub eyni anda hərəkət
   edir (server 30Hz snapshot + klient 100ms interpolyasiya).
3. **PING** — HUD-da real RTT (1 san-də bir ölçülür).
4. **Speedhack sübutu (rubberbanding)** — HUD-dakı
   *"Speedhack simulyasiya"* açılır: klient 10 blok/san "göstərir",
   server isə 3 blok/san icazə verir → kub dəfələrlə geri çəkilir,
   `RUBBERBAND` sayğacı artır. **Bu, TDD §1-dəki dəqiq ssenaridir.**
5. **Blok prediction/rollback** — bloka 3 kliklə vurun (qırılır);
   *"Uzaqdan vurma hacki"* açıq ikən uzaq bloka vurun — blok "qırılır"
   kimi görünür və ~ping müddətində **yerinə qayıdır** (qırmızı flash).
6. **Server terminalı** — `/status` panelində CANLI: hər paket/san (giriş/çıxış
   qrafiki), sessiya cədvəli (istifadəçi, transport, paket sayı), log axını,
   dünya statistikası, save nəticələri.
7. **UDP sübutu** — server maşınında:
   `./udpbot -addr <host>:8080 -name test`
   Bot saf UDP ilə qoşulur, hərəkət edir və hər iki klientdə görünür;
   terminalda pps statistikası çap olunur.
8. **Yükləmə sübutu** — `./udpbot -n 150 -quiet -duration 60s`:
   ~4,500 paket/san giriş, ~4,500 çıxış, CPU <25% (2 nüvə), RAM ~3MB.

## B. Avtomatik testlər (sübut olaraq işlədilə bilər)

```
go test ./... -v
```

| Test | Sübut etdiyi TDD elementi |
|---|---|
| `TestSpeedLimitIsEnforced` | §1: 10 san güclü hərəkət → server maksimum 3 blok/san verir |
| `TestWSMovementIsServerAuthoritative` | §1: koordinatı SERVER hesablayır (ackX yalnız serverdən) |
| `TestTwoClientsSeeEachOther` | milestone: iki klient bir-birini görür |
| `TestPunchRejectAndBreak` | §3: uzaqdan vurma rədd (rollback tetikleyici), 3 zərbə ilə qırılma |
| `TestRateLimitKick` | §5: 600 paket seli → kod 9 ilə kəsilmə |
| `TestHWIDBan` | §5: ban edilmiş cihaz YENİ hesabla da gire bilmir |
| `TestUDPClientFullFlow` | §3: saf UDP login + input + snapshot |
| `TestTokenReconnect` | §5: JWT qayıdış + oğurlanmış tokenin rəddi |
| `TestWorldSavePersistence` | §4: qırılan blok blob şəklində bazaya yazılır və geri oxunur |
| `TestArgon2HashAndVerify`, `TestJWT*` | §5: şifrə/token təhlükəsizliyi |

## C. Ölçülmüş göstəricilər (bu mühitdə)

| Göstərici | Dəyər | Şərait |
|---|---|---|
| Giriş paketi/san | ~4,500 | 150 UDP bot × 30Hz |
| Çıxış (snapshot) | ~4,100/s, 2.1MB/s | AOI aktiv |
| CPU | ~20% (2 nüvəlik sandbox) | 150 CCU |
| Heap | ~3MB | 150 CCU |
| Snapshot ölçüsü | 19 bayt (0 entity) | bayt sıxılması |
| Dünya blob | 5,404 → 62 bayt (1.1%) | zlib |
| Ping təsiri | 150ms-də vizual fərq yoxdur | prediction + interp |

## D. Nə hələ YOXDUR (bilərəkdən — Part 2+)

* Qrafika/fizika zənginliyi (tile render, itemlər) — Part 2
* Dünya qapıları / çoxlu dünyaya səyahət (infrastruktur hazırdır: `game.Manager`
  çoxlu dünya aktyoru dəstəkləyir)
* UDP üzərində şifrələmə (DTLS/QUIC) — produksiya sərtləşdirməsi
* Chat (TCP kanalı nəzərdə tutulub, implementasiya Part 2-də)
