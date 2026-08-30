# MILESTONE — PART 4: Kilidlər, Valyuta, Ticarət, Qapılar və Chat

**Status: TAMAMLANDI** · Protokol v4 · Bütün testlər yaşıl.

Part 4-ün məqsədi TDD sənədinin §1-§6 tələbləridir: kilid sahələri və
access idarəsi, atomik valyuta (gems/WL/DL/BGL + mağaza + compress),
iki fazalı təhlükəsiz ticarət, şifrəli qapılar və dünya keçidi, lokal +
pullu broadcast chat.

---

## Qəbul meyarları ↔ nəticə

| TDD tələbi | Nəticə | Sübut |
|---|---|---|
| Small/Big/Huge Lock yerləşdirmə nöqtəsindən 4×4/10×10/20×20 (radius 2/5/10 → 5×5/11×11/21×21) | ✅ `Lock{Item,OwnerName,Access}`, `lockGrid` O(1) | `TestWorldLockRadius`, `TestPart4LockChain…` |
| World Lock bütün dünyanı alır; kiçik kilidlər pasivləşir | ✅ `EffectiveLockAt`: WL varsa kiçik kilidlər nəzərə alınmır | `TestWorldWorldLockOverrides` |
| Qoyan = Owner; Access ver/ləğv (LockManage) | ✅ `LockAddAccess/LockRemoveAccess`, yalnız sahib | `TestPart4LockAccess*` |
| Hər punch/place O(1) zəncir: kilid→owner/access→icazə/rədd + qırmızı punch effect | ✅ `canBuild()` zənciri + `TILE_DENY` → klientdə qırmızı X | `TestPart4LocksE2E` |
| Kilidi yalnız sahibi qıra bilər | ✅ `punchLock`: sahibin ilk punch-ı kilidi götürür (drop + `LOCK_INFO(0)` broadcast) | `TestPart4LocksE2E` |
| Gems atomik server tərəfli; 5 vizual dərəcə (say → rəng) | ✅ gems = item 10; klient `gemTierColor()`: 1-4 sarı, 5-9 göy, 10-49 qırmızı, 50-99 yaşıl, 100+ bənövşəyi | `TestPart4StoreCompressE2E` |
| Store: 2000 gems → 1 WL | ✅ `StoreBuy` + item DB `store` bölməsi; kifayət etməsə `NOTIFY(11)` | `TestPart4StoreCompressE2E` |
| Compress: 100 WL↔DL, 100 DL↔BGL, Item_Count atomik | ✅ `packs_into/packs_count` zənciri; `Compress{Action}` | `TestPart4StoreCompressE2E` |
| /trade → sorğu → hər iki ekranda UI | ✅ `TRADE_REQ` ↔ `TRADE_INVITE` + modal | `TestPart4TradeE2E` |
| Offer mərhələsi: əşya əlavə/çıxarma → Accept-lər sıfırlanır | ✅ hər `TRADE_OFFER` → `youAcc=theyAcc=0` | `TestPart4TradeE2E` |
| Lock mərhələsi: əşya dəyişməz + "DO YOU AGREE?" | ✅ phase 1-də offer rədd edilir | `TestPart4TradeE2E` |
| Hər iki təsdiq millisaniyəsində atomik tranzaksiya | ✅ verify-then-transfer tək otaq mutex-i altında | `TestPart4TradeE2E` |
| Disconnect → rollback, item itmir/kopyalanmır | ✅ `endTrade(PartnerLeft)` + inventar resync | `TestPart4TradeDisconnectRollbackE2E` |
| Door: Target_World + Door_ID atributları | ✅ `DoorAttr` blob v4 + `DOOR_SET`/`DOOR_INFO` | `TestPart4Door*` |
| Şifrəli qapılar (modal UI, sahib təyin edir) | ✅ sahib şifrəsiz keçir, qalanları şifrə ilə | `TestPart4DoorPassword*` |
| Dünyalararası keçid: session bağla, data saxla, router ilə teleport | ✅ `Manager.SwitchPlayer` (sync save + SetRoom rebind) | `TestPart4ChatAndWorldSwitchE2E` |
| Lokal chat: eyni dünya + blok məsafəsi, bubble + chat pəncərəsi | ✅ radius ~20 tile, `CHAT_MSG(kind=0)` + canvas bubble | `TestPart4Chat*` |
| /bc pullu broadcast (gems) | ✅ `broadcast_cost` (50) gems çıxılır, bütün serverə | `TestPart4ChatAndWorldSwitchE2E` |
| Komanda prosessoru (/ping /respawn /find /trade /drop /help) | ✅ `cmdChat` switch | `TestPart4ChatCommands` |
| **Milestone:** 1-ci komp WL qoyur → 2-ci qıra bilmir → icazə → qırır; 10 WL ↔ 500 torpaq; kəsintidə itki/kopyalanma YOX | ✅ | **`TestPart4LocksE2E`, `TestPart4TradeE2E`, `TestPart4TradeDisconnectRollbackE2E`** (canlı WS e2e, iki «kompüter» = iki bağlantı) |

---

## Arxitektura qərarları

### 1. Kilidlər (TDD §1)
- `World.Locks []Lock` + `lockGrid map[int][]*Lock` — hər tile üçün
  örtüşən kilidlər siyahısı; place/punch O(1) tapır.
- `EffectiveLockAt(tx,ty)`: əgər dünyada WL varsa → WL; yoxsa tile-ın
  öz radius kilidi. Beləliklə «WL qoyulanda kiçik kilidlər pasivləşir»
  tələbi təbii şəkildə ödənilir (kiçik kilidlərDB-də qalır, amma
  effektiv deyil).
- Owner yeganə avtoritet **ad** ilə müqayisə olunur (`OwnerName`);
  `Access` lowercase adlar toplusu.
- Kilidi qırmaq: sahibin ilk punch-ı (`hits` yığılmır) — kilid bloku
  silinir, item drop kimi düşür, hamıya `LOCK_INFO(item=0)` gedir.
  (Qəsdən sadələşdirilmiş davranış — sənədləşdirilib.)

### 2. Valyuta və mağaza (TDD §2-§3)
- Gems adi item kimi (id 10) — atomiklik inventarın öz atomic
  əməliyyatlarından gəlir; server heç bir «klient hesabı»na güvənmir.
- Store qiymətləri item DB-də: `store: {"20": 2000}` — recompile yox.
- Compress `packs_into/packs_count` sahələri ilə sadə ümumiləşmə:
  20→(100)→21→(100)→22; `Compress{Item, Action, Count}` paketi hər
  addımı atomik icra edir, çatmazsa `NOTIFY(12)`.

### 3. Ticarət (TDD §4) — verify-then-transfer
```
offer dəyişəndə: youAcc = theyAcc = 0
hər phase-0 accept: qarşı tərəf də qəbul edibsə → phase 1 (Lock)
phase 1-də offer rədd; hər iki accept → executeTrade():
  1) VERIFY: hər iki tərəfin inventarında itemlər VAR? hər ikisinə
     yer AÇILIR? (yer açılmırsa → TRADE_ERROR, rollback)
  2) TRANSFER: tək mutex altında A→B, B→A Remove/Add
  3) hər ikisinə INVENTORY resync + TRADE_END(0)
disconnect/cancel → endTrade(rollback) + INVENTORY resync
```
Kəsintidə item itkisi/kopyalanması **struktural olaraq mümkün deyil**:
transfer yalnız hər iki təsdiq otağın eyni anında mövcud olduğu
millisaniyədə, tək kilid altında baş verir.

### 4. Qapılar və World Router (TDD §6)
- `DoorAttr{TargetWorld, DoorID, Password, OwnerID, OwnerName}` —
  blob v4-də saxlanılır; placed door (blok 8) atributsuz da mövcuddur.
- `doorEnter`: atributsuz + sahib → `DOOR_INFO(owned=1)` (edit paneli);
  şifrəli + şifrəsiz sorğu → `DOOR_INFO(hasPassword=1)` (modal);
  dolu → `Manager.SwitchPlayer(room, sess, target, doorID)`.
- `SwitchPlayer`: köhnə otaqda save (sync) + leave → hədəf otağı tap/yl
  (məhdud sayda) → join → **eyni sessiya** yeni otağa rebind olunur
  (`SetRoom`), yeni `LOGIN_OK` + `WORLD_DATA` göndərilir.
- Door_ID: hədəf dünyada eyni ID-li qapı axtarılır → yanında spawn;
  tapılmasa dünyanın əsas spawn-ı.

### 5. Chat (TDD §5)
- `CHAT` C2S → lokal yayım (radius ~20 tile), `/` prefiksi komanda
  prosessoruna gedir. 300ms cooldown, boş/spam rədd.
- `/bc` — `broadcast_cost` gems çıxılır (çatmırsa `NOTIFY(11)`), bütün
  aktiv otaqlara `CHAT_MSG(kind=1)`.
- `/find <ad>` — presence-dən oyunçunun dünyası; `/trade <ad>` — ad ilə
  sessiya tapıb dəvət; `/ping`, `/respawn`, `/help`, `/drop <item> <say>`.

### 6. Protokol v4 (ətraflı: `docs/PROTOCOL.md`)
- 11 yeni C2S (0x08-0x12), 7 yeni S2C (0x8F-0x95), NOTIFY 8-14.
- Dünya blobu v4: plants-dən sonra `kilidSayı×{…}` + `qapıSayı×{…}`;
  v1/v2/v3 bloblar uzunluq fərqi ilə avtomatik miqrasiya olunur.

---

## Klient UI (webapp, protokol v4)

- **Chat**: ENTER → giriş sətri; jurnal (lokal/açık/broadcast rəngləri),
  oyunçuların başı üstündə speech bubble (4.2s, fade).
- **Kilidlər**: sahə rəngli örtük + kəsik kənar (sahib=qızıl, icazən
  var=yaşıl, yad=mavi) + sahib adı etiketi; TILE_DENY → qırmızı X;
  **L** düyməsi → yaxın kilidin access paneli (ver/sil).
- **Ticarət**: dəvət modalı → iki sütunlu pəncərə (sən/o), inventar
  şəklindən kliklə offer əlavə (shift=+10), təklifdən sağ klik çıxar,
  Accept/«DO YOU AGREE?»/Ləğv; phase göstəricisi.
- **Mağaza + compress**: inventar panelində 💎 MAĞAZA düyməsi (gems ilə
  WL alış) + pack/unpack düymələri (100 WL→1 DL ↔ əksinə).
- **Qapılar**: qoyulmuş qapı qrafiki + hədəf etiketi + 🔒; üstünə
  düşəndə avtomatik keçid; sahibin kliklə açdığı edit modalı
  (hədəf/ID/şifrə); şifrə modalı; əsas qapı → dünya seçim paneli.
- **Gems tier-ləri**: drop və mağazada say → rəng (5 dərəcə).

## Testlər

- `internal/game/room_part4_test.go` — 11 unit/inteqrasiya testi
  (kilid zənciri, access, WL override, punch, store, compress, trade
  rollback, chat komandaları, qapı keçidi, /bc, iki-otaq world switch).
- `internal/server/e2e_part4_test.go` — 5 canlı WS e2e testi
  (milestone ssenariləri yuxarıdakı cədvəldə).
- `go test ./... -count=1` → **game ok · protocol ok · server ok**.
