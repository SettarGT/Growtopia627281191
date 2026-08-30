# PROTOKOL SPESİFİKASİYASI (v1)

Binar, bayt-səviyyəsində, **little-endian**. Hər paket ≤ 1400 bayt (bir UDP
datagramı). Stringlər: `[u8 uzunluq][baytlar UTF-8]`. İd-lər 1 bayt.

Brauzer klienti WebSocket (binary frame) ilə, native klientlər saf UDP ilə
eynİ paketləri göndərir. UDP-də identifikasiya üçün hər oyun paketində
`sessionId` daşınır (server yoxlayır — spoof qoruması).

## C2S (klient → server)

### 0x01 LOGIN — ilk paket (authentifikasiya)
```
[u16 protokolVersiyası=1][u8 mod][str username][str secret][str hwid]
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
[u32 sessionId][u32 seq][u16 tileX][u16 tileY]
```

### 0x05 LOGOUT — səliqəli çıxış
```
[u32 sessionId]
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
  [u32 entityId][i16 x][i16 y][u8 state]
}
state bitləri: 1=sağa baxır, 2=yerdə, 4=hərəkətdə
```
`ack*` alanları YALNIZ qəbul edən oyunçuya aiddir (rubberband lövbəri).
Entity siyahısı AOI (48 tayl radius, maks 60) ilə filtrlənib.

### 0x84 PONG
```
[u32 clientTime][u32 serverTimeMs]
```

### 0x85 BLOCK_UPDATE — blok dəyişdi (qırılma təsdiqi VƏYA rollback)
```
[u16 tileX][u16 tileY][u8 blockId]
blockId=0 → blok qırıldı (server təsdiqi)
blockId≠0 → klientin proqnozu RƏDD edildi, blok bu id ilə yerinə qayıdır
```

### 0x86 KICK
```
[u8 kod][str səbəb]
```

### 0x87 WORLD_DATA — qoşulanda tam dünya (zlib blob)
```
[str worldName][u16 w][u16 h][zlib: [u16 w][u16 h][w*h tiles]]
```
Blob-un bazada saxlanan formada olması ilə EYNİdir (Binary Blobbing).

## Blok ID-ləri (Part 1)
```
0 = hava, 1 = torpaq (3 zərbə ilə qırılır, zədə 4s sonra bərpa olunur),
2 = bedrock (qırılmaz)
```

## Nümunə ölçülər
| Paket | Bayt |
|---|---|
| INPUT | 10 |
| PING/PONG | 6 / 9 |
| SNAPSHOT (0 entity) | 19 |
| SNAPSHOT (5 entity) | 49 |
| LOGIN_OK | ~300 (token daxil) |
| WORLD_DATA (100×54) | ~70 |
