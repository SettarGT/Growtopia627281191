/* =============================================================================
   GT CORE — Part 3 web test client
   -----------------------------------------------------------------------------
   Bu klient yalnız "ekran və klaviatura"dır (TDD §1):
     - serverə yalnız HƏRƏKƏT NİYYƏTİ (input mask) göndərir,
     - heç vaxt "mən bu koordinatdayam" demir (belə paket protocolda yoxdur),
     - bütün göstərilən mövqelər server snapshotlarının nəticəsidir.
   Klient tərəfdə client-side prediction + server reconciliation işləyir.
   Part 2: 3 layer dünya (bg/fg/overlay), blok qırma (hits + çatlar), item
   drop + maqnit + inventar, blok qoyma, lava hazard, qapı.
   Part 3: slotlu inventar (16), item DB (/items.json), toxum əkmə, calaq,
   4 mərhələli böyümə (klient hesablayır), harvest RNG (tam server tərəfli).
   ============================================================================= */
"use strict";

/* ------------------------------ protocol ---------------------------------- */
const PROTO_VER = 3;
const C2S = { LOGIN: 0x01, INPUT: 0x02, PING: 0x03, PUNCH: 0x04, LOGOUT: 0x05, PLACE: 0x06, DROP_ITEM: 0x07 };
const S2C = {
  LOGIN_OK: 0x81, LOGIN_FAIL: 0x82, SNAPSHOT: 0x83, PONG: 0x84, BLOCK: 0x85, KICK: 0x86, WORLD: 0x87,
  TILE_DMG: 0x88, DROP_SPAWN: 0x89, DROP_REMOVE: 0x8A, INVENTORY: 0x8B, EFFECT: 0x8C,
  PLANT: 0x8D, NOTIFY: 0x8E,
};
const NOTIFY = {
  INV_FULL: 1, NO_MIX: 2, GROWING: 3, NO_GROUND: 4, PLANTED: 5, SPLICED: 6, HARVESTED: 7,
};
const PLANT_FLAG = { SPLICE: 1, HARVEST: 2 };
const INPUT = { LEFT: 1, RIGHT: 2, JUMP: 4, DOWN: 8 };
const LAYER = { FG: 0, BG: 1, OVERLAY: 2 };

class W {
  constructor(id) { this.b = [id]; }
  u8(v) { this.b.push(v & 255); return this; }
  u16(v) { this.b.push(v & 255, (v >> 8) & 255); return this; }
  i16(v) { return this.u16(v < 0 ? v + 65536 : v); }
  u32(v) { this.b.push(v & 255, (v >>> 8) & 255, (v >>> 16) & 255, (v >>> 24) & 255); return this; }
  str(s) {
    const e = new TextEncoder().encode(s);
    this.u8(e.length); this.b.push(...e); return this;
  }
  pkt() { return new Uint8Array(this.b); }
}

class R {
  constructor(buf) { this.v = new DataView(buf.buffer, buf.byteOffset, buf.byteLength); this.o = 0; }
  u8() { return this.v.getUint8(this.o++); }
  u16() { const x = this.v.getUint16(this.o, true); this.o += 2; return x; }
  i16() { const x = this.u16(); return x >= 32768 ? x - 65536 : x; }
  u32() { const x = this.v.getUint32(this.o, true); this.o += 4; return x; }
  str(max) {
    const n = this.u8(); if (n > max) throw new Error("bad str");
    const s = new TextDecoder().decode(new Uint8Array(this.v.buffer, this.v.byteOffset + this.o, n));
    this.o += n; return s;
  }
  rest() { return new Uint8Array(this.v.buffer, this.v.byteOffset + this.o, this.v.byteLength - this.o); }
}

/* ------------------------------ blocks (yalnız render üçün) ---------------- */
const BLOCKS = {
  0: { name: "hava" },
  1: { name: "torpaq", solid: true, hits: 1, fill: "#c99b62", edge: "#a97e4b", drop: true },
  2: { name: "bedrock", solid: true, hits: 0, fill: "#4a4a4e", edge: "#333336" },
  3: { name: "daş", solid: true, hits: 3, fill: "#9aa0a6", edge: "#6f7579", drop: true },
  4: { name: "obsidian", solid: true, hits: 10, fill: "#3b2a5a", edge: "#241a3a", drop: true },
  5: { name: "lava", solid: false, hits: 1, hazard: true, fill: "#ff5a1f", edge: "#c23c0c", drop: true },
  6: { name: "qapı", hits: 0, fill: "#8a5a2b", edge: "#5e3c1a" },         // overlay
  7: { name: "divar", hits: 1, fill: "#8a6f4d", edge: "#6b5538", drop: true }, // bg
};
const blockDef = (id) => BLOCKS[id] || { name: "?", fill: "#ff00ff", edge: "#aa00aa" };

/* ------------------------------ item db (Part 3) ---------------------------
   Server /items.json endpointindən yüklənir: yeni əşya üçün recompile lazım
   deyil (TDD §1). Yüklənməyincə blok cədvəli fallback olur. */
const S_ITEMS = { items: new Map(), maxSlots: 16, ready: false };
function itemDef(id) {
  const d = S_ITEMS.items.get(id);
  if (d) return d;
  return blockDef(id);
}
async function loadItemDB() {
  try {
    const r = await fetch("/items.json");
    const j = await r.json();
    S_ITEMS.maxSlots = j.max_slots || 16;
    for (const it of j.items || []) S_ITEMS.items.set(it.id, it);
    S_ITEMS.ready = true;
  } catch (e) { console.warn("items.json yüklənmədi, blok fallback:", e); }
}

/* ------------------------------ physics (server ilə eyni) ------------------ */
const TILE = 32.0, PW = 20.0, PH = 28.0;
const WALK = 3.0 * TILE;         // server limiti: 3 blok/san
const ACCEL = 640.0, FRICTION = 720.0, GRAV = 1800.0, JUMP_V = -540.0, MAX_FALL = 900.0;

function stepPlayer(p, mask, world, dt, walkSpeed) {
  const halfW = PW / 2, halfH = PH / 2;
  const solid = (x, y) => world.solidAtPx(x, y);
  let dir = 0;
  if (mask & INPUT.LEFT) dir -= 1;
  if (mask & INPUT.RIGHT) dir += 1;
  if (dir > 0) p.face = true; else if (dir < 0) p.face = false;

  const spd = walkSpeed || WALK;
  if (dir !== 0) {
    const target = dir * spd;
    if (p.vx < target) { p.vx = Math.min(p.vx + ACCEL * dt, target); }
    else if (p.vx > target) { p.vx = Math.max(p.vx - ACCEL * dt, target); }
  } else {
    if (p.vx > 0) p.vx = Math.max(0, p.vx - FRICTION * dt);
    else if (p.vx < 0) p.vx = Math.min(0, p.vx + FRICTION * dt);
  }
  if ((mask & INPUT.JUMP) && p.ground) { p.vy = JUMP_V; p.ground = false; }
  p.vy = Math.min(p.vy + GRAV * dt, MAX_FALL);

  // X
  const dx = p.vx * dt;
  p.x += dx;
  if (rectSolid(solid, p.x, p.y, halfW, halfH)) {
    if (dx > 0) p.x = Math.floor((p.x + halfW) / TILE) * TILE - halfW - 0.01;
    else if (dx < 0) p.x = (Math.floor((p.x - halfW) / TILE) + 1) * TILE + halfW + 0.01;
    if (rectSolid(solid, p.x, p.y, halfW, halfH)) p.x -= dx;
    p.vx = 0;
  }
  const maxX = world.w * TILE - halfW - 0.01, minX = halfW + 0.01;
  if (p.x < minX) { p.x = minX; p.vx = 0; }
  if (p.x > maxX) { p.x = maxX; p.vx = 0; }

  // Y
  const dy = p.vy * dt;
  p.y += dy;
  p.ground = false;
  if (rectSolid(solid, p.x, p.y, halfW, halfH)) {
    if (dy > 0) { p.y = Math.floor((p.y + halfH) / TILE) * TILE - halfH - 0.01; p.ground = true; }
    else if (dy < 0) { p.y = (Math.floor((p.y - halfH) / TILE) + 1) * TILE + halfH + 0.01; }
    if (rectSolid(solid, p.x, p.y, halfW, halfH)) p.y -= dy;
    p.vy = 0;
  }
  const minY = halfH + 0.01;
  if (p.y < minY) { p.y = minY; p.vy = 0; }
}
function rectSolid(solid, x, y, hw, hh) {
  const tx0 = Math.floor((x - hw) / TILE), tx1 = Math.floor((x + hw) / TILE);
  const ty0 = Math.floor((y - hh) / TILE), ty1 = Math.floor((y + hh) / TILE);
  for (let ty = ty0; ty <= ty1; ty++) for (let tx = tx0; tx <= tx1; tx++) if (solid(tx, ty)) return true;
  return false;
}

/* ------------------------------ world (3 layer) ---------------------------- */
class GameWorld {
  constructor(w, h, layers) { this.w = w; this.h = h; this.layers = layers; }
  tile(layer, tx, ty) {
    if (tx < 0 || ty < 0 || tx >= this.w || ty >= this.h) return 0;
    return this.layers[layer][ty * this.w + tx];
  }
  setTile(layer, tx, ty, id) {
    if (tx >= 0 && ty >= 0 && tx < this.w && ty < this.h) this.layers[layer][ty * this.w + tx] = id;
  }
  // Yalnız FG layer collision-a girir (server qaydası ilə eyni).
  solidAt(tx, ty) {
    if (tx < 0 || tx >= this.w) return true;
    if (ty >= this.h) return true;
    if (ty < 0) return false;
    const def = blockDef(this.layers[LAYER.FG][ty * this.w + tx]);
    return !!def.solid;
  }
  solidAtPx(px, py) { return this.solidAt(Math.floor(px / TILE), Math.floor(py / TILE)); }
}

async function inflateWorld(u8) {
  if (!("DecompressionStream" in window)) throw new Error("brauzer DecompressionStream dəstəkləmir");
  const ds = new DecompressionStream("deflate");
  const stream = new Blob([u8]).stream().pipeThrough(ds);
  const buf = new Uint8Array(await new Response(stream).arrayBuffer());
  const w = buf[0] | (buf[1] << 8), h = buf[2] | (buf[3] << 8);
  const area = w * h;
  // v3: [w][h][3][fg][bg][overlay][u16 n]{[u16 tx][u16 ty][u16 item][u32 planted][u32 harvest]}
  if (buf[4] === 3 && buf.length >= 5 + 3 * area) {
    const layers = [
      buf.slice(5, 5 + area),
      buf.slice(5 + area, 5 + 2 * area),
      buf.slice(5 + 2 * area, 5 + 3 * area),
    ];
    const world = new GameWorld(w, h, layers);
    const plants = [];
    let o = 5 + 3 * area;
    if (buf.length >= o + 2) {
      const n = buf[o] | (buf[o + 1] << 8); o += 2;
      const dv = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
      for (let i = 0; i < n && o + 14 <= buf.length; i++, o += 14) {
        plants.push({
          tx: dv.getUint16(o, true), ty: dv.getUint16(o + 2, true),
          item: dv.getUint16(o + 4, true),
          plantedAt: dv.getUint32(o + 6, true), harvestAt: dv.getUint32(o + 10, true),
        });
      }
    }
    return { world, plants };
  }
  // v1 (Part 1): [w][h][fg] — miqrasiya: köhnə tile-lar FG olur
  if (buf.length === 4 + area) {
    return { world: new GameWorld(w, h, [buf.slice(4), new Uint8Array(area), new Uint8Array(area)]), plants: [] };
  }
  throw new Error("dünya blob formatı tanınmadı (" + buf.length + " bayt, " + w + "x" + h + ")");
}

/* ------------------------------ app state --------------------------------- */
const S = {
  ws: null, connected: false, sessionID: 0, token: null, username: "",
  hwid: getHWID(),
  world: null, simRate: 30, simDT: 1 / 30, snapshotEvery: 1,

  // local predicted player
  me: { x: 0, y: 0, vx: 0, vy: 0, ground: false, face: true },
  renderMe: { x: 0, y: 0 },
  pending: [],          // {seq, mask}
  seq: 0,
  corrections: 0,

  // remotes
  remotes: new Map(),   // id -> {buf: [{t,x,y,state}], name}

  // drops (id -> {x,y,item,count,lastSeen})
  drops: new Map(),

  // bitkilər (Part 3): "tx,ty" -> {item, plantedAt, harvestAt} (server saniyəsi)
  plants: new Map(),
  clockOff: 0,            // serverNow = Date.now()/1000 - clockOff
  invSlots: [],           // slotlu inventar [{item,count}]
  maxSlots: 16,
  fx: [],                 // vizual effektlər {x,y,t,kind}

  // inventar (itemID -> count) + hotbar
  inv: new Map(),
  hotbar: [],           // itemID sırası
  hotSel: 0,

  // block damage (client mirror: key "l,x,y" -> {hits, t, pct})
  dmg: new Map(),
  pendingBreak: new Map(), // key -> {t, prevId, layer}

  // hazard flash
  hurtFlash: 0,

  // hud
  ping: -1, tick: 0, online: 0,
  bytesOut: 0, bytesIn: 0, pkOut: 0, pkIn: 0,
  trafficWin: [],
  hacks: { speed: false, punch: false },
  keys: {},
  running: false,
};

function getHWID() {
  let h = localStorage.getItem("gt_hwid");
  if (!h) {
    const rnd = [...crypto.getRandomValues(new Uint8Array(12))].map(b => b.toString(16).padStart(2, "0")).join("");
    h = "web-" + rnd;
    localStorage.setItem("gt_hwid", h);
  }
  return h;
}

/* ------------------------------ dom --------------------------------------- */
const $ = (id) => document.getElementById(id);
const canvas = $("game"), ctx = canvas.getContext("2d");
let loginBusy = false;

/* ------------------------------ networking -------------------------------- */
function wsURL() {
  const p = location.protocol === "https:" ? "wss://" : "ws://";
  return p + location.host + "/ws";
}

function connect(onOpen) {
  const ws = new WebSocket(wsURL());
  ws.binaryType = "arraybuffer";
  S.ws = ws;
  ws.onopen = () => { S.connected = true; onOpen && onOpen(); };
  ws.onclose = () => { S.connected = false; netBanner(" bağlantı kəsildi, yenidən qoşulur…", true); setTimeout(() => reconnectToken(), 2000); };
  ws.onerror = () => {};
  ws.onmessage = (ev) => { S.bytesIn += ev.data.byteLength; S.pkIn++; handlePacket(new Uint8Array(ev.data)); };
}

function send(u8) {
  if (S.ws && S.ws.readyState === 1) { S.ws.send(u8); S.bytesOut += u8.byteLength; S.pkOut++; }
}

function netBanner(text, err) {
  const b = $("netBanner");
  b.classList.remove("hidden");
  b.textContent = text;
  b.classList.toggle("err", !!err);
}

/* ------------------------------ login ------------------------------------- */
async function tryLogin(mode) {
  if (loginBusy || !S.connected) return;
  const username = $("username").value.trim();
  const password = $("password").value;
  if ((mode === 0 || mode === 1) && (!username || !password)) { loginStatus("ad və şifrəni doldurun"); return; }
  if (mode === 1 && password.length < 6) { loginStatus("şifrə ən azı 6 simvol olmalıdır"); return; }
  loginBusy = true;
  $("loginBtn").disabled = $("registerBtn").disabled = true;
  loginStatus(mode === 1 ? "qeydiyyat…" : "daxil olunur…");

  let secret = password;
  if (mode === 2) {
    secret = localStorage.getItem("gt_token") || "";
    if (!secret) { finishLoginFail("token yoxdur"); return; }
  }
  send(new W(C2S.LOGIN).u16(PROTO_VER).u8(mode).str(username || S.username).str(secret).str(S.hwid).pkt());
}

function loginStatus(msg, isErr) {
  const el = $("loginStatus");
  el.textContent = msg || "";
  el.style.color = isErr === false ? "var(--ok)" : "var(--warn)";
}

function finishLoginFail(msg) {
  loginBusy = false;
  $("loginBtn").disabled = $("registerBtn").disabled = false;
  loginStatus(msg);
}

function reconnectToken() {
  if (S.running && localStorage.getItem("gt_token")) {
    connect(() => tryLogin(2));
  }
}

/* ------------------------------ packets ----------------------------------- */
async function handlePacket(u8) {
  if (u8.byteLength < 1) return;
  switch (u8[0]) {
    case S2C.LOGIN_OK: {
      const r = new R(u8); r.u8();
      S.sessionID = r.u32(); r.u32(); // player id (== session)
      S.token = r.str(512);
      S.username = $("username").value.trim() || localStorage.getItem("gt_username") || "";
      const spawnX = r.i16(), spawnY = r.i16();
      const worldName = r.str(32);
      S.simRate = r.u16() || 30;
      S.snapshotEvery = r.u16() || 1;
      S.simDT = 1 / S.simRate;

      S.me = { x: spawnX, y: spawnY, vx: 0, vy: 0, ground: false, face: true };
      S.renderMe = { x: spawnX, y: spawnY };
      S.pending = []; S.seq = 0; S.corrections = 0; S.remotes.clear();
      S.dmg.clear(); S.pendingBreak.clear(); S.drops.clear();
      S.inv = new Map(); S.hotbar = []; S.hotSel = 0;
      S.plants.clear(); S.invSlots = []; S.fx = [];

      localStorage.setItem("gt_token", S.token);
      localStorage.setItem("gt_username", S.username);
      if (!$("loginOverlay").classList.contains("hidden")) {
        loginStatus("qoşuldu: " + worldName, false);
        setTimeout(() => { $("loginOverlay").classList.add("hidden"); $("hud").classList.remove("hidden"); }, 400);
      }
      break;
    }
    case S2C.LOGIN_FAIL: {
      const r = new R(u8); r.u8();
      const code = r.u8(); const msg = r.str(128);
      const banned = code === 4;
      if (banned) localStorage.removeItem("gt_token");
      finishLoginFail(msg || ("xəta kodu " + code));
      break;
    }
    case S2C.WORLD: {
      const r = new R(u8); r.u8();
      const name = r.str(32); const w = r.u16(), h = r.u16();
      try {
        const res = await inflateWorld(r.rest());
        S.world = res.world;
        S.plants.clear();
        for (const p of res.plants) S.plants.set(p.tx + "," + p.ty, p);
        if (!S.running) { S.running = true; requestAnimationFrame(loop); }
      } catch (e) { netBanner("dünya açıla bilmədi: " + e.message, true); }
      break;
    }
    case S2C.SNAPSHOT: handleSnapshot(u8); break;
    case S2C.PONG: {
      const r = new R(u8); r.u8();
      const ct = r.u32();
      S.ping = Math.max(0, Math.round(performance.now() - ct));
      break;
    }
    case S2C.BLOCK: {
      const r = new R(u8); r.u8();
      const tx = r.u16(), ty = r.u16(), layer = r.u8(), id = r.u8();
      applyBlockUpdate(layer, tx, ty, id);
      break;
    }
    case S2C.TILE_DMG: {
      const r = new R(u8); r.u8();
      const tx = r.u16(), ty = r.u16(), layer = r.u8(), pct = r.u8();
      const key = layer + "," + tx + "," + ty;
      if (pct === 0) S.dmg.delete(key);
      else S.dmg.set(key, { hits: Math.round(pct / 100 * (blockDef(S.world ? S.world.tile(layer, tx, ty) : 0).hits || 3)), pct, t: performance.now() });
      break;
    }
    case S2C.DROP_SPAWN: {
      const r = new R(u8); r.u8();
      const id = r.u32(), item = r.u16(), count = r.u8(), x = r.i16(), y = r.i16();
      S.drops.set(id, { x, y, item, count, lastSeen: performance.now() });
      break;
    }
    case S2C.DROP_REMOVE: {
      const r = new R(u8); r.u8();
      S.drops.delete(r.u32());
      break;
    }
    case S2C.INVENTORY: {
      const r = new R(u8); r.u8();
      const slotCount = r.u8(), n = r.u8();
      S.maxSlots = slotCount || S_ITEMS.maxSlots;
      S.inv = new Map();
      S.invSlots = [];
      for (let i = 0; i < n; i++) {
        const item = r.u16(), count = r.u16();
        S.invSlots.push({ item, count });
        S.inv.set(item, (S.inv.get(item) || 0) + count);
      }
      while (S.invSlots.length < S.maxSlots) S.invSlots.push(null);
      rebuildHotbar();
      renderInvPanel();
      break;
    }
    case S2C.PLANT: {
      const r = new R(u8); r.u8();
      const tx = r.u16(), ty = r.u16(), item = r.u16();
      const nowSec = r.u32(), harvestSec = r.u32(), flags = r.u8();
      // saat fərqi (server autoritet vaxtı ilə sync)
      S.clockOff = Date.now() / 1000 - nowSec;
      const key = tx + "," + ty;
      if (item === 0) {
        S.plants.delete(key);
        if (flags & PLANT_FLAG.HARVEST) spawnFx(tx * TILE + 16, ty * TILE + 16, "harvest");
      } else {
        const prev = S.plants.get(key);
        if (prev && prev.item === item) {
          // eyni bitki (join sync): blob-dakı plantedAt saxlanılır
          prev.harvestAt = harvestSec;
        } else {
          S.plants.set(key, { tx, ty, item, plantedAt: nowSec, harvestAt: harvestSec });
          if (flags & PLANT_FLAG.SPLICE) spawnFx(tx * TILE + 16, ty * TILE + 16, "splice");
        }
      }
      break;
    }
    case S2C.NOTIFY: {
      const r = new R(u8); r.u8();
      const code = r.u8();
      showNotify(code);
      break;
    }
    case S2C.EFFECT: {
      const r = new R(u8); r.u8();
      const ent = r.u32(), effect = r.u8(), value = r.u8();
      if (effect === 1 && ent === S.sessionID) S.hurtFlash = performance.now();
      break;
    }
    case S2C.KICK: {
      const r = new R(u8); r.u8();
      const code = r.u8(), msg = r.str(128);
      S.running = false;
      localStorage.removeItem("gt_token");
      $("loginOverlay").classList.remove("hidden");
      $("hud").classList.add("hidden");
      loginStatus((code === 9 ? "RATE LIMIT: " : "") + msg);
      if (S.ws) S.ws.close();
      break;
    }
  }
}

function handleSnapshot(u8) {
  const r = new R(u8); r.u8();
  S.tick = r.u32();
  const lastSeq = r.u32();
  const ax = r.i16(), ay = r.i16(), avx = r.i16(), avy = r.i16();
  const n = r.u16();
  if (!S.world) return;

  // --- reconciliation: server autoriteti ---
  const unacked = S.pending.filter(p => p.seq > lastSeq);
  S.pending = unacked;
  S.me.x = ax; S.me.y = ay; S.me.vx = avx; S.me.vy = avy; S.me.ground = false;
  for (const p of unacked) stepPlayer(S.me, p.mask, S.world, S.simDT, S.hacks.speed ? 10 * TILE : WALK);

  const dx = S.me.x - S.renderMe.x, dy = S.me.y - S.renderMe.y;
  const dist = Math.sqrt(dx * dx + dy * dy);
  if (dist > 56) {
    S.corrections++;
    S.renderMe.x = S.me.x; S.renderMe.y = S.me.y;  // rubberband: ani geri çəkilmə
  }
  // kiçik fərqlər interpolyasiya ilə udulur (aşağıda renderdə)

  // --- entities: oyunçular + drop-lar (state bit7 = drop) ---
  const now = performance.now();
  for (let i = 0; i < n; i++) {
    const id = r.u32(), x = r.i16(), y = r.i16(), state = r.u8(), extra = r.u8();
    if (state & 0x80) {
      // v3 drop entity: item DropSpawn-dan gəlir, snapshot yalnız mövqe daşıyır
      const prev = S.drops.get(id);
      if (prev) { prev.x = x; prev.y = y; prev.lastSeen = now; }
      else S.drops.set(id, { x, y, item: 0, count: 1, lastSeen: now });
    } else {
      let ent = S.remotes.get(id);
      if (!ent) { ent = { buf: [] }; S.remotes.set(id, ent); }
      ent.buf.push({ t: now, x, y, state });
      if (ent.buf.length > 20) ent.buf.shift();
    }
  }
  // stale-ləri sil
  for (const [id, ent] of S.remotes) {
    if (ent.buf.length && now - ent.buf[ent.buf.length - 1].t > 3000) S.remotes.delete(id);
  }
  for (const [id, d] of S.drops) {
    if (now - d.lastSeen > 3000) S.drops.delete(id);
  }
}

/* ------------------------- notify / toast / fx ---------------------------- */
const NOTIFY_MSG = {
  [NOTIFY.INV_FULL]: ["Inventar doludur — item yerində qaldı!", "warn"],
  [NOTIFY.NO_MIX]: ["Bu toxumlar qarışmır!", "warn"],
  [NOTIFY.GROWING]: ["Burada artıq toxum böyüyür", "info"],
  [NOTIFY.NO_GROUND]: ["Buranın altında qatı torpaq yoxdur", "info"],
  [NOTIFY.PLANTED]: ["Toxum əkildi 🌱", "ok"],
  [NOTIFY.SPLICED]: ["Calaq uğurlu! Yeni toxum böyüyür ✨", "ok"],
  [NOTIFY.HARVESTED]: ["Ağac yığıldı! 🍎", "ok"],
};

function showNotify(code) {
  const m = NOTIFY_MSG[code];
  if (m) toast(m[0], m[1]);
}

function toast(msg, kind) {
  const box = $("toasts");
  if (!box) return;
  const el = document.createElement("div");
  el.className = "toast " + (kind || "info");
  el.textContent = msg;
  box.appendChild(el);
  setTimeout(() => { el.classList.add("out"); setTimeout(() => el.remove(), 350); }, 2400);
  while (box.children.length > 5) box.firstChild.remove();
}

function spawnFx(x, y, kind) {
  for (let i = 0; i < 14; i++) {
    const a = Math.random() * Math.PI * 2, sp = 40 + Math.random() * 90;
    S.fx.push({ x, y, vx: Math.cos(a) * sp, vy: Math.sin(a) * sp - 40, t: performance.now(), kind });
  }
}

function applyBlockUpdate(layer, tx, ty, id) {
  if (!S.world) return;
  const key = layer + "," + tx + "," + ty;
  const prev = S.world.tile(layer, tx, ty);
  S.world.setTile(layer, tx, ty, id);
  if (id === 0) {
    // server qırmağı təsdiqlədi
    S.pendingBreak.delete(key);
    S.dmg.delete(key);
  } else if (prev === 0 && S.pendingBreak.has(key)) {
    // server RƏDD etdi -> blok yerinə qayıdır (prediction rollback)
    S.pendingBreak.delete(key);
    S.dmg.delete(key);
    flashTile(layer, tx, ty);
    S.corrections++;
  } else {
    S.dmg.delete(key);
  }
}

/* ------------------------------ punch / place / drop ----------------------- */
const flashes = new Map(); // key -> time

function flashTile(layer, tx, ty) { flashes.set(layer + "," + tx + "," + ty, performance.now()); }

let lastPunchSent = 0;
let lastPlaceSent = 0;

// chebyshev reach: server qaydası — oyunçu tile-ı hədəfdən ≤2 tile uzaqda
function inReach(tx, ty) {
  const ptx = Math.floor(S.me.x / TILE), pty = Math.floor(S.me.y / TILE);
  return Math.abs(ptx - tx) <= 2 && Math.abs(pty - ty) <= 2;
}

function punchTile(tx, ty) {
  if (!S.world || !S.running) return;
  // --- bitki yolu (Part 3): xanada bitki varsa ona vur (böyümüşsə anında
  // yığılır, böyüməmişsə toxum geri düşür — qərar tam serverdədir)
  if (S.plants.has(tx + "," + ty)) {
    const nowMs = performance.now();
    if (nowMs - lastPunchSent < 210) return;
    if (!inReach(tx, ty) && !S.hacks.punch) return;
    lastPunchSent = nowMs;
    send(new W(C2S.PUNCH).u32(S.sessionID).u32(++S.seq).u16(tx).u16(ty).u8(LAYER.FG).pkt());
    return;
  }
  // layer seçimi: FG-də qırılabilən blok varsa ona vur, yoxsa BG divarına
  let layer = LAYER.FG;
  let id = S.world.tile(LAYER.FG, tx, ty);
  if (!blockDef(id).hits) {
    const bgId = S.world.tile(LAYER.BG, tx, ty);
    if (blockDef(bgId).hits) { layer = LAYER.BG; id = bgId; }
  }
  const def = blockDef(id);
  if (!def.hits) return; // qırılmaz (bedrock / qapı / hava)

  // dürüst klient server cooldown-u (200ms) lokla hörmə edir
  const nowMs = performance.now();
  if (nowMs - lastPunchSent < 210) return;
  lastPunchSent = nowMs;

  // reach: dürüst klient öz tərəfində yoxlayır; "hack" rejimi bunu keçir
  if (!inReach(tx, ty) && !S.hacks.punch) return;

  send(new W(C2S.PUNCH).u32(S.sessionID).u32(++S.seq).u16(tx).u16(ty).u8(layer).pkt());

  // client-side prediction: zərbəni dərhal göstər
  const key = layer + "," + tx + "," + ty;
  const now = performance.now();
  let d = S.dmg.get(key);
  if (!d || now - d.t > 4000) d = { hits: 0, t: 0, pct: 0 };
  d.hits++; d.t = now;
  d.pct = Math.min(100, Math.round(d.hits * 100 / def.hits));
  if (d.hits >= def.hits) {
    S.world.setTile(layer, tx, ty, 0);
    S.dmg.delete(key);
    S.pendingBreak.set(key, { t: now, prevId: id, layer });
  } else {
    S.dmg.set(key, d);
  }
}

function placeTile(tx, ty) {
  if (!S.world || !S.running) return;
  const item = S.hotbar[S.hotSel];
  if (!item) return;
  const def = itemDef(item);
  const isSeed = def.type === "seed";
  const layer = isSeed ? LAYER.FG : (def.layer === 1 ? LAYER.BG : LAYER.FG);

  // toxum: boş FG + altında qatı blok (klient tərəfi ön-yoxlama; son söz
  // serverdədir — rədd olsa Notify gəlir, toxum inventarda qalır)
  if (isSeed) {
    if (S.plants.has(tx + "," + ty)) {
      // calaq cəhdi: server qərar verəcək (mix / already growing)
    } else {
      if (S.world.tile(LAYER.FG, tx, ty) !== 0) return;
      if (!S.world.solidAt(tx, ty + 1)) { toast("Buranın altında qatı torpaq yoxdur", "warn"); return; }
    }
  } else {
    if (S.world.tile(layer, tx, ty) !== 0) return;     // dolu xana
    if (S.plants.has(tx + "," + ty)) return;           // bitki var
  }
  if (!inReach(tx, ty) && !S.hacks.punch) return;      // reach (5×5)

  const nowMs = performance.now();
  if (nowMs - lastPlaceSent < 210) return;
  lastPlaceSent = nowMs;

  send(new W(C2S.PLACE).u32(S.sessionID).u32(++S.seq).u16(tx).u16(ty).u8(layer).u16(item).pkt());
  if (!isSeed) {
    // yüngül prediction: bloku dərhal göstər; server rədd etsə geri qayıdacaq
    S.world.setTile(layer, tx, ty, item);
  }
  // toxum üçün prediction YOXDUR — PlantUpdate paketi gələndə görünəcək
}

function dropSelectedItem() {
  const item = S.hotbar[S.hotSel];
  if (!item) return;
  send(new W(C2S.DROP_ITEM).u32(S.sessionID).u32(++S.seq).u16(item).u8(1).pkt());
  // sayın azalmasını serverin Inventory paketi təsdiqləyir
}

function rebuildHotbar() {
  // inventarı sabit sırada hotbara çevir (item id artan)
  const prev = S.hotbar[S.hotSel];
  S.hotbar = [...S.inv.keys()].sort((a, b) => a - b).slice(0, 9);
  const idx = S.hotbar.indexOf(prev);
  S.hotSel = idx >= 0 ? idx : 0;
  renderHotbar();
}

/* ---------------- inventar pəncərəsi (Part 3 TDD §2) ---------------------- */
function renderInvPanel() {
  const el = $("invPanel");
  if (!el) return;
  let html = `<div class="inv-title">İNVENTAR <span class="inv-sub">${S.invSlots.filter(x => x).length}/${S.maxSlots} slot</span></div><div class="inv-grid">`;
  for (let i = 0; i < S.maxSlots; i++) {
    const slot = S.invSlots[i];
    if (!slot) { html += `<div class="inv-slot empty"></div>`; continue; }
    const def = itemDef(slot.item);
    const kind = def.type === "seed" ? "seed" : (def.type === "currency" ? "gem" : "block");
    html += `<div class="inv-slot${S.hotbar[S.hotSel] === slot.item ? " sel" : ""}" data-item="${slot.item}" title="${def.name} (rarity ${def.rarity || 1})">
      <span class="swatch ${kind}" style="background:${def.fill || "#888"};border-color:${def.edge || "#555"}"></span>
      <span class="cnt">${slot.count > 1 ? slot.count : ""}</span>
    </div>`;
  }
  html += `</div><div class="inv-note">klik: seç · Q: at · sağ klik: qoy/ək</div>`;
  el.innerHTML = html;
}

function selectHotbar(i) {
  if (i >= 0 && i < S.hotbar.length) { S.hotSel = i; renderHotbar(); }
}

function renderHotbar() {
  const el = $("hotbar");
  if (!el) return;
  let html = "";
  for (let i = 0; i < S.hotbar.length; i++) {
    const item = S.hotbar[i];
    const def = itemDef(item);
    const count = S.inv.get(item) || 0;
    const kind = def.type === "seed" ? "seed" : (def.type === "currency" ? "gem" : "block");
    html += `<div class="slot${i === S.hotSel ? " sel" : ""}" data-i="${i}" title="${def.name}">
      <span class="swatch ${kind}" style="background:${def.fill || "#888"};border-color:${def.edge || "#555"}"></span>
      <span class="cnt">${count > 1 ? count : ""}</span>
      <span class="num">${i + 1}</span>
    </div>`;
  }
  el.innerHTML = html || `<div class="slot empty">inventar boşdur — blok qır (siçan sol)</div>`;
}

function expirePredictions() {
  const now = performance.now();
  for (const [key, pb] of S.pendingBreak) {
    if (now - pb.t > 400) {
      // server təsdiqi gəlmədi -> blok geri gəlir (rollback)
      const [layer, tx, ty] = key.split(",").map(Number);
      S.world.setTile(layer, tx, ty, pb.prevId);
      S.pendingBreak.delete(key);
      S.corrections++;
    }
  }
  for (const [key, d] of S.dmg) {
    if (now - d.t > 6000) S.dmg.delete(key);   // server 5 saniyədə sıfırlayır
  }
}

/* ------------------------------ main loop --------------------------------- */
let lastFrame = performance.now(), acc = 0, pingTimer = 0, hudTimer = 0;

function loop(now) {
  if (!S.running) return;
  const dtReal = Math.min((now - lastFrame) / 1000, 0.25);
  lastFrame = now;

  // --- fixed-step simulation (serverlə eyni temp) ---
  acc += dtReal;
  let steps = 0;
  while (acc >= S.simDT && steps < 8) {
    const mask = readInput();
    S.seq++;
    S.pending.push({ seq: S.seq, mask });
    if (S.pending.length > 120) S.pending.shift();
    stepPlayer(S.me, mask, S.world, S.simDT, S.hacks.speed ? 10 * TILE : WALK);
    send(new W(C2S.INPUT).u32(S.sessionID).u32(S.seq).u8(mask).pkt());
    acc -= S.simDT; steps++;
  }
  expirePredictions();

  // --- ping + hud ---
  pingTimer += dtReal;
  if (pingTimer >= 1) {
    pingTimer = 0;
    send(new W(C2S.PING).u32(S.sessionID).u32(performance.now() & 0xffffffff).pkt());
  }
  hudTimer += dtReal;
  if (hudTimer >= 0.25) { hudTimer = 0; updateHUD(); }

  draw(now);
  requestAnimationFrame(loop);
}

function readInput() {
  let m = 0;
  if (S.keys["a"] || S.keys["arrowleft"]) m |= INPUT.LEFT;
  if (S.keys["d"] || S.keys["arrowright"]) m |= INPUT.RIGHT;
  if (S.keys["w"] || S.keys[" "] || S.keys["arrowup"]) m |= INPUT.JUMP;
  return m;
}

/* ------------------------------ rendering --------------------------------- */
function draw(now) {
  const dpr = window.devicePixelRatio || 1;
  const W = canvas.width = Math.floor(innerWidth * dpr);
  const H = canvas.height = Math.floor(innerHeight * dpr);
  canvas.style.width = innerWidth + "px";
  canvas.style.height = innerHeight + "px";

  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  // səma gradienti
  const sky = ctx.createLinearGradient(0, 0, 0, innerHeight);
  sky.addColorStop(0, "#8ec9f5");
  sky.addColorStop(1, "#d9edf9");
  ctx.fillStyle = sky;
  ctx.fillRect(0, 0, innerWidth, innerHeight);

  if (!S.world) return;

  // render pos: yumşaq izləmə (kiçik fərqləri udur)
  const k = 0.35;
  S.renderMe.x += (S.me.x - S.renderMe.x) * k;
  S.renderMe.y += (S.me.y - S.renderMe.y) * k;

  const camX = S.renderMe.x - innerWidth / 2;
  const camY = S.renderMe.y - innerHeight / 2;
  const worldPxW = S.world.w * TILE, worldPxH = S.world.h * TILE;
  const cx = Math.max(0, Math.min(camX, worldPxW - innerWidth));
  const cy = Math.max(-200, Math.min(camY, worldPxH - innerHeight));

  ctx.save();
  ctx.translate(-cx, -cy);

  const tx0 = Math.max(0, Math.floor(cx / TILE));
  const ty0 = Math.max(0, Math.floor(cy / TILE));
  const tx1 = Math.min(S.world.w - 1, Math.ceil((cx + innerWidth) / TILE));
  const ty1 = Math.min(S.world.h - 1, Math.ceil((cy + innerHeight) / TILE));

  // grid (çox zərif) — bloklardan əvvəl
  ctx.strokeStyle = "rgba(0,0,0,0.05)";
  ctx.lineWidth = 1;
  ctx.beginPath();
  for (let tx = tx0; tx <= tx1 + 1; tx++) { ctx.moveTo(tx * TILE, ty0 * TILE); ctx.lineTo(tx * TILE, (ty1 + 1) * TILE); }
  for (let ty = ty0; ty <= ty1 + 1; ty++) { ctx.moveTo(tx0 * TILE, ty * TILE); ctx.lineTo((tx1 + 1) * TILE, ty * TILE); }
  ctx.stroke();

  // 1) background divarları (tünd ton)
  for (let ty = ty0; ty <= ty1; ty++) {
    for (let tx = tx0; tx <= tx1; tx++) {
      const id = S.world.tile(LAYER.BG, tx, ty);
      if (id === 0) continue;
      const def = blockDef(id);
      ctx.fillStyle = shade(def.fill, -22);
      ctx.fillRect(tx * TILE, ty * TILE, TILE, TILE);
      ctx.strokeStyle = shade(def.edge, -18);
      ctx.strokeRect(tx * TILE + 0.5, ty * TILE + 0.5, TILE - 1, TILE - 1);
    }
  }

  // 2) foreground bloklar + lava + çatlar
  const lavaT = now / 280;
  for (let ty = ty0; ty <= ty1; ty++) {
    for (let tx = tx0; tx <= tx1; tx++) {
      const id = S.world.tile(LAYER.FG, tx, ty);
      if (id === 0) continue;
      const px = tx * TILE, py = ty * TILE;
      const def = blockDef(id);
      if (def.hazard) {
        // lava: nəfəs alan animasiya
        const pulse = 0.5 + 0.5 * Math.sin(lavaT + (tx + ty) * 0.9);
        ctx.fillStyle = mix("#e8480c", "#ffb020", pulse * 0.7);
        ctx.fillRect(px, py, TILE, TILE);
        ctx.fillStyle = "rgba(255,240,120," + (0.10 + 0.12 * pulse).toFixed(3) + ")";
        ctx.fillRect(px, py + TILE * (0.55 + 0.25 * pulse), TILE, TILE * 0.2);
        continue;
      }
      ctx.fillStyle = def.fill;
      ctx.fillRect(px, py, TILE, TILE);
      ctx.strokeStyle = def.edge;
      ctx.lineWidth = 1;
      ctx.strokeRect(px + 0.5, py + 0.5, TILE - 1, TILE - 1);
      // daş toxunuşu
      if (id === 3 || id === 4) {
        ctx.fillStyle = "rgba(0,0,0,0.10)";
        ctx.fillRect(px + 4, py + 6, 6, 4);
        ctx.fillRect(px + 18, py + 16, 8, 5);
        ctx.fillRect(px + 10, py + 22, 5, 4);
      }
      const d = S.dmg.get(LAYER.FG + "," + tx + "," + ty);
      if (d) drawCracks(px, py, d.pct);
    }
  }

  // 3) bg çatları
  for (const [key, d] of S.dmg) {
    if (key.charAt(0) !== "1") continue;
    const [, tx, ty] = key.split(",").map(Number);
    drawCracks(tx * TILE, ty * TILE, d.pct);
  }

  // 4) overlay: qapı
  for (let ty = ty0; ty <= ty1; ty++) {
    for (let tx = tx0; tx <= tx1; tx++) {
      const id = S.world.tile(LAYER.OVERLAY, tx, ty);
      if (id === 0) continue;
      if (id === 6) drawDoor(tx * TILE, ty * TILE, now);
    }
  }

  // 4.5) bitkilər (Part 3): 4 mərhələ — klient (now-planted)/(harvest-planted) hesablayır
  drawPlants(now);

  // 4.6) calaq/harvest effektləri
  drawFx(now);

  // 5) rollback flash (qırmızı)
  for (const [key, t] of flashes) {
    if (now - t > 350) { flashes.delete(key); continue; }
    const [, tx, ty] = key.split(",").map(Number);
    const a = 1 - (now - t) / 350;
    ctx.fillStyle = `rgba(220,40,40,${(a * 0.55).toFixed(3)})`;
    ctx.fillRect(tx * TILE, ty * TILE, TILE, TILE);
  }

  // 6) drop-lar: mini blok/toxum/gems + say
  for (const [, d] of S.drops) {
    const def = itemDef(d.item);
    const bob = Math.sin(now / 300 + d.x * 0.05) * 2;
    const sz = 16;
    if (def.type === "currency") {
      // gems: romb
      const cy2 = d.y - sz / 2 + bob + sz / 2;
      ctx.fillStyle = def.fill || "#7ef0c0";
      ctx.beginPath();
      ctx.moveTo(d.x, cy2 - sz / 2); ctx.lineTo(d.x + sz / 2, cy2);
      ctx.lineTo(d.x, cy2 + sz / 2); ctx.lineTo(d.x - sz / 2, cy2);
      ctx.closePath(); ctx.fill();
      ctx.strokeStyle = "rgba(0,0,0,0.8)"; ctx.lineWidth = 1.5; ctx.stroke();
    } else if (def.type === "seed") {
      // toxum: kiçik dairə
      ctx.fillStyle = def.fill || "#a97e4b";
      ctx.beginPath();
      ctx.ellipse(d.x, d.y + bob, sz / 2.6, sz / 3.4, 0, 0, Math.PI * 2);
      ctx.fill();
      ctx.strokeStyle = "rgba(0,0,0,0.8)"; ctx.lineWidth = 1.5; ctx.stroke();
    } else {
      ctx.fillStyle = def.fill || "#ff00ff";
      ctx.fillRect(d.x - sz / 2, d.y - sz / 2 + bob, sz, sz);
      ctx.strokeStyle = "rgba(0,0,0,0.8)";
      ctx.lineWidth = 1.5;
      ctx.strokeRect(d.x - sz / 2, d.y - sz / 2 + bob, sz, sz);
    }
    if (d.count > 1) {
      ctx.font = "700 10px ui-monospace, monospace";
      ctx.textAlign = "center";
      ctx.fillStyle = "#fff";
      ctx.strokeStyle = "rgba(0,0,0,0.9)";
      ctx.lineWidth = 2.5;
      ctx.strokeText(String(d.count), d.x, d.y + sz / 2 + bob + 8);
      ctx.fillText(String(d.count), d.x, d.y + sz / 2 + bob + 8);
    }
  }

  // 7) remote oyunçular (100ms interpolyasiya gecikməsi)
  const renderT = now - 100;
  for (const [id, ent] of S.remotes) {
    const pos = interpEntity(ent.buf, renderT);
    if (!pos) continue;
    drawCube(pos.x, pos.y, colorOf(id), pos.state, null);
  }

  // 8) mən
  const myState = 0 | ((S.me.face ? 1 : 0) | (S.me.ground ? 2 : 0) | (Math.abs(S.me.vx) > 1 ? 4 : 0));
  drawCube(S.renderMe.x, S.renderMe.y, "#0b62d6", myState, S.username || "mən");

  ctx.restore();

  // 9) hazard flash (qırmızı kənar işıq)
  if (S.hurtFlash && now - S.hurtFlash < 400) {
    const a = 1 - (now - S.hurtFlash) / 400;
    ctx.fillStyle = `rgba(220,30,30,${(a * 0.30).toFixed(3)})`;
    ctx.fillRect(0, 0, innerWidth, innerHeight);
    ctx.strokeStyle = `rgba(220,30,30,${(a * 0.9).toFixed(3)})`;
    ctx.lineWidth = 6;
    ctx.strokeRect(3, 3, innerWidth - 6, innerHeight - 6);
  }

  // 10) reach göstəricisi (seçili item ilə): 5×5 kvadrat
  if (S.hotbar.length) {
    const ptx = Math.floor(S.me.x / TILE), pty = Math.floor(S.me.y / TILE);
    ctx.strokeStyle = "rgba(11,98,214,0.25)";
    ctx.lineWidth = 2;
    ctx.strokeRect(cx + (ptx - 2) * TILE, cy + (pty - 2) * TILE, 5 * TILE, 5 * TILE);
  }
}

/* ---------------- bitki render (Part 3): 4 mərhələ -------------------------- */
function serverNowSec() { return Date.now() / 1000 - S.clockOff; }

function drawPlants(now) {
  const sn = serverNowSec();
  for (const [, p] of S.plants) {
    const px = p.tx * TILE, py = p.ty * TILE;
    const def = itemDef(p.item);
    const total = Math.max(1, p.harvestAt - p.plantedAt);
    const prog = Math.max(0, Math.min(1, (sn - p.plantedAt) / total));
    const stage = prog >= 1 ? 3 : prog >= 0.5 ? 2 : prog >= 0.25 ? 1 : 0;
    const leaf = def.fill || "#4caf50";
    ctx.save();
    // torpaq ləkəsi
    ctx.fillStyle = "rgba(90,60,30,0.55)";
    ctx.beginPath(); ctx.ellipse(px + 16, py + 28, 11, 4, 0, 0, Math.PI * 2); ctx.fill();
    if (stage === 0) {
      // mərhələ 1: toxum torpaqda
      ctx.fillStyle = def.edge || "#7a5a30";
      ctx.beginPath(); ctx.ellipse(px + 16, py + 25, 5, 6.5, 0, 0, Math.PI * 2); ctx.fill();
      ctx.strokeStyle = "rgba(0,0,0,0.6)"; ctx.lineWidth = 1.2; ctx.stroke();
    } else if (stage === 1) {
      // mərhələ 2: cücərti
      ctx.strokeStyle = leaf; ctx.lineWidth = 3; ctx.lineCap = "round";
      ctx.beginPath(); ctx.moveTo(px + 16, py + 27); ctx.quadraticCurveTo(px + 16, py + 18, px + 16, py + 12); ctx.stroke();
      ctx.fillStyle = leaf;
      ctx.beginPath(); ctx.ellipse(px + 10, py + 13, 5, 3, -0.6, 0, Math.PI * 2); ctx.fill();
      ctx.beginPath(); ctx.ellipse(px + 22, py + 13, 5, 3, 0.6, 0, Math.PI * 2); ctx.fill();
    } else if (stage === 2) {
      // mərhələ 3: orta kol
      ctx.fillStyle = "#6d4620"; ctx.fillRect(px + 14, py + 12, 4, 16);
      ctx.fillStyle = leaf;
      ctx.beginPath(); ctx.arc(px + 16, py + 10, 9, 0, Math.PI * 2); ctx.fill();
      ctx.fillStyle = shade(leaf.startsWith("#") ? leaf : "#4caf50", -25);
      ctx.beginPath(); ctx.arc(px + 10, py + 14, 6, 0, Math.PI * 2); ctx.fill();
      ctx.beginPath(); ctx.arc(px + 22, py + 14, 6, 0, Math.PI * 2); ctx.fill();
    } else {
      // mərhələ 4: barlı ağac (hazır!) + parıltı
      const glow = 0.5 + 0.5 * Math.sin(now / 350);
      ctx.fillStyle = "#6d4620"; ctx.fillRect(px + 13, py + 8, 6, 20);
      ctx.fillStyle = leaf;
      ctx.beginPath(); ctx.arc(px + 16, py + 7, 11, 0, Math.PI * 2); ctx.fill();
      ctx.beginPath(); ctx.arc(px + 8, py + 13, 7, 0, Math.PI * 2); ctx.fill();
      ctx.beginPath(); ctx.arc(px + 24, py + 13, 7, 0, Math.PI * 2); ctx.fill();
      // meyvələr (böyüdüyü blokun rəngi)
      const fruit = itemDef(def.grows_item || 0);
      if (fruit && fruit.fill) {
        ctx.fillStyle = fruit.fill;
        ctx.beginPath(); ctx.arc(px + 11, py + 8, 3, 0, Math.PI * 2); ctx.fill();
        ctx.beginPath(); ctx.arc(px + 21, py + 6, 3, 0, Math.PI * 2); ctx.fill();
        ctx.beginPath(); ctx.arc(px + 16, py + 13, 3, 0, Math.PI * 2); ctx.fill();
      }
      ctx.strokeStyle = `rgba(255,235,120,${(0.25 + 0.35 * glow).toFixed(3)})`;
      ctx.lineWidth = 2;
      ctx.strokeRect(px + 1.5, py + 1.5, TILE - 3, TILE - 3);
    }
    // progress bar (kiçik)
    ctx.fillStyle = "rgba(0,0,0,0.45)";
    ctx.fillRect(px + 4, py + 1, 24, 3);
    ctx.fillStyle = prog >= 1 ? "#ffd75e" : "#7ec97e";
    ctx.fillRect(px + 4, py + 1, Math.round(24 * prog), 3);
    ctx.restore();
  }
}

function drawFx(now) {
  for (let i = S.fx.length - 1; i >= 0; i--) {
    const f = S.fx[i];
    const age = (now - f.t) / 700;
    if (age >= 1) { S.fx.splice(i, 1); continue; }
    const x = f.x + f.vx * age, y = f.y + f.vy * age + 260 * age * age;
    ctx.fillStyle = f.kind === "splice"
      ? `rgba(120,220,255,${(1 - age).toFixed(3)})`
      : `rgba(255,210,80,${(1 - age).toFixed(3)})`;
    ctx.fillRect(x - 2, y - 2, 4, 4);
  }
}

function drawDoor(px, py, now) {
  ctx.fillStyle = "#8a5a2b";
  ctx.fillRect(px + 3, py, TILE - 6, TILE);
  ctx.strokeStyle = "#5e3c1a";
  ctx.lineWidth = 2;
  ctx.strokeRect(px + 3.5, py + 0.5, TILE - 7, TILE - 1);
  // stalaktit taxta ucları
  ctx.fillStyle = "#6d4620";
  ctx.fillRect(px + 3, py, TILE - 6, 5);
  // qulp + "EXIT" parıltısı
  const glow = 0.5 + 0.5 * Math.sin(now / 400);
  ctx.fillStyle = "#e8c46a";
  ctx.beginPath();
  ctx.arc(px + TILE - 10, py + TILE / 2, 2.5, 0, Math.PI * 2);
  ctx.fill();
  ctx.fillStyle = `rgba(255,220,120,${(0.35 + 0.4 * glow).toFixed(3)})`;
  ctx.font = "700 8px ui-monospace, monospace";
  ctx.textAlign = "center";
  ctx.fillText("EXIT", px + TILE / 2, py + TILE - 6);
}

function drawCracks(px, py, pct) {
  if (!pct) return;
  const n = pct >= 67 ? 3 : pct >= 34 ? 2 : 1;
  ctx.strokeStyle = "rgba(30,18,5,0.8)";
  ctx.lineWidth = 1.6;
  ctx.beginPath();
  if (n >= 1) { ctx.moveTo(px + 6, py + 4); ctx.lineTo(px + 14, py + 16); ctx.lineTo(px + 10, py + 27); }
  if (n >= 2) { ctx.moveTo(px + 26, py + 3); ctx.lineTo(px + 19, py + 13); ctx.lineTo(px + 25, py + 26); ctx.moveTo(px + 4, py + 20); ctx.lineTo(px + 13, py + 22); }
  if (n >= 3) { ctx.moveTo(px + 16, py + 1); ctx.lineTo(px + 12, py + 12); ctx.moveTo(px + 22, py + 20); ctx.lineTo(px + 28, py + 29); ctx.moveTo(px + 2, py + 8); ctx.lineTo(px + 9, py + 10); }
  ctx.stroke();
}

function interpEntity(buf, t) {
  if (!buf.length) return null;
  if (buf.length === 1) return buf[0];
  let a = buf[0], b = buf[buf.length - 1];
  for (let i = 0; i < buf.length - 1; i++) {
    if (buf[i].t <= t && buf[i + 1].t >= t) { a = buf[i]; b = buf[i + 1]; break; }
  }
  if (t >= b.t) return b;
  const span = b.t - a.t || 1;
  const f = Math.max(0, Math.min(1, (t - a.t) / span));
  return { x: a.x + (b.x - a.x) * f, y: a.y + (b.y - a.y) * f, state: b.state };
}

function colorOf(id) { return `hsl(${(id * 137) % 360} 65% 55%)`; }

function drawCube(x, y, color, state, name) {
  const hw = PW / 2, hh = PH / 2;
  ctx.fillStyle = color;
  ctx.fillRect(x - hw, y - hh, PW, PH);
  ctx.strokeStyle = "rgba(0,0,0,0.85)";
  ctx.lineWidth = 2;
  ctx.strokeRect(x - hw, y - hh, PW, PH);
  // üz istiqaməti
  ctx.fillStyle = "rgba(255,255,255,0.9)";
  const ex = (state & 1) ? 3 : -7;
  ctx.fillRect(x + ex, y - 8, 4, 4);
  if (name) {
    ctx.font = "600 11px ui-monospace, monospace";
    ctx.textAlign = "center";
    ctx.fillStyle = "rgba(0,0,0,0.75)";
    ctx.fillText(name, x, y - hh - 6);
  }
}

/* rəng köməkçiləri */
function hexToRgb(h) {
  const v = parseInt(h.slice(1), 16);
  return [(v >> 16) & 255, (v >> 8) & 255, v & 255];
}
function clamp255(v) { return Math.max(0, Math.min(255, Math.round(v))); }
function shade(hex, amt) {
  const [r, g, b] = hexToRgb(hex);
  return `rgb(${clamp255(r + amt)},${clamp255(g + amt)},${clamp255(b + amt)})`;
}
function mix(h1, h2, f) {
  const a = hexToRgb(h1), b = hexToRgb(h2);
  return `rgb(${clamp255(a[0] + (b[0] - a[0]) * f)},${clamp255(a[1] + (b[1] - a[1]) * f)},${clamp255(a[2] + (b[2] - a[2]) * f)})`;
}

/* ------------------------------ hud --------------------------------------- */
async function updateHUD() {
  $("hPing").textContent = S.ping < 0 ? "…" : S.ping + " ms";
  $("hSess").textContent = "#" + S.sessionID;
  $("hTick").textContent = S.tick;
  $("hOnline").textContent = String(S.online || "-");
  $("hCorr").textContent = S.corrections;
  $("hDrops").textContent = String(S.drops.size);
  $("hPlants").textContent = String(S.plants.size);
  $("hGems").textContent = String(S.inv.get(10) || 0);
  const t = S.trafficWin.length ? S.trafficWin : [0, 0];
  $("hTraffic").textContent = `↑${t[0]}/s ↓${t[1]}/s`;

  // trafik pəncərəsi (0.25 saniyəlik delta)
  S.trafficWin = [
    Math.round((S.pkOut - (S.lastPkOut || 0)) / 0.25),
    Math.round((S.pkIn - (S.lastPkIn || 0)) / 0.25),
  ];
  S.lastPkOut = S.pkOut; S.lastPkIn = S.pkIn;
}

setInterval(async () => {
  try {
    const r = await fetch("/status.json");
    const j = await r.json();
    S.online = j.sessions;
  } catch {}
}, 3000);

/* ------------------------------ events ------------------------------------ */
addEventListener("keydown", (e) => {
  const k = e.key.toLowerCase();
  if (k === " " || k.startsWith("arrow")) e.preventDefault();
  // hotbar 1-9
  if (k >= "1" && k <= "9") selectHotbar(Number(k) - 1);
  // Q = seçili itemi at
  if (k === "q" && !e.repeat) dropSelectedItem();
  // I / E = inventar pəncərəsi
  if ((k === "i" || k === "e") && !e.repeat) toggleInvPanel();
  if (k === "escape") $("invPanel").classList.add("hidden");
  S.keys[k] = true;
});
addEventListener("keyup", (e) => { S.keys[e.key.toLowerCase()] = false; });
addEventListener("blur", () => { S.keys = {}; });

function screenToWorld(e) {
  const rect = canvas.getBoundingClientRect();
  const camX = S.renderMe.x - innerWidth / 2;
  const camY = S.renderMe.y - innerHeight / 2;
  const worldPxW = S.world.w * TILE, worldPxH = S.world.h * TILE;
  const cx = Math.max(0, Math.min(camX, worldPxW - innerWidth));
  const cy = Math.max(-200, Math.min(camY, worldPxH - innerHeight));
  return {
    x: e.clientX - rect.left + cx,
    y: e.clientY - rect.top + cy,
  };
}

canvas.addEventListener("mousedown", (e) => {
  if (!S.world || !S.running) return;
  e.preventDefault();
  const w = screenToWorld(e);
  const tx = Math.floor(w.x / TILE), ty = Math.floor(w.y / TILE);
  if (e.button === 2) placeTile(tx, ty);       // sağ klik: qoy
  else if (e.button === 0) punchTile(tx, ty);  // sol klik: vur
});
canvas.addEventListener("contextmenu", (e) => e.preventDefault());

$("hotbar").addEventListener("click", (e) => {
  const slot = e.target.closest(".slot");
  if (slot && slot.dataset.i !== undefined) selectHotbar(Number(slot.dataset.i));
});

function toggleInvPanel() {
  $("invPanel").classList.toggle("hidden");
  renderInvPanel();
}

$("invPanel").addEventListener("click", (e) => {
  const slot = e.target.closest(".inv-slot");
  if (!slot || !slot.dataset.item) return;
  const item = Number(slot.dataset.item);
  const idx = S.hotbar.indexOf(item);
  if (idx >= 0) { S.hotSel = idx; renderHotbar(); renderInvPanel(); }
});
$("invPanel").addEventListener("mousedown", (e) => e.stopPropagation());
$("hotbar").addEventListener("mousedown", (e) => e.stopPropagation());

$("hackSpeed").addEventListener("change", (e) => {
  S.hacks.speed = e.target.checked;
  if (e.target.checked) S.corrections = 0;
});
$("hackPunch").addEventListener("change", (e) => { S.hacks.punch = e.target.checked; });

$("loginBtn").addEventListener("click", () => tryLogin(0));
$("registerBtn").addEventListener("click", () => tryLogin(1));
$("password").addEventListener("keydown", (e) => { if (e.key === "Enter") tryLogin(0); });

document.addEventListener("visibilitychange", () => {
  if (document.hidden && S.running) {
    // gizlədiləndə düymələri buraxırıq ki, server "basılı" sanmasın
    S.keys = {};
    send(new W(C2S.INPUT).u32(S.sessionID).u32(++S.seq).u8(0).pkt());
  }
});

/* ------------------------------ boot -------------------------------------- */
(async function boot() {
  await loadItemDB();   // item DB xarici konfiqdən (TDD §1)
  $("storageInfo").textContent =
    `HWID: ${S.hwid}  ·  protokol v3 (binary)  ·  transport: WebSocket  ·  item DB: ${S_ITEMS.items.size}`;

  renderHotbar();

  connect(() => {
    const token = localStorage.getItem("gt_token");
    const name = localStorage.getItem("gt_username");
    if (token && name) {
      $("username").value = name;
      tryLogin(2);
    } else {
      loginStatus("");
    }
  });

  // 5 saniyədən sonra token login alınmasa, düymələri aç
  setTimeout(() => {
    if (!$("loginOverlay").classList.contains("hidden")) {
      loginBusy = false;
      $("loginBtn").disabled = $("registerBtn").disabled = false;
    }
  }, 5000);
})();
