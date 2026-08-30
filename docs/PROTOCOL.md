# PROTOKOL SPESİFİKASİYASI (v5)

> **v5 = v4 + Part 5**: anti-bot captcha, klient bütövlük hash-i, RBAC
> rolları, maintenance. Aşağıda v4 paketləri olduğu kimi, yeni v5
> paketləri isə «(Part 5)» etiketi ilə verilir.

Binar, bayt-səviyyəsində, **little-endian**. Hər paket ≤ 1400 bayt (bir UDP
datagramı). Stringlər: `[u8 uzunluq][baytlar UTF-8]`. Blok id-ləri 1 bayt,
item id-ləri (Part 3-dən) **u16**.

Brauzer klienti WebSocket (binary frame) ilə, native klientlər saf UDP ilə
eyni paketləri göndərir. UDP-də identifikasiya üçün hər oyun paketində
`sessionId` daşınır (server yoxlayır — spoof qoruması).

**v5 dəyişiklikləri (Part 5):** login versiyası 5; yeni C2S paketləri
CLIENT_HASH(0x13), CAPTCHA_ANSWER(0x14); yeni S2C paketi CAPTCHA(0x96);
LOGIN_OK-a `role` baytı; CHAT_MSG-ə `role` baytı; snapshot oyunçu
entity-sinin `extra` baytı = RBAC rolu (badge renderi üçün); LOGIN_FAIL
kodları 10 (IP limiti), 11 (texniki fasilə), 12 (klient modifikasiya
olunub); NOTIFY kodları 15 (mute), 16 (captcha yanlış), 17 (icazə yoxdur).

**v4 dəyişiklikləri (Part 4):** login versiyası 4; yeni C2S paketləri
CHAT(0x08), TRADE_REQ/OFFER/ACCEPT/CANCEL(0x09-0x0C), LOCK_MANAGE(0x0D),
DOOR_SET/ENTER(0x0E/0x0F), SWITCH_WORLD(0x10), STORE_BUY(0x11),
COMPRESS(0x12); yeni S2C paketləri CHAT_MSG(0x8F), TRADE_INVITE(0x90),
TRADE_STATE(0x91), TRADE_END(0x92), LOCK_INFO(0x93), TILE_DENY(0x94),
DOOR_INFO(0x95); NOTIFY kodları 8-14; dünya blob-u v4 (kilid+qapı
bölmələri). v3 klientlər versiya uyuşmazlığı ilə rədd edilir.

**v3 dəyişiklikləri (Part 3):** login versiyası 3; item id-lər hər yerdə
**u16** (PLACE, DROP_ITEM, DROP_SPAWN, INVENTORY slotları); INVENTORY slotlu
formatda (`[u8 slotCount][u8 n]×{[u16 item][u16 count]}`); yeni paketlər
**0x8D PLANT_UPDATE** və **0x8E NOTIFY**; dünya blob-u v3 (bitkilərlə);
snapshot drop entity-si artıq item daşımır (`extra=0`, item DROP_SPAWN-dan).
Yeni C2S paketi YOXDUR — əkmə = PLACE, yığma = PUNCH.

**v2 dəyişiklikləri (Part 2):** login versiyası 2; PUNCH-a `layer` baytı;
yeni paketlər PLACE / DROP_ITEM / TILE_DAMAGE / DROP_SPAWN / DROP_REMOVE /
INVENTORY / PLAYER_EFFECT; BLOCK_UPDATE-ə `layer`; snapshot entity-nə
`extra` baytı; dünya blob-u 3-layer. v1 klientlər `0x01 kod=1` (köhnə
versiya) ilə rədd edilir.

## C2S (klient → server)

### 0x01 LOGIN — ilk paket (authentifikasiya)
```
[u16 protokolVersiyası=2][u8 mod][str username][str secret][str hwid]
mod: 0=şifrə ilə giriş, 1=qeydiyyat, 2=JWT token ilə qayıdış
secret: mod 0/1 üçün şifrə, mod 2 üçün token
```

### 0x02 INPUT — 30Hz hərəkət niyyəti (MÖVQE YOX!)
```
[u32 sessionId][u32 seq][u8 inputMask]
inputMask bitləri: 1=sol, 2=sağ, 4=tullan, 8=aşağı
```
> Diqqət: klient heç vaxt koordinat göndərmir. Bu paket klientin
> yeganə "səsi"dir: "bu düymələr basılıdır".

### 0x03 PING
```
[u32 sessionId][u32 clientTimeMs]
```

### 0x04 PUNCH — bloka vurma niyyəti
```
[u32 sessionId][u32 seq][u16 tileX][u16 tileY][u8 layer]
layer: 0=foreground, 1=background, 2=overlay
```

### 0x05 LOGOUT — səliqəli çıxış
```
[u32 sessionId]
```

### 0x06 PLACE — inventardan blok qoyma / toxum əkmə niyyəti
```
[u32 sessionId][u32 seq][u16 tileX][u16 tileY][u8 layer][u16 itemID]
```
Server təkrar yoxlayır: inventarda item varmı, layer düzgündür, xana boşdur,
oyunçu içində deyil, reach (5×5) — hər biri pozulsa BLOCK_UPDATE ilə rollback.

**Toxum (type=seed) üçün:** layer 0 məcburidir; server plantOrSplice yoluna
keçir — xanada bitki varsa CALAQ yoxlaması, yoxdursa yeni əkmə (FG boş +
overlay boş + altında qatı blok). Nəticə PLANT_UPDATE + NOTIFY ilə bildirilir.

### 0x07 DROP_ITEM — inventardan item atma (Q düyməsi)
```
[u32 sessionId][u32 seq][u16 itemID][u8 count]
```

### 0x08 CHAT — chat mesajı / komanda (Part 4 §5)
```
[u32 sess][str mətn (max 256)]
```
Komandalar: `/ping`, `/respawn`, `/find <ad>`, `/trade <ad>`, `/bc <mesaj>`,
`/help`. `/bc` gems xərcləyir (`broadcast_cost`, standart 50).

### 0x09 TRADE_REQ — ticarət təklifi göndər / dəvəti qəbul et (Part 4 §4)
```
[u32 sess][u32 hədəfEntityID]
```
Qarşı tərəf onsuz da səni dəvət edibsə, bu paket dəvəti **QƏBUL** edir
(iki AddNotAllowed istiqamətli handshake).

### 0x0A TRADE_OFFER — təklifi dəyiş (yalnız Offer mərhələsində)
```
[u32 sess][u8 əməliyyat][u16 itemID][u16 say]
```
əməliyyat: 0=əlavə, 1=çıxar, 2=hamısını təmizlə. **Hər dəyişiklikdə hər iki
tərəfin Accept-i sıfırlanır** (TDD §4).

### 0x0B TRADE_ACCEPT — mərhələni təsdiqlə
```
[u32 sess][u8 mərhələ]   # 0 = Offer qəbulu, 1 = son "DO YOU AGREE?"
```

### 0x0C TRADE_CANCEL — ticarəti ləğv et
```
[u32 sess]
```

### 0x0D LOCK_MANAGE — kilid access listini idarə et (yalnız sahib)
```
[u32 sess][u16 tx][u16 ty][u8 əməliyyat][str istifadəçiAdı]
```
əməliyyat: 1=icazə ver, 2=icazəni ləğv et.

### 0x0E DOOR_SET — qapı atributlarını təyin et (Part 4 §6)
```
[u32 sess][u16 tx][u16 ty][str hədəfDünya][str qapıID][str şifrə]
```

### 0x0F DOOR_ENTER — qapıdan keç
```
[u32 sess][u16 tx][u16 ty][str şifrə]
```
Keçid → yeni `LOGIN_OK` + `WORLD_DATA`; şifrəli qapı → `DOOR_INFO`;
əsas qapı / atributsuz qapı → `DOOR_INFO`; yanlış şifrə → `NOTIFY(13)`.

### 0x10 SWITCH_WORLD — başqa dünyaya keç (əsas qapı paneli)
```
[u32 sess][str dünyaAdı]
```

### 0x11 STORE_BUY — mağazadan gems ilə alış (Part 4 §3)
```
[u32 sess][u16 itemID][u16 say]   # qiymət item DB `store` bölməsindən
```

### 0x13 CLIENT_HASH — klient bütövlük özəti (Part 5 §2)
```
[u32 sessionId][str sha256Hex]
```
Klient LOGIN_OK-dan dərhal sonra öz kodunun SHA-256 hash-ini göndərir.
Server `CLIENT_HASH` konfiqi ilə müqayisə edir (`auto` = göndərilən
client.js-in öz hash-i). Uyğuşmazlıq → **KICK kod 12** — modifikasiya
olunmuş klient dərhal qoparılır. Boş konfiq = yoxlama deaktiv.

### 0x14 CAPTCHA_ANSWER — bot yoxlamasının cavabı (Part 5 §1)
```
[u32 sessionId][str kod]
```
Captcha modalına yazılan 3 rəqəmli kod. Yanlış → NOTIFY 16 (modal
yenidən göstərilir); düzgün → dondurma qalxır; cavabsız 60s → KICK.

### 0x12 COMPRESS — valyuta compress / decompress
```
[u32 sess][u16 itemID][u8 əməliyyat][u16 say]
```
əməliyyat 0=pack (say×packs_count ədəd → say ədəd packs_into),
1=unpack (əksinə). Zəncir: 100 WL→1 DL, 100 DL→1 BGL.

---

## S2C (server → klient)

### 0x81 LOGIN_OK
```
[u32 sessionId][u32 playerId][str jwtToken][i16 spawnX][i16 spawnY]
[str worldName][u16 worldW][u16 worldH][u16 simRateHz][u16 snapshotEvery]
[u8 role]                              ← Part 5: RBAC (0-4)
role: 0=Player, 1=VIP, 2=Moderator, 3=Admin, 4=Developer
```
Klient bundan sonra **dərhal** `0x13 CLIENT_HASH` göndərir (bütövlük).

### 0x82 LOGIN_FAIL
```
[u8 kod][str mesaj]
kod: 1=versiya, 2=auth, 3=ad götürülmüş, 4=CİHAZ BANLI, 5=server dolu,
     6=protokol, 7=yanlış ad, 8=çox cəhd, 9=rate limit,
     10=IP limiti (Part 5: eyni IP-dən çox hesab),
     11=texniki fasilə (Part 5: yalnız Moderator+ keçir),
     12=klient modifikasiya olunub (Part 5: hash uyğuşmur)
```

### 0x83 SNAPSHOT — avtoritet dünya vəziyyəti (30Hz)
```
[u32 serverTick][u32 lastInputSeq][i16 ackX][i16 ackY][i16 ackVX][i16 ackVY]
[u16 entitySayı] x N {
  [u32 entityId][i16 x][i16 y][u8 state][u8 extra]
}
state bitləri: 1=sağa baxır, 2=yerdə, 4=hərəkətdə, 128(0x80)=DROP entity-si
extra: drop entity-si üçün 0 (item DROP_SPAWN-dan izlənilir); oyunçu
entity-si üçün **v5-dən etibarən RBAC rolu** (badge renderi).
(join-də mövcud drop-ların hamısı üçün DROP_SPAWN göndərilir)
Görünməz (invisible) moderator adi oyunçuların snapshot-ına DÜŞMÜR.
```
`ack*` alanları YALNIZ qəbul edən oyunçuya aiddir (rubberband lövbəri).
Entity siyahısı AOI (48 tayl radius, maks 60) ilə filtrlənib — drop-lar da
snapshot-a düşür (state bit7).

### 0x84 PONG
```
[u32 clientTime][u32 serverTimeMs]
```

### 0x85 BLOCK_UPDATE — blok dəyişdi (qırılma/qoyma təsdiqi VƏYA rollback)
```
[u16 tileX][u16 tileY][u8 layer][u8 blockId]
blockId=0 → blok qırıldı (server təsdiqi)
blockId≠0 → klientin proqnozu RƏDD edildi, blok bu id ilə yerinə qayıdır
```

### 0x86 KICK
```
[u8 kod][str səbəb]
```

### 0x87 WORLD_DATA — qoşulanda tam dünya (zlib blob)
```
[str worldName][u16 w][u16 h][zlib: blob v3]
blob v4: [u16 w][u16 h][u8 layerSayı=3][fg w*h][bg w*h][overlay w*h]
         [u16 plantSayı]×{[u16 tx][u16 ty][u16 itemID][u32 plantedAtSec][u32 harvestAtSec]}
         [u16 kilidSayı]×{[u16 tx][u16 ty][u16 item][u64 sahibID]
                           [str sahibAdı][u8 n]×{[str icazə]}}
         [u16 qapıSayı]×{[u16 tx][u16 ty][str hədəf][str qapıID][str şifrə]
                         [u64 sahibID][str sahibAdı]}
```
Blob-un bazada saxlanan formada olması ilə EYNİdir (Binary Blobbing).
Köhnə v1/v2/v3 blob-lar uzunluq fərqi ilə tanınıb avtomatik v4-ə
miqrasiya olunur (kilid/qapı bölmələri boş qalır). Klient böyümə faizini
`(now − plantedAt) / (harvestAt − plantedAt)` ilə ÖZÜ hesablayır.

### 0x88 TILE_DAMAGE — çat vəziyyəti (broadcast)
```
[u16 tileX][u16 tileY][u8 layer][u8 zədəFaizi]
zədəFaizi: 0-100 (0 = zədə sıfırlandı — 5 saniyə toxunulmayan blok bərpa olunur)
```

### 0x89 DROP_SPAWN — yerə item düşdü
```
[u32 dropID][u16 itemID][u8 count][i16 x][i16 y]
```

### 0x8A DROP_REMOVE — item yığıldı / yoxa çıxdı
```
[u32 dropID]
```
> Yığılmanı yalnız BİR oyunçu qazanır (server qərarı, anti-dupe).

### 0x8B INVENTORY — inventarın tam vəziyyəti (slotlu, v3)
```
[u8 slotCount][u8 n] × { [u16 itemID][u16 count] }
```
`slotCount` = maksimum slot (standart 16, hard cap 36). Server tərəfli atomik
əməliyyatlardan sonra göndərilir; overflow halında item inventara GİRMİR.

### 0x8C PLAYER_EFFECT — effekt (hazard zərəri və s.)
```
[u32 entityId][u8 effect][u8 dəyər]
effect: 1=hazard zərəri (lava), dəyər = zədə miqdarı
```

### 0x8D PLANT_UPDATE — bitki əkildi / calaq olundu / silindi (Part 3)
```
[u16 tileX][u16 tileY][u16 itemID][u32 nowSec][u32 harvestSec][u8 flags]
```
`itemID=0` → xanadakı bitki silindi (yığıldı). `nowSec` server vaxtıdır —
klient saat fərqini (skew) bununla hesablayır. `flags` bitləri:
1=splice (calaq effekti), 2=harvest (yığım effekti). Join-də mövcud bitkilərin
hər biri üçün göndərilir (blob-dakı plantedAt saxlanmaqla).

### 0x8E NOTIFY — klient bildirişi (toast, Part 3 + Part 4)
```
[u8 kod]
kod: 1=inventar doludur, 2=toxumlar qarışmır, 3=artıq böyüyür,
     4=torpaq yoxdur, 5=əkildi, 6=calaq oldu, 7=yığıldı,
     8=kilidlidir (icazən yoxdur), 9=ticarət üçün yer yoxdur,
     10=chat rədd edildi, 11=gems çatmır, 12=item çatmır,
     13=qapı şifrəsi yanlış, 14=hədəf dünya doludur/mövcud deyil,
     15=mute-lisiniz (chat qadağası, Part 5),
     16=captcha kodu yanlış (Part 5),
     17=bu əmr üçün icazəniz yoxdur (RBAC, Part 5)
```

### 0x8F CHAT_MSG (Part 4 §5 + Part 5 role)
```
[u32 entityID][str ad][str mətn][u8 növ][u8 role]   ← role (Part 5)
```
növ: 0=lokal (eyni dünya + ~20 tile radius + speech bubble), 1=`/bc`
broadcast (bütün server), 2=sistem cavabı (/ping, /find, xətalar).

### 0x90 TRADE_INVITE — sənə ticarət təklifi gəldi (Part 4 §4)
```
[u32 gələnEntityID][str gələnAd]
```
Klientdə «Qəbul / Ləğv» modalı açılır; qəbul = əks `TRADE_REQ`.

### 0x91 TRADE_STATE — ticarət pəncərəsinin tam vəziyyəti
```
[u8 mərhələ][str tərəfdaşAdı][u8 sənQəbul][u8 oQəbul]
[u8 n]×{[u16 itemID][u16 say]}        # sənin təklifin
[u8 m]×{[u16 itemID][u16 say]}        # tərəfdaşın təklifi
```
mərhələ: 0=Offer (itemlər dəyişə bilər), 1=Lock (dondurulub +
"DO YOU AGREE?"). Maksimum 10 item növü / tərəf.

### 0x92 TRADE_END — ticarət bitdi
```
[u8 nəticə]   # 0=uğurlu, 1=ləğv, 2=tərəfdaş çıxdı (rollback), 3=xəta (rollback)
```
Hər nəticədə iştirakçılara cari `INVENTORY` də göndərilir (resync).

### 0x93 LOCK_INFO — kilid məlumatı (Part 4 §1)
```
[u16 tx][u16 ty][u16 kilidItem][str sahib][u8 n]×{[str ad]}
```
kilidItem=0 → kilid silindi (sahibi qırdı). Qoyulanda hamıya broadcast,
join-də mövcud kilidlər üçün göndərilir.

### 0x94 TILE_DENY — icazəsiz əməliyyat rəddi
```
[u16 tx][u16 ty][u8 səbəb]   # 0 = kilidli
```
Klient proqnozunu geri alır və qırmızı **X "punch effect"** göstərir.

### 0x95 DOOR_INFO — qapı atributları (Part 4 §6)
```
[u16 tx][u16 ty][str hədəfDünya][str qapıID][u8 şifrəli][u8 sahibinki]
```
sahibinki=1 → redaktə paneli; şifrəli=1 → şifrə modalı; hədəf boş +
sahibinki=0 → dünya seçim paneli (əsas qapı).

### 0x96 CAPTCHA — bot yoxlaması çağırışı (Part 5 §1)
```
[str kod(3)][u8 səbəb][u8 saniyə]
səbəb: 0 = vurğu intervalı bot-a uyğun (auto-clicker)
       1 = eyni xanada davamlı fəaliyyət (auto-farm)
```
Oyunçu **dondurulur** (input-ları sayılmır) və vizual captcha alır —
ağac şəklinin üstündə 3 rəqəmli kod, geri sayım `saniyə` ilə. Vaxt
bitəndə cavab verilməsə oyunçu atılır (kick mesajında "bot" keçir).

---

## Blok / item ID-ləri (Part 3)
```
BLOKLAR (tile, ≤255):
0 = hava
1 = torpaq      (fg, solid, 1 zərbə, item düşür)
2 = bedrock     (fg, solid, qırılmaz)
3 = daş         (fg, solid, 3 zərbə, item düşür)
4 = obsidian    (fg, solid, 10 zərbə, item düşür)
5 = lava        (fg, NON-solid hazard: zərər + itələmə, qırıla bilər)
6 = əsas qapı   (overlay, qırılmaz — spawn nöqtəsi)
7 = mağara divarı (bg, qırıla bilər, item düşür — collision-a girMİR)
8 = qapı bloku  (fg, NON-solid, 3 zərbə, qoyula bilər — qapı ağacından!)

TOXUMLAR (item, u16): 100 + blokID
101 = torpaq toxumu   (30s → 1 torpaq, rarity 1)
103 = daş toxumu      (60s → 3 daş, rarity 3)
104 = obsidian toxumu (120s → 4 obsidian, rarity 5)
105 = lava toxumu     (90s → 5 lava, rarity 4)
106 = qapı toxumu     (45s → 8 qapı bloku, rarity 12)
107 = mağara toxumu   (30s → 7 mağara divarı, rarity 1)

10 = GEM (valyuta, max_stack 9999)
```
Calaq reseptləri (RAM hash map, O(1)): **101+107 → 106** (milestone),
101+103 → 104. StarterKit v3: 20 torpaq, 10 daş, 2 lava, 10 mağara divarı,
5 torpaq toxumu, 5 mağara toxumu.

Item datasının KANONİK mənbəyi `config/items.json`-dur (ITEMS_FILE env);
server startup-da RAM-a yükləyir — yeni əşya üçün recompile lazım deyil.
`GET /items.json` eyni məzmunu klientə verir.

## Qaydalar (server tərəfində məcburi)
- Punch/Place reach: oyunçu tile-ından Çebışev məsafəsi ≤ 2 (5×5 kvadrat).
- Punch cooldown 200ms, Place cooldown 200ms.
- Blok zədəsi 5 saniyə toxunulmazsa sıfırlanır (hamıya TILE_DAMAGE 0).
- Drop fizikası: cazibə + 40px maqnit + 22px pickup, 1 saat sonra despawn.
- Dünya: 100×60 tile, 3 layer, bedrock çərçivə (alt sətir + yan sütunlar).
- Kilid sahələri (Part 4): Small 5×5, Big 11×11, Huge 21×21 (mərkəz = kilid
  xanası), World Lock bütün dünya. **WL qoyulanda kiçik kilidlər pasivləşir.**
- Hər punch/place O(1) zəncirlə yoxlanır (`lockGrid` hash → owner/access);
  rədd → TILE_DENY + NOTIFY(8), yalnız sahib öz kilidini qıra bilər.
- Ticarət (Part 4): verify-then-transfer — hər iki son təsdiq alındığı
  millisaniyədə TƏK atomik tranzaksiya; disconnect → rollback (item
  itkisi/kopyalanma struktural olaraq mümkün deyil).
- Qapı (Part 4): şifrəni yalnız sahib şifrəsiz keçir; Door_ID ilə hədəf
  dünyada cütləşən qapı yanında spawn olunur; keçid köhnə otağı sync
  saxlayır (World Router).
- Chat (Part 4): cooldown 300ms; /bc qiyməti `broadcast_cost` (gems).
- Anti-bot (Part 5): ≥20 dalbadal eyni-ms punch intervalı və ya 30 dəqiqə
  eyni xanada fəaliyyət → CAPTCHA + dondurma; 60s cavabsız → kick.
  Heyət (Moderator+) analizə düşmür.
- IP qoruması (Part 5): eyni IP-dən maks `IP_MAX_SESSIONS` (3) paralel hesab;
  INPUT/PING xaric ACTION paketləri `IP_ACTION_PPS` (30/san) aşsa IP
  `IP_BAN_DURATION` (1 saat) müddətinə bloklanır və bütün sessiyaları atılır.
- RBAC (Part 5): /ban /unban /mute /unmute /kick /tp Moderator+;
  /invisible Moderator+ (adi oyunçular görmür, heyət görür);
  /spawnitem /reload /maintenance Admin+; /setrole Developer.
- Audit (Part 5): trade/drop/pickup/store-buy/spawnitem/ban/mute/unmute/
  tp/world_switch/invisible/setrole/wealth_alert — hamısı IP+HWID ilə
  ring-buffer-a yazılır (`GET /admin/audit`, son 256 qeyd).
- Texniki fasilə (Part 5): `POST /admin/maintenance?on=1` — save + yumşaq
  kick, yalnız Moderator+ daxil olur (LOGIN_FAIL kod 11).

## Nümunə ölçülər
| Paket | Bayt |
|---|---|
| INPUT | 10 |
| PING/PONG | 6 / 9 |
| SNAPSHOT (0 entity) | 19 |
| SNAPSHOT (5 entity) | 54 (entity başına +1: extra baytı) |
| LOGIN_OK | ~300 (token daxil) |
| WORLD_DATA (100×60, 3 layer) | ~400-900 (məzamə görə) |
| PLANT_UPDATE | 14 |
| NOTIFY | 2 |
| INVENTORY (6 slot) | 3 + 6×4 = 27 |
| CHAT (10 simvol) | 16 |
| TRADE_REQ / TRADE_ACCEPT | 9 / 6 |
| TRADE_STATE (hər tərəf 1 item) | ~22 |
| LOCK_INFO (2 icazə) | ~26 |
| TILE_DENY | 6 |
| STORE_BUY / COMPRESS | 9 / 10 |
| CLIENT_HASH | 72 (u32 + 64 hex) |
| CAPTCHA_ANSWER | 8 |
| CAPTCHA | ~12 |
