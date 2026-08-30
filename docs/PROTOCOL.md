# PROTOKOL SPESİFİKASİYASI (v2)

Binar, bayt-səviyyəsində, **little-endian**. Hər paket ≤ 1400 bayt (bir UDP
datagramı). Stringlər: `[u8 uzunluq][baytlar UTF-8]`. İd-lər 1 bayt.

Brauzer klienti WebSocket (binary frame) ilə, native klientlər saf UDP ilə
eyni paketləri göndərir. UDP-də identifikasiya üçün hər oyun paketində
`sessionId` daşınır (server yoxlayır — spoof qoruması).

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

### 0x06 PLACE — inventardan blok qoyma niyyəti
```
[u32 sessionId][u32 seq][u16 tileX][u16 tileY][u8 layer][u8 itemID]
```
Server təkrar yoxlayır: inventarda item varmı, layer düzgündür, xana boşdur,
oyunçu içində deyil, reach (5×5) — hər biri pozulsa BLOCK_UPDATE ilə rollback.

### 0x07 DROP_ITEM — inventardan item atma (Q düyməsi)
```
[u32 sessionId][u32 seq][u8 itemID][u8 count]
```

## S2C (server → klient)

### 0x81 LOGIN_OK
```
[u32 sessionId][u32 playerId][str jwtToken][i16 spawnX][i16 spawnY]
[str worldName][u16 worldW][u16 worldH][u16 simRateHz][u16 snapshotEvery]
```

### 0x82 LOGIN_FAIL
```
[u8 kod][str mesaj]
kod: 1=versiya, 2=auth, 3=ad götürülmüş, 4=CİHAZ BANLI, 5=server dolu,
     6=protokol, 7=yanlış ad, 8=çox cəhd, 9=rate limit
```

### 0x83 SNAPSHOT — avtoritet dünya vəziyyəti (30Hz)
```
[u32 serverTick][u32 lastInputSeq][i16 ackX][i16 ackY][i16 ackVX][i16 ackVY]
[u16 entitySayı] x N {
  [u32 entityId][i16 x][i16 y][u8 state][u8 extra]
}
state bitləri: 1=sağa baxır, 2=yerdə, 4=hərəkətdə, 128(0x80)=DROP entity-si
extra: drop üçün itemID, oyunçu üçün 0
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
[str worldName][u16 w][u16 h][zlib: blob v2]
blob v2: [u16 w][u16 h][u8 layerSayı=3][fg w*h][bg w*h][overlay w*h]
```
Blob-un bazada saxlanan formada olması ilə EYNİdir (Binary Blobbing).
Köhnə v1 blob-lar (`[u16 w][u16 h][w*h tiles]`, uzunluq fərqi ilə tanınır)
server tərəfindən avtomatik v2-yə miqrasiya olunur.

### 0x88 TILE_DAMAGE — çat vəziyyəti (broadcast)
```
[u16 tileX][u16 tileY][u8 layer][u8 zədəFaizi]
zədəFaizi: 0-100 (0 = zədə sıfırlandı — 5 saniyə toxunulmayan blok bərpa olunur)
```

### 0x89 DROP_SPAWN — yerə item düşdü
```
[u32 dropID][u8 itemID][u8 count][i16 x][i16 y]
```

### 0x8A DROP_REMOVE — item yığıldı / yoxa çıxdı
```
[u32 dropID]
```
> Yığılmanı yalnız BİR oyunçu qazanır (server qərarı, anti-dupe).

### 0x8B INVENTORY — inventarın tam vəziyyəti
```
[u8 slotSayı] x N { [u8 itemID][u16 count] }
```

### 0x8C PLAYER_EFFECT — effekt (hazard zərəri və s.)
```
[u32 entityId][u8 effect][u8 dəyər]
effect: 1=hazard zərəri (lava), dəyər = zədə miqdarı
```

## Blok / item ID-ləri (Part 2)
```
0 = hava
1 = torpaq      (fg, solid, 1 zərbə, item düşür)
2 = bedrock     (fg, solid, qırılmaz)
3 = daş         (fg, solid, 3 zərbə, item düşür)
4 = obsidian    (fg, solid, 10 zərbə, item düşür)
5 = lava        (fg, NON-solid hazard: zərər + itələmə, qırıla bilər)
6 = əsas qapı   (overlay, qırılmaz — spawn nöqtəsi)
7 = torpaq divar(bg, qırıla bilər, item düşür — collision-a girMİR)
```
Yeni hesaba StarterKit: 20 torpaq, 10 daş, 2 lava, 10 divar.

## Qaydalar (server tərəfində məcburi)
- Punch/Place reach: oyunçu tile-ından Çebışev məsafəsi ≤ 2 (5×5 kvadrat).
- Punch cooldown 200ms, Place cooldown 200ms.
- Blok zədəsi 5 saniyə toxunulmazsa sıfırlanır (hamıya TILE_DAMAGE 0).
- Drop fizikası: cazibə + 40px maqnit + 22px pickup, 1 saat sonra despawn.
- Dünya: 100×60 tile, 3 layer, bedrock çərçivə (alt sətir + yan sütunlar).

## Nümunə ölçülər
| Paket | Bayt |
|---|---|
| INPUT | 10 |
| PING/PONG | 6 / 9 |
| SNAPSHOT (0 entity) | 19 |
| SNAPSHOT (5 entity) | 54 (entity başına +1: extra baytı) |
| LOGIN_OK | ~300 (token daxil) |
| WORLD_DATA (100×60, 3 layer) | ~400-900 (məzamə görə) |
