# MILESTONE — PART 3: Əkmə, Calaq, Harvest və Təhlükəsiz İnventar

**Status: TAMAMLANDI** · Protokol v3 · Bütün testlər yaşıl.

Part 3-ün məqsədi TDD sənədinin §1-§5 tələbləridir: xarici item datası,
slotlu atomik inventar, əkmə/böyümə, calaq və server tərəfli harvest RNG.

---

## Qəbul meyarları ↔ nəticə

| TDD tələbi | Nəticə | Sübut |
|---|---|---|
| Item DB xarici JSON, RAM-da, recompile yox | ✅ `config/items.json` → `ITEMS_FILE` env → `LoadItemDBFile` | `TestItemDBJSONRoundTrip`, `TestItemDBCustomConfig` |
| 16 slot (maks 36), atomik əməliyyatlar, overflow → item yerə düşür | ✅ `Inventory{slots,cap}`, `AddItem→(added,leftover)`, `RemoveItem` atomik | `TestInventory*` (7 test), `TestPart3InventoryFullKeepsItemOnGround` |
| Toxum yalnız FG boş + altında qatı blok; plant thread-siz, Tile datasında | ✅ `Plant{Item,PlantedAt,HarvestAt}`, blob v3 | `TestWorldPlantRoundTrip`, `TestPart3PlantNeedsGround` |
| 4 mərhələ vizual, klient (now−planted) hesablayır | ✅ canvas: toxum→cücərti→kol→barlı ağac + progress bar | `webapp/static/client.js` `drawPlants()` |
| Calaq: Item DB yoxlaması, Target toxum, rədd halında toxum qalır | ✅ RAM hash map O(1) `SpliceTarget(a,b)` | `TestItemDBSeedAndSplice`, `TestPart3SeedsDontMix` |
| Harvest: 1 vuruş, RNG serverdə, rarity tərs mütənasib, 35% toxum, gems | ✅ `rollHarvest(db,seed,rng)` saf funksiya | `TestRollHarvest*` (4 test), `TestPart3MilestoneDoorTree` |
| **Milestone:** inventar açılır; Dirt+CaveBg calaq → Door Tree taymeri, böyüb bar verir; qıranda bloklar + gems yığılır | ✅ | **`TestPart3MilestoneDoorTree`** (canlı WS e2e) |

## Arxitektura qərarları

### 1. Item DB (TDD §1)
- `ItemDef`: id, name, type (block/seed/currency/world/clothing/tool/lock/
  consumable), rarity 1-99, max_stack (standart 200), hits, layer, solid,
  hazard, drop_self, grow_time (san), grows_item, color, edge.
- `NewItemDB` validasiya edir: id=0 rezerv, naməlum type rədd, toxum üçün
  grow_time>0 və grows_item mövcud, calaq reseptləri yalnız toxumlar arası.
- Tile cədvəlləri `[256]` massivlərində (solid/hits/hazard/drop/known) —
  xana yoxlamaları O(1). İd>255 item kimi yaşayır, tile ola bilməz.
- Kanonik fayl `config/items.json` (`cmd/genitems` ilə regenerasiya olunur);
  yüklənmərsə `DefaultItemDB()` fallback + warn.

### 2. İnventar (TDD §2)
- Slot massivi: `{Item,Count}[]` + cap. Aktyor goroutine tək sahibdir —
  mutex yoxdur, bütün əməliyyatlar seriallaşır (atomiklik strukturəndır).
- `AddItem` maksimum qədər yerləşdirir, qalanı `leftover` qaytarır → drop
  yerdə qalır + `NOTIFY(1)`. `RemoveItem` çatmazsa HEÇ NƏ çıxarmır.
- Köhnə map formatı (`{"1":20}`) `DecodeInventoryJSON` ilə miqrasiya olunur.
- Pickup-uğursuzluğunda drop-a 3s backoff — "Inventory Full" spamı yoxdur.
- Saxlanma: store-da string (JSON), `SaveInventory(ctx, uid, raw)`.

### 3. Bitkilər (TDD §3)
- `Plant{Item, PlantedAt, HarvestAt}` — `World.Plants map[int]*Plant`
  (açar `ty*w+tx`). Hər bitki üçün thread YOXDUR: Taymer yalnız başlanğıc/
  son vaxtların müqayisəsidir (`Grown(now)`, `Progress(now)`).
- Blob v3: v2 + `[u16 n]×{tx,ty,item,plantedAt,harvestAt}`. Decode v2/v1-i
  uzunluq fərqi ilə tanıyib miqrasiya edir; encode həmişə v3.
- `S2CPlantUpdate (0x8D)`: `[tx][ty][item][nowSec][harvestSec][flags]` —
  nowSec klient saat skew-i üçün; item=0 → silindi; bit0=splice, bit1=harvest.

### 4. Calaq (TDD §4)
- `plantOrSplice`: xanada bitki varsa `SpliceTarget(existing, seed)` hash
  map-i (simmetrik açar) O(1) baxış. 0 → `NOTIFY(2)`, toxum inventarda qalır.
- Tam böyümüş ağaca calaq yox → `NOTIFY(3)`.
- Uğurlu calaq: ikinci toxum atomik silinir, köhnə plant silinir, yerinə
  Target toxumu YENİ taymerlə əkilir (`PlantFlagSplice` + `NOTIFY(6)`).

### 5. Harvest RNG (TDD §5)
- Punch plant-yolunu blok yolundan ƏVVƏL yoxlayır. Böyümüşsə: bir vuruş,
  anında — `rollHarvest` dropları, `PlantFlagHarvest`, `NOTIFY(7)`.
- Böyüməmişsə: toxum drop kimi geri düşür (cəza yoxdur).
- `rollHarvest` SAF funksiyadır (db, seed, rng parametrli) — unit testlər
  statistik müddəalarla doğrulayır (gems ~0.95 rarity 80-də, toxum ~0.35).
- RNG: `rand.New(rand.NewSource(time.Now().UnixNano() ^ pid))` — manager
  səviyyəsində, aktyor daxilində tək.

### 6. Protokol v3
- item id-lər u16: PLACE, DROP_ITEM, DROP_SPAWN, INVENTORY slotları.
- INVENTORY: `[u8 slotCount][u8 n]×{[u16 item][u16 count]}`.
- Snapshot drop entity `extra=0` — item DROP_SPAWN-dan izlənir.
- Yeni C2S yoxdur: əkmə=PLACE (toxum), yığma=PUNCH. Anti-RNG: bütün
  qərarlar serverdə, klient yalnız paket görür.

## Testlər (18 yeni)

**Unit (`internal/game`):** items_test (6), inventory_test (10), room_test
(bitki/RNG/plantPacket — 8), world_test plant round-trip.

**E2E (`internal/server/e2e_part3_test.go`):**
- `TestPart3MilestoneDoorTree` — TAM axın: 4 toxum ək → 4 calaq (101+107→106)
  → PlantUpdate(106, splice) → 2s böyümə → punch → Notify(7) + bitki silinir
  → 4 qapı bloku + gems yığılır (walkTo maqnit yığması ilə).
- `TestPart3SeedsDontMix` — uyğunsuz calaq rəddi + toxum inventarda qalır.
- `TestPart3PlantNeedsGround` — altında qatı blok olmayan xana rəddi.
- `TestPart3ImmaturePunchReturnsSeed` — böyüməmiş ağac → toxum geri.
- `TestPart3InventoryFullKeepsItemOnGround` — 2 slot dolu, daş drop-u
  girə bilmir, NOTIFY(1), item yerdə qalır.

**Canlı test hiylələri** (gələcək partlar üçün də aktual):
1. Gorilla ReadMessage timeout-u bağlamanı ölçür — timeout-dan sonra eyni
   bağlantıdan OXUMA; paket gözləmə `collect()` (deadline-i absolut qoyub
   tam toplananda qayıdır) və `drainSnapshots` (snapshot axını fasiləsizdir)
   ilə həll olundu.
2. Oyunçu DoorCol (50) sütununda platformanın üstündə spawn olur; onun bədən
   xanasında ƏSAS QAPI overlay var → əkmə üçün qonşu sütunlar.
3. Place/Punch cooldown 200ms silindir — testlərdə 250-300ms sleep.
4. İstifadəçi adı regex `^[A-Za-z0-9_]{3,16}$` — ASCII.

## İnfrastruktur

- `GET /items.json` — item DB klientə (Cache-Control: no-store).
- `/status.json`-a `plants: {planted, spliced, harvested}` əlavə olundu.
- `config/items.json` Docker imajına COPY olunur; `ITEMS_FILE` env ilə
  istənilən yol göstərilə bilər (boş/itərsə default baza + warn).
- Köhnə hesabların map-format inventarları ilk girişdə slotlu formaya
  miqrasiya olunur və beləcə saxlanılır.

## Növbəti: Part 4
Ticarət, dünya kilidləri, iqtisadiyyat.
