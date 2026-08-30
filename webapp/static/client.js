/* =============================================================================
   GT CORE — Part 1 web test client
   -----------------------------------------------------------------------------
   Bu klient yalnız "ekran və klaviatura"dır (TDD §1):
     - serverə yalnız HƏRƏKƏT NİYYƏTİ (input mask) göndərir,
     - heç vaxt "mən bu koordinatdayam" demir (belə paket protocolda yoxdur),
     - bütün göstərilən mövqelər server snapshotlarının nəticəsidir.
   Klient tərəfdə client-side prediction + server reconciliation işləyir.
   ============================================================================= */
"use strict";

/* ------------------------------ protocol ---------------------------------- */
const C2S = { LOGIN: 0x01, INPUT: 0x02, PING: 0x03, PUNCH: 0x04, LOGOUT: 0x05 };
const S2C = { LOGIN_OK: 0x81, LOGIN_FAIL: 0x82, SNAPSHOT: 0x83, PONG: 0x84, BLOCK: 0x85, KICK: 0x86, WORLD: 0x87 };
const INPUT = { LEFT: 1, RIGHT: 2, JUMP: 4, DOWN: 8 };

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

/* ------------------------------ world ------------------------------------- */
class GameWorld {
  constructor(w, h, tiles) { this.w = w; this.h = h; this.tiles = tiles; }
  tile(tx, ty) {
    if (tx < 0 || ty < 0 || tx >= this.w || ty >= this.h) return 0;
    return this.tiles[ty * this.w + tx];
  }
  setTile(tx, ty, id) { if (tx >= 0 && ty >= 0 && tx < this.w && ty < this.h) this.tiles[ty * this.w + tx] = id; }
  solidAt(tx, ty) {
    if (tx < 0 || tx >= this.w) return true;
    if (ty >= this.h) return true;
    if (ty < 0) return false;
    return this.tiles[ty * this.w + tx] !== 0;
  }
  solidAtPx(px, py) { return this.solidAt(Math.floor(px / TILE), Math.floor(py / TILE)); }
}

async function inflateWorld(u8) {
  if (!("DecompressionStream" in window)) throw new Error("brauzer DecompressionStream dəstəkləmir");
  const ds = new DecompressionStream("deflate");
  const stream = new Blob([u8]).stream().pipeThrough(ds);
  const buf = new Uint8Array(await new Response(stream).arrayBuffer());
  const w = buf[0] | (buf[1] << 8), h = buf[2] | (buf[3] << 8);
  return new GameWorld(w, h, buf.slice(4));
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

  // block damage (client mirror)
  dmg: new Map(),       // key -> {hits, t}
  pendingBreak: new Map(), // key -> {t, prevId}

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
  send(new W(C2S.LOGIN).u16(1).u8(mode).str(username || S.username).str(secret).str(S.hwid).pkt());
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
      S.dmg.clear(); S.pendingBreak.clear();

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
        S.world = await inflateWorld(r.rest());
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
      const tx = r.u16(), ty = r.u16(), id = r.u8();
      applyBlockUpdate(tx, ty, id);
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

  // --- remote entities ---
  const now = performance.now();
  for (let i = 0; i < n; i++) {
    const id = r.u32(), x = r.i16(), y = r.i16(), state = r.u8();
    let ent = S.remotes.get(id);
    if (!ent) { ent = { buf: [] }; S.remotes.set(id, ent); }
    ent.buf.push({ t: now, x, y, state });
    if (ent.buf.length > 20) ent.buf.shift();
  }
  // stale-ləri sil
  for (const [id, ent] of S.remotes) {
    if (ent.buf.length && now - ent.buf[ent.buf.length - 1].t > 3000) S.remotes.delete(id);
  }
}

function applyBlockUpdate(tx, ty, id) {
  if (!S.world) return;
  const key = tx + "," + ty;
  const prev = S.world.tile(tx, ty);
  S.world.setTile(tx, ty, id);
  if (id === 0) {
    // server qırmağı təsdiqlədi
    S.pendingBreak.delete(key);
    S.dmg.delete(key);
  } else if (prev === 0 && S.pendingBreak.has(key)) {
    // server RƏDD etdi -> blok yerinə qayıdır (prediction rollback)
    S.pendingBreak.delete(key);
    S.dmg.delete(key);
    flashTile(tx, ty);
    S.corrections++;
  } else {
    S.dmg.delete(key);
  }
}

/* ------------------------------ punch ------------------------------------- */
const flashes = new Map(); // key -> time

function flashTile(tx, ty) { flashes.set(tx + "," + ty, performance.now()); }

let lastPunchSent = 0;

function punchTile(tx, ty) {
  if (!S.world || !S.running) return;
  const key = tx + "," + ty;
  const id = S.world.tile(tx, ty);
  if (id !== 1) return; // yalnız torpaq qırılır
  // dürüst klient server cooldown-u (150ms) lokla hörmə edir
  const nowMs = performance.now();
  if (nowMs - lastPunchSent < 180) return;
  lastPunchSent = nowMs;

  // reach (dürüst klient öz tərəfində yoxlayır; "hack" rejimi bunu keçir)
  const cx = tx * TILE + TILE / 2, cy = ty * TILE + TILE / 2;
  const dist = Math.hypot(S.me.x - cx, S.me.y - cy);
  const inReach = dist <= 4.5 * TILE;
  if (!inReach && !S.hacks.punch) return;

  send(new W(C2S.PUNCH).u32(S.sessionID).u32(++S.seq).u16(tx).u16(ty).pkt());

  // client-side prediction: zərbəni dərhal göstər
  const now = performance.now();
  let d = S.dmg.get(key);
  if (!d || now - d.t > 4000) d = { hits: 0, t: 0 };
  d.hits++; d.t = now;
  if (d.hits >= 3) {
    S.world.setTile(tx, ty, 0);
    S.dmg.delete(key);
    S.pendingBreak.set(key, { t: now, prevId: 1 });
  } else {
    S.dmg.set(key, d);
  }
}

function expirePredictions() {
  const now = performance.now();
  for (const [key, pb] of S.pendingBreak) {
    if (now - pb.t > 400) {
      // server təsdiqi gəlmədi -> blok geri gəlir (rollback)
      const [tx, ty] = key.split(",").map(Number);
      S.world.setTile(tx, ty, pb.prevId);
      S.pendingBreak.delete(key);
      S.corrections++;
    }
  }
  for (const [key, d] of S.dmg) {
    if (now - d.t > 4000) S.dmg.delete(key);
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
  ctx.fillStyle = "#ffffff";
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

  // grid (çox zərif)
  ctx.strokeStyle = "#f0f0f0";
  ctx.lineWidth = 1;
  ctx.beginPath();
  for (let tx = tx0; tx <= tx1 + 1; tx++) { ctx.moveTo(tx * TILE, ty0 * TILE); ctx.lineTo(tx * TILE, (ty1 + 1) * TILE); }
  for (let ty = ty0; ty <= ty1 + 1; ty++) { ctx.moveTo(tx0 * TILE, ty * TILE); ctx.lineTo((tx1 + 1) * TILE, ty * TILE); }
  ctx.stroke();

  // bloklar
  for (let ty = ty0; ty <= ty1; ty++) {
    for (let tx = tx0; tx <= tx1; tx++) {
      const id = S.world.tile(tx, ty);
      if (id === 0) continue;
      const px = tx * TILE, py = ty * TILE;
      if (id === 1) {
        ctx.fillStyle = "#c99b62";
        ctx.fillRect(px, py, TILE, TILE);
        ctx.strokeStyle = "#a97e4b";
        ctx.strokeRect(px + 0.5, py + 0.5, TILE - 1, TILE - 1);
        const d = S.dmg.get(tx + "," + ty);
        if (d) drawCracks(px, py, d.hits);
      } else if (id === 2) {
        ctx.fillStyle = "#565656";
        ctx.fillRect(px, py, TILE, TILE);
        ctx.strokeStyle = "#3d3d3d";
        ctx.strokeRect(px + 0.5, py + 0.5, TILE - 1, TILE - 1);
      }
    }
  }

  // rollback flash (qırmızı)
  for (const [key, t] of flashes) {
    if (now - t > 350) { flashes.delete(key); continue; }
    const [tx, ty] = key.split(",").map(Number);
    const a = 1 - (now - t) / 350;
    ctx.fillStyle = `rgba(220,40,40,${(a * 0.55).toFixed(3)})`;
    ctx.fillRect(tx * TILE, ty * TILE, TILE, TILE);
  }

  // remote kublar (100ms interpolyasiya gecikməsi)
  const renderT = now - 100;
  for (const [id, ent] of S.remotes) {
    const pos = interpEntity(ent.buf, renderT);
    if (!pos) continue;
    drawCube(pos.x, pos.y, colorOf(id), pos.state, null);
  }

  // mən
  const myState = 0 | ((S.me.face ? 1 : 0) | (S.me.ground ? 2 : 0) | (Math.abs(S.me.vx) > 1 ? 4 : 0));
  drawCube(S.renderMe.x, S.renderMe.y, "#0b62d6", myState, S.username || "mən");

  ctx.restore();
}

function drawCracks(px, py, hits) {
  ctx.strokeStyle = "rgba(60,35,10,0.75)";
  ctx.lineWidth = 1.5;
  ctx.beginPath();
  if (hits >= 1) { ctx.moveTo(px + 6, py + 4); ctx.lineTo(px + 14, py + 16); ctx.lineTo(px + 10, py + 27); }
  if (hits >= 2) { ctx.moveTo(px + 26, py + 3); ctx.lineTo(px + 19, py + 13); ctx.lineTo(px + 25, py + 26); ctx.moveTo(px + 4, py + 20); ctx.lineTo(px + 13, py + 22); }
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

/* ------------------------------ hud --------------------------------------- */
async function updateHUD() {
  $("hPing").textContent = S.ping < 0 ? "…" : S.ping + " ms";
  $("hSess").textContent = "#" + S.sessionID;
  $("hTick").textContent = S.tick;
  $("hOnline").textContent = String(S.online || "-");
  $("hCorr").textContent = S.corrections;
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
  S.keys[k] = true;
});
addEventListener("keyup", (e) => { S.keys[e.key.toLowerCase()] = false; });
addEventListener("blur", () => { S.keys = {}; });

canvas.addEventListener("mousedown", (e) => {
  if (!S.world || !S.running) return;
  const rect = canvas.getBoundingClientRect();
  const camX = S.renderMe.x - innerWidth / 2;
  const camY = S.renderMe.y - innerHeight / 2;
  const worldPxW = S.world.w * TILE, worldPxH = S.world.h * TILE;
  const cx = Math.max(0, Math.min(camX, worldPxW - innerWidth));
  const cy = Math.max(-200, Math.min(camY, worldPxH - innerHeight));
  const wx = e.clientX - rect.left + cx;
  const wy = e.clientY - rect.top + cy;
  punchTile(Math.floor(wx / TILE), Math.floor(wy / TILE));
});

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
  $("storageInfo").textContent =
    `HWID: ${S.hwid}  ·  protokol: binary (bayt səviyyəsində)  ·  transport: WebSocket`;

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
