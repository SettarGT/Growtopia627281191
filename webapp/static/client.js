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
const PROTO_VER = 5;
const C2S = { LOGIN: 0x01, INPUT: 0x02, PING: 0x03, PUNCH: 0x04, LOGOUT: 0x05, PLACE: 0x06, DROP_ITEM: 0x07,
  CHAT: 0x08, TRADE_REQ: 0x09, TRADE_OFFER: 0x0A, TRADE_ACCEPT: 0x0B, TRADE_CANCEL: 0x0C,
  LOCK_MANAGE: 0x0D, DOOR_SET: 0x0E, DOOR_ENTER: 0x0F, SWITCH_WORLD: 0x10, STORE_BUY: 0x11, COMPRESS: 0x12,
  CLIENT_HASH: 0x13, CAPTCHA_ANSWER: 0x14 };
const S2C = {
  LOGIN_OK: 0x81, LOGIN_FAIL: 0x82, SNAPSHOT: 0x83, PONG: 0x84, BLOCK: 0x85, KICK: 0x86, WORLD: 0x87,
  TILE_DMG: 0x88, DROP_SPAWN: 0x89, DROP_REMOVE: 0x8A, INVENTORY: 0x8B, EFFECT: 0x8C,
  PLANT: 0x8D, NOTIFY: 0x8E,
  CHAT: 0x8F, TRADE_INVITE: 0x90, TRADE_STATE: 0x91, TRADE_END: 0x92,
  LOCK_INFO: 0x93, TILE_DENY: 0x94, DOOR_INFO: 0x95, CAPTCHA: 0x96,
};
const NOTIFY = {
  INV_FULL: 1, NO_MIX: 2, GROWING: 3, NO_GROUND: 4, PLANTED: 5, SPLICED: 6, HARVESTED: 7,
  LOCKED: 8, TRADE_NO_ROOM: 9, BAD_CHAT: 10, NO_GEMS: 11, NO_ITEMS: 12, WRONG_PASS: 13, WORLD_FULL: 14,
  MUTED: 15, CAPTCHA_WRONG: 16, NO_PERMISSION: 17,
};
// Part 4 sabitləri (server protokol.go ilə eyni)
const LOCK = { ADD: 1, REMOVE: 2 };
const TRADE_OFFER = { ADD: 0, REMOVE: 1, CLEAR: 2 };
const TRADE_PHASE = { OFFER: 0, LOCK: 1 };
const TRADE_RESULT = { DONE: 0, CANCELLED: 1, PARTNER_LEFT: 2, ERROR: 3 };
const CHAT_KIND = { LOCAL: 0, BROADCAST: 1, SYSTEM: 2 };
const ROLE = { PLAYER: 0, VIP: 1, MOD: 2, ADMIN: 3, DEV: 4 };
const ROLE_META = {
  [ROLE.PLAYER]: { name: "Player", color: "#e8f0f8", badge: "" },
  [ROLE.VIP]:    { name: "VIP", color: "#4ad9e8", badge: "⭐" },
  [ROLE.MOD]:    { name: "Moderator", color: "#f0a63a", badge: "🛡" },
  [ROLE.ADMIN]:  { name: "Admin", color: "#ff5a5a", badge: "🔨" },
  [ROLE.DEV]:    { name: "Developer", color: "#b06fd8", badge: "⚙" },
};
const roleMeta = (r) => ROLE_META[r] || ROLE_META[0];
const BLOCK_DOOR = 6, BLOCK_DOOR_PLC = 8;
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
    S_ITEMS.store = j.store || {};
    S_ITEMS.broadcastCost = j.broadcast_cost || 50;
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
    const locks = [];
    const doors = [];
    let o = 5 + 3 * area;
    const dv = new DataView(buf.buffer, buf.byteOffset, buf.byteLength);
    if (buf.length >= o + 2) {
      const n = buf[o] | (buf[o + 1] << 8); o += 2;
      for (let i = 0; i < n && o + 14 <= buf.length; i++, o += 14) {
        plants.push({
          tx: dv.getUint16(o, true), ty: dv.getUint16(o + 2, true),
          item: dv.getUint16(o + 4, true),
          plantedAt: dv.getUint32(o + 6, true), harvestAt: dv.getUint32(o + 10, true),
        });
      }
    }
    // v4 bölməsi: kilidlər + qapılar (blob-da varsa)
    const bstr = (off) => {
      const n = buf[off]; const s2 = new TextDecoder().decode(buf.subarray(off + 1, off + 1 + n));
      return [s2, off + 1 + n];
    };
    if (buf.length >= o + 2) {
      const n = buf[o] | (buf[o + 1] << 8); o += 2;
      for (let i = 0; i < n && o + 14 <= buf.length; i++) {
        const tx = dv.getUint16(o, true), ty = dv.getUint16(o + 2, true);
        const item = dv.getUint16(o + 4, true);
        o += 14; // tx,ty,item + u64 ownerID
        let owner = ""; [owner, o] = bstr(o);
        let an = 0; if (o < buf.length) { an = buf[o]; o += 1; }
        const access = [];
        for (let j = 0; j < an && o < buf.length; j++) { let a = ""; [a, o] = bstr(o); access.push(a); }
        locks.push({ tx, ty, item, owner, access });
      }
    }
    if (buf.length >= o + 2) {
      const n = buf[o] | (buf[o + 1] << 8); o += 2;
      for (let i = 0; i < n && o + 4 <= buf.length; i++) {
        const tx = dv.getUint16(o, true), ty = dv.getUint16(o + 2, true);
        o += 4;
        let target = "", doorID = "", pass = "";
        [target, o] = bstr(o);
        [doorID, o] = bstr(o);
        [pass, o] = bstr(o);
        o += 8; // ownerID u64
        let ownerName = ""; [ownerName, o] = bstr(o);
        doors.push({ tx, ty, target, doorID, hasPass: pass !== "", ownerName });
      }
    }
    return { world, plants, locks, doors };
  }
  // v1 (Part 1): [w][h][fg] — miqrasiya: köhnə tile-lar FG olur
  if (buf.length === 4 + area) {
    return { world: new GameWorld(w, h, [buf.slice(4), new Uint8Array(area), new Uint8Array(area)]), plants: [], locks: [], doors: [] };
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

  // --- Part 4 v4 ---
  worldName: "",
  role: 0,
  locks: new Map(),      // "tx,ty" -> {tx,ty,item,owner,access:[]} (LockInfo)
  doorAttrs: new Map(),  // "tx,ty" -> {target,doorID,hasPass,owner}
  bubbles: new Map(),    // entityId -> {text, t}
  chatLog: [],           // son 30 mesaj {name,text,kind,t}
  trade: null,           // {phase, partner, youAcc, theyAcc, youItems, theyItems}
  tradeInviteFrom: null, // {entity, name}
  lastDoorTile: "",      // auto-enter cooldown açarı
  lastDoorAt: 0,
  lockPanel: null,       // açıq kilid paneli kilidi {tx,ty}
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
      S.worldName = worldName;
      // Part 5: LoginOK sonunda rol baytı (badge/rəng üçün)
      try { S.role = r.u8(); } catch (e) { S.role = 0; }
      S.simRate = r.u16() || 30;
      S.snapshotEvery = r.u16() || 1;
      S.simDT = 1 / S.simRate;

      S.me = { x: spawnX, y: spawnY, vx: 0, vy: 0, ground: false, face: true };
      S.renderMe = { x: spawnX, y: spawnY };
      S.pending = []; S.seq = 0; S.corrections = 0; S.remotes.clear();
      S.dmg.clear(); S.pendingBreak.clear(); S.drops.clear();
      S.inv = new Map(); S.hotbar = []; S.hotSel = 0;
      S.plants.clear(); S.invSlots = []; S.fx = [];
      // Part 4: dünya dəyişdi → kilid/qapı/ticarət vəziyyəti sıfırlanır
      S.locks.clear(); S.doorAttrs.clear(); S.bubbles.clear();
      closeTradeUI(); closeLockPanel(); hideModal();
      S.lastDoorTile = "";

      localStorage.setItem("gt_token", S.token);
      localStorage.setItem("gt_username", S.username);
      // Part 5: klient bütövlük hash-i (CLIENT_HASH konfiqi aktivdirsə yoxlanılır)
      sendClientIntegrityHash();
      syncSecMem();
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
    case S2C.CHAT: {
      const r = new R(u8); r.u8();
      const ent = r.u32(), name = r.str(16), text = r.str(256), kind = r.u8();
      let role = 0;
      try { role = r.u8(); } catch (e) { role = 0; }
      onChatMsg({ ent, name, text, kind, role });
      break;
    }
    case S2C.TRADE_INVITE: {
      const r = new R(u8); r.u8();
      const ent = r.u32(), name = r.str(16);
      showTradeInvite(ent, name);
      break;
    }
    case S2C.TRADE_STATE: {
      const r = new R(u8); r.u8();
      const phase = r.u8(), partner = r.str(16), ya = r.u8(), ta = r.u8();
      const youItems = [], theyItems = [];
      let n = r.u8();
      for (let i = 0; i < n; i++) youItems.push({ item: r.u16(), count: r.u16() });
      n = r.u8();
      for (let i = 0; i < n; i++) theyItems.push({ item: r.u16(), count: r.u16() });
      onTradeState({ phase, partner, youAcc: ya, theyAcc: ta, youItems, theyItems });
      break;
    }
    case S2C.TRADE_END: {
      const r = new R(u8); r.u8();
      onTradeEnd(r.u8());
      break;
    }
    case S2C.LOCK_INFO: {
      const r = new R(u8); r.u8();
      const tx = r.u16(), ty = r.u16(), item = r.u16();
      const owner = r.str(16);
      const n = r.u8();
      const access = [];
      for (let i = 0; i < n; i++) access.push(r.str(16).toLowerCase());
      onLockInfo({ tx, ty, item, owner, access });
      break;
    }
    case S2C.TILE_DENY: {
      const r = new R(u8); r.u8();
      const tx = r.u16(), ty = r.u16();
      r.u8(); // reason (0 = locked)
      onTileDeny(tx, ty);
      break;
    }
    case S2C.DOOR_INFO: {
      const r = new R(u8); r.u8();
      const tx = r.u16(), ty = r.u16();
      const target = r.str(20), doorID = r.str(24);
      const hasPass = r.u8(), owned = r.u8();
      onDoorInfo({ tx, ty, target, doorID, hasPass, owned });
      break;
    }
    case S2C.CAPTCHA: {
      const r = new R(u8); r.u8();
      const code = r.str(8), reason = r.u8(), secs = r.u8();
      showCaptchaModal(code, reason, secs);
      break;
    }
    case S2C.KICK: {
      const r = new R(u8); r.u8();
      const code = r.u8(), msg = r.str(128);
      S.running = false;
      hideModal();
      if (code === 11) localStorage.setItem("gt_maintenance", msg); // texniki fasilə
      else if (code === 12) localStorage.setItem("gt_modified", msg);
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
      ent.role = extra; // Part 5: RBAC badge renderi üçün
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
  [NOTIFY.LOCKED]: ["Bu ərazi kilidlidir — icazən yoxdur 🔒", "warn"],
  [NOTIFY.TRADE_NO_ROOM]: ["Tərəfdaşın inventarı doludur", "warn"],
  [NOTIFY.BAD_CHAT]: ["Mesaj göndərilə bilmədi (spam/boş)", "warn"],
  [NOTIFY.NO_GEMS]: ["Kifayət qədər gems yoxdur 💎", "warn"],
  [NOTIFY.NO_ITEMS]: ["Kifayət qədəd item yoxdur", "warn"],
  [NOTIFY.WRONG_PASS]: ["Qapı şifrəsi yanlışdır", "warn"],
  [NOTIFY.WORLD_FULL]: ["Hədəf dünya doludur/mövcud deyil", "warn"],
  [NOTIFY.MUTED]: ["Siz mute-lənibsiz — chat qadağası 🔇", "warn"],
  [NOTIFY.CAPTCHA_WRONG]: ["Captcha kodu yanlışdır — yenidən yazın", "warn"],
  [NOTIFY.NO_PERMISSION]: ["Bu əmr üçün icazəniz yoxdur 🔒", "warn"],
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
  // --- Part 4: qapı xanasına klik → qapını ISTIFADƏ et (vurma) ---
  if (S.world.tile(LAYER.FG, tx, ty) === BLOCK_DOOR_PLC ||
      S.world.tile(LAYER.OVERLAY, tx, ty) === BLOCK_DOOR) {
    if (nowMsDoorOk()) sendDoorEnter(tx, ty, "");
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
  html += `</div>`;
  // Part 4: compress (packs_into) düymələri
  html += `<div class="inv-p4bar">`;
  for (const [id, def] of S_ITEMS.items) {
    if (!def.packs_into || !def.packs_count) continue;
    const have = S.inv.get(id) || 0;
    const tgt = S_ITEMS.items.get(def.packs_into);
    html += `<button class="inv-btn pack" data-pack="${id}" ${have < def.packs_count ? "disabled" : ""}>${def.packs_count}× ${def.name} → 1× ${tgt ? tgt.name : "?"}</button>`;
  }
  for (const [id, def] of S_ITEMS.items) {
    if (def.type !== "lock") continue;
    for (const [sid, sdef] of S_ITEMS.items) {
      if (sdef.packs_into !== id || !sdef.packs_count) continue;
      const have = S.inv.get(id) || 0;
      html += `<button class="inv-btn unpack" data-unpack="${id}|${sid}" ${have < 1 ? "disabled" : ""}>1× ${def.name} → ${sdef.packs_count}× ${sdef.name}</button>`;
    }
  }
  html += `<button class="inv-btn store" id="btnStore">💎 MAĞAZA</button>`;
  html += `</div>`;
  html += `<div class="inv-note">klik: seç · Q: at · sağ klik: qoy/ək · ENTER: chat · L: kilid paneli</div>`;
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
  checkDoorOverlap();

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
  if (chatInputFocused()) { return 0; }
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

  // 1.5) Part 4: kilid sahələri (rəngli örtük + kənar)
  drawLockAreas();

  // 2) foreground bloklar + lava + çatlar
  const lavaT = now / 280;
  for (let ty = ty0; ty <= ty1; ty++) {
    for (let tx = tx0; tx <= tx1; tx++) {
      const id = S.world.tile(LAYER.FG, tx, ty);
      if (id === 0) continue;
      const px = tx * TILE, py = ty * TILE;
      const def = blockDef(id);
      if (id === BLOCK_DOOR_PLC) { drawDoorPlaced(px, py, tx, ty, now); continue; }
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

  // 5.5) Part 4: icazəsiz əməliyyat — qırmızı X "punch effect"
  drawDenyMarks(now);

  // 6) drop-lar: mini blok/toxum/gems + say
  for (const [, d] of S.drops) {
    const def = itemDef(d.item);
    const bob = Math.sin(now / 300 + d.x * 0.05) * 2;
    const sz = 16;
    if (def.type === "currency") {
      // gems: romb — sayına görə 5 vizual dərəcə (TDD §2)
      const cy2 = d.y - sz / 2 + bob + sz / 2;
      ctx.fillStyle = gemTierColor(d.count);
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

  // 7) remote oyunçular (100ms interpolyasiya gecikməsi) + Part 5 badge
  const renderT = now - 100;
  for (const [id, ent] of S.remotes) {
    const pos = interpEntity(ent.buf, renderT);
    if (!pos) continue;
    drawCube(pos.x, pos.y, colorOf(id), pos.state, null);
    drawRoleBadge(pos.x, pos.y - 24, ent.role || 0);
  }

  // 8) mən
  const myState = 0 | ((S.me.face ? 1 : 0) | (S.me.ground ? 2 : 0) | (Math.abs(S.me.vx) > 1 ? 4 : 0));
  drawCube(S.renderMe.x, S.renderMe.y, "#0b62d6", myState, S.username || "mən");
  drawRoleBadge(S.renderMe.x, S.renderMe.y - 24, S.role || 0);

  // 8.5) Part 4: nitq balonları (bütün oyunçular)
  drawBubbles(now);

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
  syncSecMem(); // XOR şifrəli nüsxəni yenilə
  $("hGems").textContent = String(secureGems());
  if ($("hWorld")) $("hWorld").textContent = S.worldName || "–";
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
  // chat girişi fokusdadirsa oyun klavişləri işləmir
  if (chatInputFocused()) {
    if (e.key === "Escape") $("chatInput").blur();
    return;
  }
  const k = e.key.toLowerCase();
  if (k === " " || k.startsWith("arrow")) e.preventDefault();
  // hotbar 1-9
  if (k >= "1" && k <= "9") selectHotbar(Number(k) - 1);
  // Q = seçili itemi at
  if (k === "q" && !e.repeat) dropSelectedItem();
  // I / E = inventar pəncərəsi
  if ((k === "i" || k === "e") && !e.repeat) toggleInvPanel();
  // ENTER = chat aç
  if (e.key === "Enter" && !e.repeat) { e.preventDefault(); openChatInput(); return; }
  // L = yaxın kilidin paneli (sahib olduğun)
  if (k === "l" && !e.repeat) openNearestOwnLockPanel();
  if (e.key === "Escape") {
    $("invPanel").classList.add("hidden");
    hideModal();
  }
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
  const btn = e.target.closest(".inv-btn");
  if (btn) {
    if (btn.dataset.pack) {
      const id = Number(btn.dataset.pack);
      const def = S_ITEMS.items.get(id);
      sendCompress(id, 0, Math.floor((S.inv.get(id) || 0) / (def.packs_count || 100)));
    } else if (btn.dataset.unpack) {
      const [to, from] = btn.dataset.unpack.split("|").map(Number);
      sendCompress(to, 1, Math.min(S.inv.get(to) || 0, 200));
    } else if (btn.id === "btnStore") {
      showStoreModal();
    }
    return;
  }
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
    `HWID: ${S.hwid}  ·  protokol v4 (binary)  ·  transport: WebSocket  ·  item DB: ${S_ITEMS.items.size}`;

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

/* ===========================================================================
   PART 4 (protokol v4): kilidlər · ticarət · mağaza/compress · chat · qapılar
   =========================================================================== */

/* ------------------------------- göndərənlər ------------------------------- */
function sendChat(text) {
  send(new W(C2S.CHAT).u32(S.sessionID).str(text).pkt());
}
function sendTradeReq(target) {
  send(new W(C2S.TRADE_REQ).u32(S.sessionID).u32(target).pkt());
}
function sendTradeOffer(action, item, count) {
  send(new W(C2S.TRADE_OFFER).u32(S.sessionID).u8(action).u16(item).u16(count).pkt());
}
function sendTradeAccept(phase) {
  send(new W(C2S.TRADE_ACCEPT).u32(S.sessionID).u8(phase).pkt());
}
function sendTradeCancel() {
  send(new W(C2S.TRADE_CANCEL).u32(S.sessionID).pkt());
}
function sendLockManage(tx, ty, action, username) {
  send(new W(C2S.LOCK_MANAGE).u32(S.sessionID).u16(tx).u16(ty).u8(action).str(username).pkt());
}
function sendDoorSet(tx, ty, target, doorID, pass) {
  send(new W(C2S.DOOR_SET).u32(S.sessionID).u16(tx).u16(ty).str(target).str(doorID).str(pass).pkt());
}
function sendDoorEnter(tx, ty, pass) {
  lastDoorSent = performance.now();
  S.lastDoorAt = lastDoorSent;
  send(new W(C2S.DOOR_ENTER).u32(S.sessionID).u16(tx).u16(ty).str(pass || "").pkt());
}
function sendSwitchWorld(name) {
  send(new W(C2S.SWITCH_WORLD).u32(S.sessionID).str(name).pkt());
}
function sendStoreBuy(item, count) {
  send(new W(C2S.STORE_BUY).u32(S.sessionID).u16(item).u16(count).pkt());
}
function sendCompress(item, action, count) {
  send(new W(C2S.COMPRESS).u32(S.sessionID).u16(item).u8(action).u16(count).pkt());
}

/* --------------------------------- chat ------------------------------------ */
function chatInputFocused() {
  const el = $("chatInput");
  return !!el && document.activeElement === el;
}
function openChatInput() {
  const el = $("chatInput");
  if (!el) return;
  el.classList.remove("hidden");
  el.focus();
}
function closeChatInput() {
  const el = $("chatInput");
  if (!el) return;
  el.value = "";
  el.classList.add("hidden");
  el.blur();
}
$("chatInput").addEventListener("keydown", (e) => {
  e.stopPropagation();
  if (e.key === "Enter") {
    const txt = e.target.value.trim().slice(0, 255);
    if (txt) sendChat(txt);
    closeChatInput();
  } else if (e.key === "Escape") {
    closeChatInput();
  }
});

function chatColor(kind) {
  if (kind === CHAT_KIND.BROADCAST) return "#b06fd8";
  if (kind === CHAT_KIND.SYSTEM) return "#ffd24a";
  return "#e8f0f8";
}

function onChatMsg(m) {
  // chat jurnalı
  S.chatLog.push({ ...m, t: performance.now() });
  if (S.chatLog.length > 40) S.chatLog.shift();
  renderChatLog();
  // nitq balonu (yalnız oyunçu mesajları)
  if (m.kind === CHAT_KIND.LOCAL && m.text && !m.text.startsWith("/")) {
    S.bubbles.set(m.ent, { text: m.text, t: performance.now() });
    if (S.bubbles.size > 30) S.bubbles.delete(S.bubbles.keys().next().value);
  }
}

function renderChatLog() {
  const el = $("chatLog");
  if (!el) return;
  let html = "";
  for (const m of S.chatLog.slice(-10)) {
    const meta = roleMeta(m.role || 0);
    const name = m.kind === CHAT_KIND.SYSTEM
      ? ""
      : `<b style="color:${meta.color}">${meta.badge ? meta.badge + " " : ""}${esc(m.name)}:</b> `;
    html += `<div class="chat-line k${m.kind}">${name}${esc(m.text)}</div>`;
  }
  el.innerHTML = html;
  el.scrollTop = el.scrollHeight;
}

function esc(t) {
  return String(t).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

/* ------------------------------ nitq balonları ----------------------------- */
function drawBubbles(now) {
  ctx.textAlign = "center";
  for (const [ent, b] of S.bubbles) {
    const age = now - b.t;
    if (age > 4200) { S.bubbles.delete(ent); continue; }
    let x, y;
    if (ent === S.sessionID) { x = S.renderMe.x; y = S.renderMe.y; }
    else {
      const rem = S.remotes.get(ent);
      if (!rem) { S.bubbles.delete(ent); continue; }
      const pos = interpEntity(rem.buf, now - 100);
      if (!pos) continue;
      x = pos.x; y = pos.y;
    }
    const alpha = age > 3400 ? 1 - (age - 3400) / 800 : 1;
    const txt = b.text.length > 40 ? b.text.slice(0, 40) + "…" : b.text;
    ctx.font = "600 11px system-ui, sans-serif";
    const w = Math.min(300, ctx.measureText(txt).width + 18);
    const bx = x - w / 2, by = y - PH / 2 - 30;
    ctx.globalAlpha = alpha;
    ctx.fillStyle = "rgba(255,255,255,0.94)";
    ctx.strokeStyle = "rgba(0,0,0,0.55)";
    ctx.lineWidth = 1;
    roundRect(bx, by, w, 20, 6);
    ctx.fill(); ctx.stroke();
    // quyruq
    ctx.beginPath();
    ctx.moveTo(x - 4, by + 19); ctx.lineTo(x, by + 25); ctx.lineTo(x + 4, by + 19);
    ctx.closePath(); ctx.fill(); ctx.stroke();
    ctx.fillStyle = "#1a1a22";
    ctx.fillText(txt, x, by + 14);
    ctx.globalAlpha = 1;
  }
}

function roundRect(x, y, w, h, r) {
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.arcTo(x + w, y, x + w, y + h, r);
  ctx.arcTo(x + w, y + h, x, y + h, r);
  ctx.arcTo(x, y + h, x, y, r);
  ctx.arcTo(x, y, x + w, y, r);
  ctx.closePath();
}

/* ------------------------------- ticarət UI -------------------------------- */
function showTradeInvite(ent, name) {
  if (S.trade) return; // onsuz da ticarətdə
  S.tradeInviteFrom = { ent, name };
  showModal("TİCARƏT TƏKLİFİ", `
    <div class="modal-body">
      <p><b>${esc(name)}</b> sənlə ticarət etmək istəyir.</p>
    </div>`, [
    { label: "Qəbul et", cls: "primary", fn: () => { sendTradeReq(ent); S.tradeInviteFrom = null; } },
    { label: "Ləğv et", fn: () => { S.tradeInviteFrom = null; } },
  ]);
}

function onTradeState(st) {
  S.trade = st;
  hideModal();
  renderTradePanel();
}

function onTradeEnd(result) {
  const partner = S.trade ? S.trade.partner : "";
  S.trade = null;
  closeTradeUI();
  if (result === TRADE_RESULT.DONE) toast(`Ticarət tamamlandı (${partner}) ✅`, "ok");
  else if (result === TRADE_RESULT.PARTNER_LEFT) toast(`Tərəfdaş (${partner}) çıxdı — əşyalar geri qaytarıldı`, "warn");
  else if (result === TRADE_RESULT.CANCELLED) toast("Ticarət ləğv edildi", "warn");
  else toast("Ticarət xətası — əşyalar geri qaytarıldı", "warn");
}

function closeTradeUI() {
  const el = $("tradePanel");
  if (el) el.classList.add("hidden");
}

function tradeItemCell(it, mine) {
  if (!it) return `<div class="tr-slot empty"></div>`;
  const def = itemDef(it.item);
  return `<div class="tr-slot${mine ? " mine" : ""}" ${mine ? `data-tr="${it.item}"` : ""} title="${esc(def.name)} ×${it.count}">
    <span class="swatch block" style="background:${def.fill || "#888"};border-color:${def.edge || "#555"}"></span>
    <span class="cnt">${it.count > 1 ? it.count : ""}</span>
  </div>`;
}

function renderTradePanel() {
  const el = $("tradePanel");
  if (!el || !S.trade) return;
  const t = S.trade;
  const locked = t.phase === TRADE_PHASE.LOCK;
  const maxItems = 10;
  let mine = "";
  for (let i = 0; i < maxItems; i++) mine += tradeItemCell(t.youItems[i], true);
  let theirs = "";
  for (let i = 0; i < maxItems; i++) theirs += tradeItemCell(t.theyItems[i], false);
  // inventarım (təklifə əlavə etmək üçün)
  let invHtml = "";
  for (let i = 0; i < S.maxSlots; i++) {
    const slot = S.invSlots[i];
    if (!slot) { invHtml += `<div class="tr-inv-slot empty"></div>`; continue; }
    const def = itemDef(slot.item);
    invHtml += `<div class="tr-inv-slot" data-offer="${slot.item}" title="${esc(def.name)} ×${slot.count} (klik: +1, shift: +10)">
      <span class="swatch block" style="background:${def.fill || "#888"};border-color:${def.edge || "#555"}"></span>
      <span class="cnt">${slot.count > 1 ? slot.count : ""}</span>
    </div>`;
  }
  const acceptLabel = locked
    ? (t.youAcc ? "✔ TƏSDİQ ETDİN (gözlə…)" : "DO YOU AGREE? — SON TƏSDİQ")
    : (t.youAcc ? "✔ QƏBUL ETDİN (gözlə…)" : "Təklifi qəbul et");
  el.innerHTML = `
    <div class="tr-title">TİCARƏT <span class="tr-partner">${esc(t.partner)}</span>
      <span class="tr-phase ${locked ? "locked" : ""}">${locked ? "🔒 LOCK — itemlər donduruldu" : "OFFER — item əlavə edə bilərsən"}</span></div>
    <div class="tr-cols">
      <div class="tr-col"><div class="tr-col-h">SƏN TƏKLİF EDİRSƏN ${t.youAcc ? "✔" : ""}</div><div class="tr-grid">${mine}</div></div>
      <div class="tr-col"><div class="tr-col-h">${esc(t.partner)} TƏKLİF EDİR ${t.theyAcc ? "✔" : ""}</div><div class="tr-grid">${theirs}</div></div>
    </div>
    ${locked ? "" : `<div class="tr-inv"><div class="tr-col-h">İNVENTARIN (klik: təklifə əlavə et · sağ klik təklifdən: çıxar)</div><div class="tr-inv-grid">${invHtml}</div></div>`}
    <div class="tr-btns">
      ${locked ? "" : `<button class="btn tr-clear" id="trClear">Təklifi təmizlə</button>`}
      <button class="btn primary" id="trAccept" ${t.youAcc ? "disabled" : ""}>${acceptLabel}</button>
      <button class="btn danger" id="trCancel">Ləğv et</button>
    </div>`;
  el.classList.remove("hidden");
}

$("tradePanel").addEventListener("click", (e) => {
  if (!S.trade) return;
  const offer = e.target.closest("[data-offer]");
  if (offer) {
    const item = Number(offer.dataset.offer);
    sendTradeOffer(TRADE_OFFER.ADD, item, e.shiftKey ? 10 : 1);
    return;
  }
  const rem = e.target.closest("[data-tr]");
  if (rem) {
    sendTradeOffer(TRADE_OFFER.REMOVE, Number(rem.dataset.tr), e.shiftKey ? 10 : 1);
    return;
  }
  if (e.target.id === "trAccept") sendTradeAccept(S.trade.phase);
  else if (e.target.id === "trCancel") sendTradeCancel();
  else if (e.target.id === "trClear") sendTradeOffer(TRADE_OFFER.CLEAR, 0, 0);
});

/* ------------------------------ kilid paneli ------------------------------- */
function onLockInfo(li) {
  const key = li.tx + "," + li.ty;
  if (li.item === 0) {
    S.locks.delete(key);
  } else {
    S.locks.set(key, { tx: li.tx, ty: li.ty, item: li.item, owner: li.owner, access: li.access.map((a) => a.toLowerCase()) });
  }
  if (S.lockPanel && S.lockPanel.key === key) renderLockPanel();
  renderInvPanel();
}

function lockRadiusOf(item) {
  const def = S_ITEMS.items.get(item);
  return def && def.lock_radius !== undefined ? def.lock_radius : null;
}

function openNearestOwnLockPanel() {
  const ptx = Math.floor(S.me.x / TILE), pty = Math.floor(S.me.y / TILE);
  let best = null, bestD = 1e9;
  for (const [, l] of S.locks) {
    if (l.owner.toLowerCase() !== (S.username || "").toLowerCase()) continue;
    const d = Math.abs(l.tx - ptx) + Math.abs(l.ty - pty);
    if (d < bestD) { bestD = d; best = l; }
  }
  if (!best || bestD > 6) { toast("Yaxınlıqda sahibi olduğun kilid yoxdur", "warn"); return; }
  S.lockPanel = { key: best.tx + "," + best.ty };
  renderLockPanel();
}

function closeLockPanel() {
  S.lockPanel = null;
  const el = $("lockPanel");
  if (el) el.classList.add("hidden");
}

function renderLockPanel() {
  const el = $("lockPanel");
  if (!el || !S.lockPanel) return;
  const l = S.locks.get(S.lockPanel.key);
  if (!l) { closeLockPanel(); return; }
  const radius = lockRadiusOf(l.item);
  const def = itemDef(l.item);
  const area = radius === 0 ? "BÜTÜN DÜNYA (World Lock)" : `${radius * 2 + 1}×${radius * 2 + 1}`;
  let acc = "";
  for (const name of l.access) {
    acc += `<div class="lk-access"><span>${esc(name)}</span><button class="btn tiny danger" data-lk-remove="${esc(name)}">sil</button></div>`;
  }
  el.innerHTML = `
    <div class="lk-title"><span class="swatch lock" style="background:${def.fill || "#d4b106"};border-color:${def.edge || "#8f7603"}"></span> ${esc(def.name)} · ${area}
      <button class="btn tiny" id="lkClose">✕</button></div>
    <div class="lk-owner">Sahib: <b>${esc(l.owner)}</b> (${(l.tx)}, ${l.ty})</div>
    <div class="lk-sec">İCAZƏLİR (${l.access.length}):</div>
    <div class="lk-list">${acc || `<div class="lk-empty">heç kəsə icazə verilməyib</div>`}</div>
    <div class="lk-add">
      <input id="lkName" maxlength="16" placeholder="istifadəçi adı" spellcheck="false">
      <button class="btn primary tiny" id="lkAdd">İcazə ver</button>
    </div>
    <div class="lk-note">punch = kilidi götür (sahib) · qırmızı rədd işarəsi = icazəsiz</div>`;
  el.classList.remove("hidden");
}

$("lockPanel").addEventListener("click", (e) => {
  if (!S.lockPanel) return;
  const l = S.locks.get(S.lockPanel.key);
  const [tx, ty] = S.lockPanel.key.split(",").map(Number);
  if (!l) return;
  const rem = e.target.closest("[data-lk-remove]");
  if (rem) {
    sendLockManage(tx, ty, LOCK.REMOVE, rem.dataset.lkRemove);
    return;
  }
  if (e.target.id === "lkAdd") {
    const name = $("lkName").value.trim();
    if (name) sendLockManage(tx, ty, LOCK.ADD, name);
    return;
  }
  if (e.target.id === "lkClose") closeLockPanel();
});

/* -------------------------------- qapı UI ---------------------------------- */
function onDoorInfo(d) {
  S.doorAttrs.set(d.tx + "," + d.ty, { target: d.target, doorID: d.doorID, hasPass: !!d.hasPass, ownerName: "" });
  if (d.owned) {
    showDoorEditModal(d.tx, d.ty, d.target, d.doorID, d.hasPass);
  } else if (d.hasPass) {
    showDoorPassModal(d.tx, d.ty, d.target);
  } else if (!d.target) {
    // əsas qapı / atributsuz → dünya seçim paneli
    showWorldSelectModal();
  }
  // target dolu + owned=0 → server onsuz da keçir (loginOK gələcək)
}

function showDoorEditModal(tx, ty, target, doorID, hasPass) {
  showModal("QAPI TƏYİNİ", `
    <div class="modal-body">
      <label>Hədəf dünya <input id="dmTarget" maxlength="20" value="${esc(target || "")}" placeholder="məs: dunya2" spellcheck="false"></label>
      <label>Qapı ID (eyni dünyada cütləşmə) <input id="dmID" maxlength="24" value="${esc(doorID || "")}" placeholder="məs: base" spellcheck="false"></label>
      <label>Şifrə (boş = şifrəsiz) <input id="dmPass" type="password" maxlength="16" value="" placeholder="${hasPass ? "dəyişmək üçün yaz" : "isteğe bağlı"}"></label>
      <p class="modal-hint">Hədəf dünya boş saxlanılırsa qapı yalnız ID markeri kimi işləyəcək.</p>
    </div>`, [
    { label: "Yadda sax", cls: "primary", fn: () => {
        const t = $("dmTarget").value.trim();
        const id = $("dmID").value.trim();
        const pass = $("dmPass").value;
        sendDoorSet(tx, ty, t, id, pass);
      } },
    { label: "Bağla", fn: () => {} },
  ]);
}

function showDoorPassModal(tx, ty, target) {
  showModal("ŞİFRƏLİ QAPI", `
    <div class="modal-body">
      <p>Bu qapı <b>${esc(target)}</b> dünyasına aparır, amma şifrəlidir.</p>
      <label>Şifrə <input id="dmPass2" type="password" maxlength="16" autofocus></label>
    </div>`, [
    { label: "Keç", cls: "primary", fn: () => {
        sendDoorEnter(tx, ty, $("dmPass2").value);
      } },
    { label: "Ləğv", fn: () => {} },
  ]);
  setTimeout(() => { const i = $("dmPass2"); if (i) i.focus(); }, 50);
}

function showWorldSelectModal() {
  showModal("DÜNYA SEÇ", `
    <div class="modal-body">
      <p>Hansı dünyaya keçmək istəyirsən?</p>
      <label>Dünya adı <input id="dmWorld" maxlength="20" value="" placeholder="məs: dunya2" spellcheck="false" autofocus></label>
      <p class="modal-hint">Mövcud deyilsə avtomatik yaradılır. Hazırkı: <b>${esc(S.worldName || "–")}</b></p>
    </div>`, [
    { label: "Keç", cls: "primary", fn: () => {
        const w = $("dmWorld").value.trim();
        if (w) sendSwitchWorld(w);
      } },
    { label: "Bağla", fn: () => {} },
  ]);
  setTimeout(() => { const i = $("dmWorld"); if (i) i.focus(); }, 50);
}

let lastDoorSent = 0;
function nowMsDoorOk() {
  if (performance.now() - lastDoorSent < 600) return false;
  lastDoorSent = performance.now();
  return true;
}

function checkDoorOverlap() {
  if (!S.world || !S.running) return;
  const tx = Math.floor(S.me.x / TILE), ty = Math.floor(S.me.y / TILE);
  const key = tx + "," + ty;
  if (key === S.lastDoorTile) return;
  S.lastDoorTile = key;
  const fg = S.world.tile(LAYER.FG, tx, ty);
  const ov = S.world.tile(LAYER.OVERLAY, tx, ty);
  if (fg !== BLOCK_DOOR_PLC && ov !== BLOCK_DOOR) return;
  const now = performance.now();
  if (now - S.lastDoorAt < 900) return;
  const attr = S.doorAttrs.get(key);
  // atributsuz qapı: sahibisinəsə panel (kliklə aç), deyilsən heç nə — auto yalnız hədəfli qapıda
  if (fg === BLOCK_DOOR_PLC && (!attr || !attr.target)) return;
  S.lastDoorAt = now;
  sendDoorEnter(tx, ty, "");
}

/* ------------------------------- mağaza UI --------------------------------- */
function showStoreModal() {
  let rows = "";
  for (const [idS, price] of Object.entries(S_ITEMS.store || {})) {
    const id = Number(idS);
    const def = S_ITEMS.items.get(id);
    if (!def) continue;
    rows += `<div class="st-row">
      <span class="swatch block" style="background:${def.fill || "#888"};border-color:${def.edge || "#555"}"></span>
      <span class="st-name">${esc(def.name)}</span>
      <span class="st-price">💎 ${price}</span>
      <button class="btn tiny primary" data-buy="${id}|1">×1</button>
      <button class="btn tiny" data-buy="${id}|10">×10</button>
    </div>`;
  }
  showModal("MAĞAZA", `
    <div class="modal-body">
      ${rows || `<p>Mağaza boşdur (items.json store bölməsi).</p>`}
      <p class="modal-hint">Cüzdanın: 💎 ${S.inv.get(10) || 0} gems · WL: ${S.inv.get(20) || 0}</p>
    </div>`, [{ label: "Bağla", fn: () => {} }]);
}

/* ----------------------------- ümumi modal --------------------------------- */
function showModal(title, bodyHTML, buttons) {
  const el = $("modal");
  if (!el) return;
  let btns = "";
  for (const b of (buttons || [])) {
    btns += `<button class="btn ${b.cls || ""}" data-modal-btn="${b.label}">${b.label}</button>`;
  }
  el.innerHTML = `<div class="modal-card">
    <div class="modal-title">${title}</div>
    ${bodyHTML}
    <div class="modal-btns">${btns}</div>
  </div>`;
  el.classList.remove("hidden");
  el.onclick = (e) => {
    const b = e.target.closest("[data-modal-btn]");
    if (!b) return;
    const btn = (buttons || []).find((x) => x.label === b.dataset.modalBtn);
    hideModal();
    if (btn && btn.fn) btn.fn();
  };
}
function hideModal() {
  const el = $("modal");
  if (el) { el.classList.add("hidden"); el.innerHTML = ""; }
}

/* --------------------------- render: kilidlər ------------------------------ */
function drawLockAreas() {
  if (!S.world) return;
  // World Lock varsa yalnız o çəkilir (kiçik kilidlər pasiv)
  const hasWL = [...S.locks.values()].some((l) => lockRadiusOf(l.item) === 0);
  const me = (S.username || "").toLowerCase();
  for (const [, l] of S.locks) {
    const radius = lockRadiusOf(l.item);
    if (radius === null) continue;
    if (hasWL && radius > 0) continue;
    const mine = l.owner.toLowerCase() === me;
    const access = l.access.includes(me);
    let x0, y0, x1, y1;
    if (radius === 0) {
      x0 = 0; y0 = 0; x1 = S.world.w * TILE; y1 = S.world.h * TILE;
    } else {
      x0 = (l.tx - radius) * TILE; y0 = (l.ty - radius) * TILE;
      x1 = (l.tx + radius + 1) * TILE; y1 = (l.ty + radius + 1) * TILE;
    }
    // örtük
    const col = mine ? "215,180,20" : access ? "60,200,110" : "120,140,255";
    ctx.fillStyle = `rgba(${col},0.10)`;
    ctx.fillRect(x0, y0, x1 - x0, y1 - y0);
    // kənar (kəsik xətt)
    ctx.save();
    ctx.strokeStyle = `rgba(${col},0.75)`;
    ctx.lineWidth = 2;
    ctx.setLineDash([8, 6]);
    ctx.strokeRect(x0 + 1, y0 + 1, x1 - x0 - 2, y1 - y0 - 2);
    ctx.restore();
    // sahib etiketi
    ctx.font = "700 11px ui-monospace, monospace";
    ctx.textAlign = "left";
    ctx.fillStyle = `rgba(${col},0.95)`;
    const label = (radius === 0 ? "🌍 " : "") + l.owner + (access && !mine ? " (icazən var)" : "");
    ctx.fillText(label, x0 + 4, y0 + 14);
    if (radius > 0) {
      ctx.fillStyle = "rgba(0,0,0,0.55)";
      ctx.fillText(label, x0 + 5, y0 + 15);
    }
  }
}

/* --------------------- render: qırmızı rədd (deny X) ----------------------- */
const denyFx = [];
function onTileDeny(tx, ty) {
  denyFx.push({ tx, ty, t: performance.now() });
  if (denyFx.length > 20) denyFx.shift();
}

function drawDenyMarks(now) {
  for (let i = denyFx.length - 1; i >= 0; i--) {
    const d = denyFx[i];
    const age = now - d.t;
    if (age > 600) { denyFx.splice(i, 1); continue; }
    const a = 1 - age / 600;
    const px = d.tx * TILE, py = d.ty * TILE;
    ctx.strokeStyle = `rgba(230,30,30,${(a).toFixed(3)})`;
    ctx.lineWidth = 4;
    ctx.lineCap = "round";
    const m = 7, sp = 32 - m;
    ctx.beginPath();
    ctx.moveTo(px + m, py + m); ctx.lineTo(px + sp, py + sp);
    ctx.moveTo(px + sp, py + m); ctx.lineTo(px + m, py + sp);
    ctx.stroke();
  }
}

/* --------------------- render: qoyulmuş qapı bloku ------------------------- */
function drawDoorPlaced(px, py, tx, ty, now) {
  const attr = S.doorAttrs.get(tx + "," + ty);
  // çərçivə
  ctx.fillStyle = "#7a5024";
  ctx.fillRect(px + 2, py + 1, TILE - 4, TILE - 2);
  ctx.fillStyle = "#a06a30";
  ctx.fillRect(px + 4, py + 3, TILE - 8, TILE - 6);
  // panellər
  ctx.strokeStyle = "rgba(0,0,0,0.45)";
  ctx.lineWidth = 1;
  for (let i = 1; i < 3; i++) {
    ctx.beginPath();
    ctx.moveTo(px + 4, py + 3 + i * 8); ctx.lineTo(px + TILE - 4, py + 3 + i * 8);
    ctx.stroke();
  }
  // dəstək (pul)
  ctx.fillStyle = "#e8c34a";
  ctx.beginPath();
  ctx.arc(px + TILE - 9, py + 16, 2.5, 0, Math.PI * 2);
  ctx.fill();
  // şifrə işarəsi
  if (attr && attr.hasPass) {
    ctx.font = "700 10px system-ui";
    ctx.textAlign = "center";
    ctx.fillStyle = "#fff";
    ctx.strokeStyle = "rgba(0,0,0,0.8)";
    ctx.lineWidth = 2.5;
    ctx.strokeText("🔒", px + 16, py + 12);
    ctx.fillText("🔒", px + 16, py + 12);
  }
  // hədəf etiketi
  if (attr && attr.target) {
    ctx.font = "700 9px ui-monospace, monospace";
    ctx.textAlign = "center";
    ctx.fillStyle = "#fff";
    ctx.strokeStyle = "rgba(0,0,0,0.85)";
    ctx.lineWidth = 2.5;
    ctx.strokeText(attr.target, px + 16, py + 42);
    ctx.fillText(attr.target, px + 16, py + 42);
  }
}

/* ------------------------- gems vizual dərəcələr --------------------------- */
function gemTierColor(count) {
  if (count >= 100) return "#b06fd8"; // bənövşəyi
  if (count >= 50) return "#4cc793";  // yaşıl
  if (count >= 10) return "#e8483c";  // qırmızı
  if (count >= 5) return "#4a90d9";   // göy
  return "#f0d44a";                   // sarı
}

/* ===========================================================================
   PART 5 (protokol v5): anti-bot captcha, RBAC badge-lər, client hash,
   XOR yaddaş qoruması, maintenance ekranı
   =========================================================================== */

/* ------------------------- RBAC: rəng + badge ------------------------------ */
function roleBadge(role) { return roleMeta(role).badge; }
function roleColor(role) { return roleMeta(role).color; }

function drawRoleBadge(x, y, role) {
  const m = roleMeta(role);
  if (!m.badge) return;
  ctx.font = "700 11px system-ui, sans-serif";
  ctx.textAlign = "center";
  ctx.strokeStyle = "rgba(0,0,0,0.85)";
  ctx.lineWidth = 2.5;
  ctx.strokeText(m.badge, x, y);
  ctx.fillStyle = m.color;
  ctx.fillText(m.badge, x, y);
}

/* drawCube çağırışlarında remote oyunçular üçün badge çək:
   (mövcud drawCube adı parametrini işlədir; overlay ayrıca çəkilir) */

/* ---------------- XOR yaddaş qoruması (TDD §2, memory protection) ----------
   Kritik dəyərlər (gems sayı, koordinatlar) yaddaşda XOR açarı ilə
   şifrələnir — Cheat Engine sadə dəyər axtarışı ilə tapa bilmir. */
class SecMem {
  constructor() { this.k = (Math.random() * 0xffffffff) >>> 0; this.v = 0; }
  set(x) { this.v = (x ^ this.k) | 0; }
  get() { return this.v ^ this.k; }
}
const secGems = new SecMem();   // inventar gems sayının şifrəli nüsxəsi
const secX = new SecMem();      // öz koordinatlarının şifrəli nüsxəsi
const secY = new SecMem();
function syncSecMem() {
  secGems.set(S.inv.get(10) || 0);
  secX.set(Math.round(S.me.x));
  secY.set(Math.round(S.me.y));
}
// anti-cheat öz yoxlaması: HUD həmişə ŞİFRƏLİ nüsxədən oxuyur
function secureGems() { return secGems.get(); }

/* ------------------- Client bütövlük hash-i (TDD §2) ---------------------- */
async function sendClientIntegrityHash() {
  try {
    // öz klient kodunun SHA-256 hash-i — server CLIENT_HASH="auto" ilə
    // göndərdiyi client.js hash-i ilə müqayisə edir
    const src = await (await fetch("/client.js", { cache: "no-store" })).text();
    const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(src));
    const hash = [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("");
    send(new W(C2S.CLIENT_HASH).u32(S.sessionID).str(hash).pkt());
  } catch (e) {
    console.warn("client hash göndərilə bilmədi:", e);
  }
}

/* --------------------------- Captcha modalı (TDD §1) ---------------------- */
let captchaTimer = null;
function showCaptchaModal(code, reason, secs) {
  hideModal();
  const reasonTxt = reason === 1
    ? "30 dəqiqədir eyni xanada fəaliyyət (auto-farm şübhəsi)"
    : "vurğu intervaları bot-a uyğundur (auto-clicker şübhəsi)";
  showModal("🤖 BOT YOXLAMASI", `
    <div class="modal-body">
      <p class="cap-reason">${esc(reasonTxt)}</p>
      <div class="cap-tree"><canvas id="capCanvas" width="220" height="120"></canvas></div>
      <p class="modal-hint">Ağacın üstündə yazılan <b>3 rəqəmli kodu</b> daxil edin.
      <span id="capCount"></span> saniyə qalıb — cavab verilməsə oyunçunu atılacaq.</p>
      <label>Kod <input id="capInput" maxlength="3" inputmode="numeric" autocomplete="off" autofocus></label>
    </div>`, [
    { label: "Təsdiqlə", cls: "primary", fn: () => {
        const v = $("capInput").value.trim();
        if (v) send(new W(C2S.CAPTCHA_ANSWER).u32(S.sessionID).str(v).pkt());
        // düzgün/düzgün olmaz cavabı serverdən gəlir; yanlışsa modal yenidən göstəriləcək
      } },
  ]);
  drawCaptchaTree(code);
  const el = $("capInput");
  if (el) { el.focus(); el.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter") { ev.preventDefault(); $("modal").querySelector("[data-modal-btn]").click(); }
  }); }
  let left = secs || 60;
  const cnt = $("capCount");
  if (cnt) cnt.textContent = String(left);
  clearInterval(captchaTimer);
  captchaTimer = setInterval(() => {
    left--;
    if (cnt) cnt.textContent = String(Math.max(0, left));
    if (left <= 0) clearInterval(captchaTimer);
  }, 1000);
}

function drawCaptchaTree(code) {
  const cv = $("capCanvas");
  if (!cv) return;
  const c = cv.getContext("2d");
  // göy səma + çəmən
  const sky = c.createLinearGradient(0, 0, 0, 120);
  sky.addColorStop(0, "#8ec9f5"); sky.addColorStop(1, "#d9edf9");
  c.fillStyle = sky; c.fillRect(0, 0, 220, 120);
  c.fillStyle = "#7fb069"; c.fillRect(0, 100, 220, 20);
  // gövdə
  c.fillStyle = "#7a5024"; c.fillRect(100, 62, 20, 40);
  // yarpaq kütləsi
  c.fillStyle = "#3f8f4f";
  c.beginPath(); c.arc(110, 45, 34, 0, Math.PI * 2); c.fill();
  c.fillStyle = "#57b069";
  c.beginPath(); c.arc(95, 38, 20, 0, Math.PI * 2); c.fill();
  c.beginPath(); c.arc(128, 40, 18, 0, Math.PI * 2); c.fill();
  // kod — ağacın üstündə (hər renderdə kiçik fərqli yerləşdirmə → OCR-i çətinləşdirir)
  const ox = 86 + (parseInt(code, 10) % 12), oy = 14 + (parseInt(code, 10) % 5);
  c.save();
  c.translate(ox + 24, oy + 12);
  c.rotate(-0.06 + (parseInt(code, 10) % 7) * 0.01);
  c.font = "900 26px ui-monospace, monospace";
  c.textAlign = "center";
  c.strokeStyle = "rgba(20,60,25,0.9)"; c.lineWidth = 4;
  c.strokeText(code, 0, 0);
  c.fillStyle = "#f5f5dc";
  c.fillText(code, 0, 0);
  c.restore();
}

/* --------------------------- Maintenance ekranı ---------------------------- */
function checkMaintenanceBanner() {
  const m = localStorage.getItem("gt_maintenance");
  if (m) {
    localStorage.removeItem("gt_maintenance");
    loginStatus("🛠 " + m, true);
  }
  const mod = localStorage.getItem("gt_modified");
  if (mod) {
    localStorage.removeItem("gt_modified");
    loginStatus("⛔ " + mod, true);
  }
}
setInterval(checkMaintenanceBanner, 1000);
