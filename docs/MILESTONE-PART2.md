# MILESTONE QƏBUL TESTİ — PART 2

Part 2 TDD elementləri: *100×60 üç-layer dünya; server AABB fizikası;
yumruqla qırma (hits sistemi) → item düşür → maqnit → inventara pickup;
blok qoyma (boş xana + üstündə oyunçu yox); bedrock çərçivə, main door,
lava hazard; uzaqdan qırma / divar hackindən qoruma.*

Klaviatura idarəsi, blok üstündə gəzmə/zıplama Part 1-dən gəlir və
qüvvədədir.

---

## A. Canlı test (sifarişçi tərəfindən icra olunur)

1. **Qoşulma + StarterKit** — brauzerdə qeydiyyat: hotbar-da dərhal
   20 torpaq, 10 daş, 2 lava, 10 divar görünür (`0x8B INVENTORY`).
2. **Gəzmə / zıplama** — A/D/W: platformaların ÜSTÜNDƏ gəzilir, zıplama
   ~2.6 blok (server fizikası; klient yalnız proqnoz edir).
3. **Yumruqla qırma** — sol klik: torpaq 1 zərbə, daş 3, obsidian 10.
   Zərbələr arası çatlar görünür (`0x88 TILE_DAMAGE`), 5 saniyə
   toxunmayanda çatlar YOX OLUR (server bərpa edir).
4. **Drop → maqnit → pickup** — qırılan blok item kimi yerə düşür
   (`0x89`), 1 blok yaxınlıqda maqnitlə oyuncuya çəkilir, yığılanda
   `0x8A` + inventar sayı artır. **Server yalnız bir qalib seçir** —
   iki oyunçu eyni itemə yetişsə belə dupe mümkün deyil.
5. **Blok qoyma** — 1-9 ilə hotbardan item seç, sağ klik: boş xanaya
   qoyulur (inventar azalır). Divar itemi background-a, qatı bloklar
   foreground-a gedir. Öz üstünə qoymaq MÜMKÜN DEYİL.
6. **Item atma** — Q: seçili item yerə düşür, geri yığıla bilər.
7. **Lava hazard** — lava hovuzuna düş: qırmızı flash + itələmə
   (`0x8C PLAYER_EFFECT`), 600ms cooldown ilə təkrar zərər.
8. **Qapı / spawn** — EXIT işıqlı qapı overlay-dədir, ölüm/yenidən
   qoşulma oradan başlayır.
9. **Anti-cheat** — *"Uzaqdan vurma hacki"* açıq ikən uzaq bloka vur:
   blok qırılır kimi görünür, amma server rədd edir → blok yerinə
   qayıdır (qırmızı flash). Reach = oyunçudan Çebışev ≤ 2 tile (5×5).
10. **Server paneli** — `/status`-da yeni `drops` bloku: spawn edilən /
    yığılan itemlər, qəbul/reject olunan place-lər, reject punch-lar.

## B. Avtomatik testlər (sübut olaraq işlədilə bilər)

```
go test ./... -v
```

| Test | Sübut etdiyi Part 2 elementi |
|---|---|
| `TestDefaultWorldShape` | 100×60, bedrock çərçivə, lava hovuzları, obsidian sütun, qapı overlay-də |
| `TestWorldBlobV2Roundtrip` | 3-layer blob sıxılması və geri oxunması |
| `TestWorldBlobV1Migration` | köhnə Part 1 dünyası avtomatik v2-yə keçir |
| `TestBlockRegistry` | hits cədvəli (1/3/10), lava non-solid hazard, divar yalnız bg-yə |
| `TestPunchRejectAndBreak` | uzaq blok rədd + rollback; 3 zərbə → qırılma → DROP_SPAWN → maqnit pickup → INVENTORY |
| `TestPlaceBlockFromInventory` | düzgün place: BLOCK_UPDATE + inventar azalır |
| `TestPlaceRejections` | dolu xana / olmayan item / öz üstünə qoyma — hamısı rədd |
| `TestDropItemAndMagnetPickup` | Q atma → DROP_SPAWN → DROP_REMOVE → inventar geri |
| `TestDamageCracksAndReset` | çat faizləri (33/66) + 5 saniyədən sonra sıfırlanma broadcast |
| `TestLavaHazard` | lava hovuzuna girmək → PLAYER_EFFECT + itələmə |
| `TestWorldSavePersistence` | qırılan blok 3-layer blob şəklində bazada |
| `TestSpeedLimitIsEnforced`, `TestWSMovementIsServerAuthoritative` | Part 1 qorunur: fly/speed hack qeyri-mümkündür |

## C. Konfiqurasiya konstantları (server tərəfindən məcburi)

| Qayda | Dəyər | Harada |
|---|---|---|
| Reach (punch/place) | Çebışev ≤ 2 tile (5×5) | `game/room.go inReach` |
| Punch/Place cooldown | 200ms | `game/room.go` |
| Blok zədə reseti | 5 saniyə | `game/world.go DamageReset` |
| Drop maqnit / pickup | 40px / 22px | `game/room.go` |
| Drop despawn | 1 saat, maks 200 drop | `game/room.go` |
| Lava zərər / itələmə | 5 HP / VY −520, 600ms cooldown | `game/room.go hazardCheck` |
| Dünya | 100×60, 3 layer | `game/world.go` |
| Inventar save | hər 5s + çıxışda | `game/room.go maybeSaveInventories` |

## D. Nə hələ YOXDUR (bilərəkdən — Part 3+)

* Tam inventar UI (köçürmə/sıralama) — hotbar əsas funksiyanı verir
* Toxum sistemi (seed) və bitki böyüməsi
* Crafting (reseptlər) — `store.Inventory` interfeysi hazır olduğundan
  backend dəyişikliyi minimal olacaq
* Çoxlu dünyaya səyahət (qapı → başqa dünya; infrastruktur hazırdır)
* Can sağlamlığı/HUD (lava zərər hesablanır, ölüm yoxdur)
