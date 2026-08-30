// Package protocol defines the compact binary wire format shared by the
// game server, the UDP bot client and the web test client.
//
// Design goals (see docs/PROTOCOL.md):
//   - byte-level compactness: no JSON, no text payloads, fixed-width
//     little-endian integers, 1 byte packet ids
//   - every packet fits in a single UDP datagram (< 1400 bytes)
//   - the client can only ever send *intent* (input mask), never a position:
//     there is no "here is my coordinate" packet in the entire protocol,
//     which makes client-side movement spoofing structurally impossible.
package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ---------------------------------------------------------------------------
// Packet ids
// ---------------------------------------------------------------------------

// Client -> Server
const (
	C2SLogin    byte = 0x01 // register / login / token authentication
	C2SInput    byte = 0x02 // 30 Hz movement intent (input mask, NOT position)
	C2SPing     byte = 0x03 // RTT measurement
	C2SPunch    byte = 0x04 // block punch intent (grid coords + layer)
	C2SLogout   byte = 0x05 // graceful disconnect
	C2SPlace    byte = 0x06 // place a block from the inventory (grid coords)
	C2SDropItem byte = 0x07 // throw an item out of the inventory
	// --- Part 4 (TDD §4-§7, protokol v4) ---
	C2SChat        byte = 0x08 // chat mesajı və ya /komanda
	C2STradeReq    byte = 0x09 // ticarət sorğusu (invite / qəbul)
	C2STradeOffer  byte = 0x0A // təklifə item əlavə et / çıxar
	C2STradeAccept byte = 0x0B // mərhələni təsdiqlə (offer / son "DO YOU AGREE?")
	C2STradeCancel byte = 0x0C // ticarəti ləğv et
	C2SLockManage  byte = 0x0D // kilid access list-i idarə et
	C2SDoorSet     byte = 0x0E // qapı atributlarını təyin et (sahibi)
	C2SDoorEnter   byte = 0x0F // qapıdan keç (şifrə ilə)
	C2SSwitchWorld byte = 0x10 // başqa dünyaya keç
	C2SStoreBuy    byte = 0x11 // mağazadan gems ilə satın al
	C2SCompress    byte = 0x12 // WL↔DL↔BGL compress / decompress
	// --- Part 5 ---
	C2SClientHash    byte = 0x13 // klient öz SHA-256 bütövlük hash-ini göndərir
	C2SCaptchaAnswer byte = 0x14 // bot-suspect captcha cavabı
)

// Server -> Client
const (
	S2CLoginOK      byte = 0x81
	S2CLoginFail    byte = 0x82
	S2CSnapshot     byte = 0x83
	S2CPong         byte = 0x84
	S2CBlockUpdate  byte = 0x85
	S2CKick         byte = 0x86
	S2CWorldData    byte = 0x87
	S2CTileDamage   byte = 0x88 // block damage state (cracks) broadcast
	S2CDropSpawn    byte = 0x89 // a floating item appeared
	S2CDropRemove   byte = 0x8A // a floating item was picked up / despawned
	S2CInventory    byte = 0x8B // full inventory state for a player
	S2CPlayerEffect byte = 0x8C // hazard hit / knockback feedback
	S2CPlantUpdate  byte = 0x8D // plant planted / spliced / removed
	S2CNotify       byte = 0x8E // client notification (toast message codes)
	// --- Part 4 (protokol v4) ---
	S2CChat        byte = 0x8F // chat mesajı (lokal / broadcast / sistem)
	S2CTradeInvite byte = 0x90 // sənə ticarət təklif olundu
	S2CTradeState  byte = 0x91 // ticarət pəncərəsinin tam vəziyyəti
	S2CTradeEnd    byte = 0x92 // ticarət bitdi (tamamlandı / ləğv / tərəf çıxdı)
	S2CLockInfo    byte = 0x93 // kilid məlumatı (sahib + access list)
	S2CTileDeny    byte = 0x94 // icazəsiz əməliyyat — qırmızı "punch effect" işarəsi
	S2CDoorInfo    byte = 0x95 // qapı atributları (sahib redaktə üçün / şifrə sorğusu)
	// --- Part 5 ---
	S2CCaptcha byte = 0x96 // bot-suspect: vizual captcha çağırışı
)

// ---------------------------------------------------------------------------
// Shared constants
// ---------------------------------------------------------------------------

// Tile layer constants (same semantics as the game package; duplicated here
// to avoid an import cycle).
const (
	LayerFG      byte = 0
	LayerBG      byte = 1
	LayerOverlay byte = 2
)

const (
	ProtocolVersion uint16 = 5

	MinUsernameLen = 3
	MaxUsernameLen = 16
	MaxPasswordLen = 64
	MaxHWIDLen     = 64
	MaxTokenLen    = 512
	MaxNameLen     = 32 // world names

	// MaxPacketSize keeps every packet inside a single UDP datagram.
	MaxPacketSize = 1400

	// MaxEntitiesPerSnapshot caps the interest-management (AOI) entity list.
	MaxEntitiesPerSnapshot = 60

	// Part 4 hədləri
	MaxChatLen     = 120 // bir chat mesajının maksimum uzunluğu
	MaxAccessNames = 20  // bir kiliddə maksimum access istifadəçisi
	MaxTradeItems  = 10  // bir tərəfin təklifində maksimum fərqli item növü
	MaxDoorIDLen   = 16
	MaxDoorPassLen = 16
)

// Input mask bits (C2SInput).
const (
	InputLeft  byte = 1 << 0
	InputRight byte = 1 << 1
	InputJump  byte = 1 << 2
	InputDown  byte = 1 << 3
)

// Login modes (C2SLogin).
const (
	LoginModePassword byte = 0
	LoginModeRegister byte = 1
	LoginModeToken    byte = 2
)

// Login failure / kick codes.
const (
	FailBadVersion     byte = 1
	FailAuth           byte = 2
	FailUsernameTaken  byte = 3
	FailDeviceBanned   byte = 4
	FailServerFull     byte = 5
	FailProtocol       byte = 6
	FailBadUsername    byte = 7
	FailTooManyAttempt byte = 8
	FailRateLimit      byte = 9
	// --- Part 5 ---
	FailIPLimit        byte = 10 // eyni IP-dən çox hesab (multi-boxing limiti)
	FailMaintenance    byte = 11 // texniki fasilə rejimi — adi oyunçular keçmir
	FailClientModified byte = 12 // klient hash-i uyğun gəlmir (modifikasiya)
)

// Entity state bits (snapshot).
const (
	StateFacingRight byte = 1 << 0
	StateOnGround    byte = 1 << 1
	StateMoving      byte = 1 << 2
	StateDrop        byte = 1 << 7 // entity is a floating item (v3: Extra = 0, item DropSpawn-dan öyrənilir)
)

// PlantUpdate flags (S2CPlantUpdate.Flags bitləri).
const (
	PlantFlagSplice  byte = 1 << 0 // calaq baş verdi → splice vizual effekti
	PlantFlagHarvest byte = 1 << 1 // ağac yığıldı → harvest effekti
)

// Notify codes (S2CNotify.Code) — klient bunları yerli mesajlara çevirir.
const (
	NotifyInvFull        byte = 1 // inventar doludur — item yerində qaldı
	NotifySeedsDontMix   byte = 2 // "These seeds don't mix!"
	NotifyAlreadyGrowing byte = 3 // bu xanada artıq toxum böyüyür
	NotifyNoGround       byte = 4 // altında qati blok yoxdur
	NotifyPlanted        byte = 5 // toxum əkildi
	NotifySpliced        byte = 6 // calaq ugurludur
	NotifyHarvested      byte = 7 // ağac yığıldı
	// --- Part 4 ---
	NotifyLocked         byte = 8  // bu ərazi kilidlidir — icazən yoxdur
	NotifyTradeNoRoom    byte = 9  // tərəfdaşın inventarı doludur
	NotifyBadChat        byte = 10 // chat mesajı rədd edildi (spam / boş)
	NotifyNotEnoughGems  byte = 11 // kifayət qədər gems yoxdur
	NotifyNotEnoughItems byte = 12 // kifayət qədər item yoxdur
	NotifyDoorWrongPass  byte = 13 // qapı şifrəsi yanlışdır
	NotifyWorldFull      byte = 14 // hədəf dünya doludur / mövcud deyil
	// --- Part 5 ---
	NotifyMuted        byte = 15 // siz mute-lənmisiniz — chat qadağası
	NotifyCaptchaWrong byte = 16 // captcha cavabı yanlışdır
	NotifyNoPermission byte = 17 // bu komanda üçün icazəniz yoxdur
)

// Part 4: kilid access idarəsi (C2SLockManage.Action).
const (
	LockAddAccess    byte = 1 // access ver
	LockRemoveAccess byte = 2 // access ləğv et
)

// Part 4: ticarət təklifi əməliyyatı (C2STradeOffer.Action).
const (
	TradeOfferAdd    byte = 0 // təklifə item əlavə et
	TradeOfferRemove byte = 1 // təklifdən item çıxar
	TradeOfferClear  byte = 2 // bütün təklifi təmizlə
)

// Part 4: ticarət təsdiq mərhələləri (C2STradeAccept.Phase / S2CTradeState.Phase).
const (
	TradePhaseOffer byte = 0 // Offer mərhələsi — itemlər dəyişə bilər
	TradePhaseLock  byte = 1 // Lock mərhələsi — itemlər DONMUŞ + "DO YOU AGREE?"
)

// Part 4: ticarət nəticəsi (S2CTradeEnd.Result).
const (
	TradeDone        byte = 0 // uğurla tamamlandı
	TradeCancelled   byte = 1 // tərəflərdən biri ləğv etdi
	TradePartnerLeft byte = 2 // tərəfdaş bağlandı → rollback
	TradeError       byte = 3 // validasiya xətası → rollback
)

// Part 5: istifadəçi rolları (RBAC) — Player/VIP/Moderator/Admin/Developer.
const (
	RolePlayer    byte = 0
	RoleVIP       byte = 1
	RoleModerator byte = 2
	RoleAdmin     byte = 3
	RoleDeveloper byte = 4
)

// RoleName returns the display name of a role.
func RoleName(r byte) string {
	switch r {
	case RoleVIP:
		return "VIP"
	case RoleModerator:
		return "Moderator"
	case RoleAdmin:
		return "Admin"
	case RoleDeveloper:
		return "Developer"
	}
	return "Player"
}

// Part 4: chat mesaj növü (S2CChat.Kind).
const (
	ChatLocal     byte = 0 // eyni dünya, radius daxilində
	ChatBroadcast byte = 1 // /bc — bütün serverə
	ChatSystem    byte = 2 // sistem cavabı (/ping, /find, xətalar)
)

// ErrMalformed is returned when a packet cannot be decoded.
var ErrMalformed = errors.New("protocol: malformed packet")

// ErrBadVersion is returned when the client speaks an unknown protocol.
var ErrBadVersion = errors.New("protocol: unsupported protocol version")

// ---------------------------------------------------------------------------
// Writer
// ---------------------------------------------------------------------------

// Writer builds a packet byte by byte (little-endian).
type Writer struct{ b []byte }

// NewWriter starts a packet with the given packet id.
func NewWriter(id byte) *Writer {
	b := make([]byte, 1, 32)
	b[0] = id
	return &Writer{b: b}
}

func (w *Writer) U8(v byte) *Writer { w.b = append(w.b, v); return w }
func (w *Writer) U16(v uint16) *Writer {
	w.b = binary.LittleEndian.AppendUint16(w.b, v)
	return w
}
func (w *Writer) I16(v int16) *Writer  { return w.U16(uint16(v)) }
func (w *Writer) U32(v uint32) *Writer { w.b = binary.LittleEndian.AppendUint32(w.b, v); return w }
func (w *Writer) I32(v int32) *Writer  { return w.U32(uint32(v)) }
func (w *Writer) U64(v uint64) *Writer { w.b = binary.LittleEndian.AppendUint64(w.b, v); return w }

// Bytes appends raw bytes.
func (w *Writer) Bytes(p []byte) *Writer { w.b = append(w.b, p...); return w }

// Str appends a length-prefixed (u8) UTF-8 string.
func (w *Writer) Str(s string) *Writer {
	if len(s) > 255 {
		s = s[:255]
	}
	w.b = append(w.b, byte(len(s)))
	w.b = append(w.b, s...)
	return w
}

// Packet returns the finished packet.
func (w *Writer) Packet() []byte { return w.b }

// ---------------------------------------------------------------------------
// Reader
// ---------------------------------------------------------------------------

// Reader decodes a packet byte by byte (little-endian), bounds-checked.
type Reader struct {
	b   []byte
	off int
}

// NewReader validates the packet envelope and returns a reader
// positioned *after* the packet id byte.
func NewReader(b []byte) (*Reader, error) {
	if len(b) < 1 {
		return nil, fmt.Errorf("%w: empty packet", ErrMalformed)
	}
	if len(b) > MaxPacketSize {
		return nil, fmt.Errorf("%w: packet too large (%d bytes)", ErrMalformed, len(b))
	}
	return &Reader{b: b, off: 1}, nil
}

// ID returns the packet id.
func (r *Reader) ID() byte { return r.b[0] }

// Remaining returns how many payload bytes are left.
func (r *Reader) Remaining() int { return len(r.b) - r.off }

func (r *Reader) need(n int) error {
	if r.off+n > len(r.b) {
		return fmt.Errorf("%w: need %d bytes, have %d", ErrMalformed, n, len(r.b)-r.off)
	}
	return nil
}

func (r *Reader) U8() (byte, error) {
	if err := r.need(1); err != nil {
		return 0, err
	}
	v := r.b[r.off]
	r.off++
	return v, nil
}

func (r *Reader) U16() (uint16, error) {
	if err := r.need(2); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint16(r.b[r.off:])
	r.off += 2
	return v, nil
}

func (r *Reader) I16() (int16, error) {
	v, err := r.U16()
	return int16(v), err
}

func (r *Reader) U32() (uint32, error) {
	if err := r.need(4); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint32(r.b[r.off:])
	r.off += 4
	return v, nil
}

func (r *Reader) U64() (uint64, error) {
	if err := r.need(8); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint64(r.b[r.off:])
	r.off += 8
	return v, nil
}

// Str reads a length-prefixed (u8) string with a hard maximum.
func (r *Reader) Str(max int) (string, error) {
	n, err := r.U8()
	if err != nil {
		return "", err
	}
	if int(n) > max {
		return "", fmt.Errorf("%w: string longer than %d", ErrMalformed, max)
	}
	if err := r.need(int(n)); err != nil {
		return "", err
	}
	s := string(r.b[r.off : r.off+int(n)])
	r.off += int(n)
	return s, nil
}

// Rest returns all remaining bytes.
func (r *Reader) Rest() []byte { return r.b[r.off:] }

// ---------------------------------------------------------------------------
// Packet structures
// ---------------------------------------------------------------------------

// Login is the first packet a client sends (C2SLogin).
type Login struct {
	Version  uint16
	Mode     byte // LoginMode*
	Username string
	Secret   string // password (mode 0/1) or JWT (mode 2)
	HWID     string // opaque device fingerprint
}

// Encode serializes the login packet.
func (p Login) Encode() []byte {
	w := NewWriter(C2SLogin)
	w.U16(p.Version).U8(p.Mode).Str(p.Username).Str(p.Secret).Str(p.HWID)
	return w.Packet()
}

// DecodeLogin parses a C2SLogin payload.
func DecodeLogin(b []byte) (*Login, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SLogin {
		return nil, fmt.Errorf("%w: expected C2SLogin, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Login{}
	if p.Version, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Mode, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Username, err = r.Str(MaxUsernameLen); err != nil {
		return nil, err
	}
	if p.Secret, err = r.Str(MaxPasswordLen + MaxTokenLen); err != nil {
		return nil, err
	}
	if p.HWID, err = r.Str(MaxHWIDLen); err != nil {
		return nil, err
	}
	return p, nil
}

// Input is the 30 Hz movement intent packet (C2SInput).
type Input struct {
	SessionID uint32 // UDP only; ignored on WebSocket sessions
	Seq       uint32 // monotonically increasing input sequence
	Mask      byte   // Input* bit mask
}

// Encode serializes the input packet.
func (p Input) Encode() []byte {
	return NewWriter(C2SInput).U32(p.SessionID).U32(p.Seq).U8(p.Mask).Packet()
}

// DecodeInput parses a C2SInput payload.
func DecodeInput(b []byte) (*Input, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SInput {
		return nil, fmt.Errorf("%w: expected C2SInput, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Input{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Seq, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Mask, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// Ping is the RTT measurement packet (C2SPing).
type Ping struct {
	SessionID  uint32
	ClientTime uint32 // ms, wraps around
}

// Encode serializes the ping packet.
func (p Ping) Encode() []byte { return NewWriter(C2SPing).U32(p.SessionID).U32(p.ClientTime).Packet() }

// DecodePing parses a C2SPing payload.
func DecodePing(b []byte) (*Ping, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SPing {
		return nil, fmt.Errorf("%w: expected C2SPing, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Ping{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.ClientTime, err = r.U32(); err != nil {
		return nil, err
	}
	return p, nil
}

// Punch is the block punch intent packet (C2SPunch).
type Punch struct {
	SessionID uint32
	Seq       uint32
	TileX     uint16
	TileY     uint16
	Layer     byte // 0=foreground, 1=background, 2=overlay
}

// Encode serializes the punch packet.
func (p Punch) Encode() []byte {
	return NewWriter(C2SPunch).U32(p.SessionID).U32(p.Seq).U16(p.TileX).U16(p.TileY).U8(p.Layer).Packet()
}

// DecodePunch parses a C2SPunch payload.
func DecodePunch(b []byte) (*Punch, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SPunch {
		return nil, fmt.Errorf("%w: expected C2SPunch, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Punch{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Seq, err = r.U32(); err != nil {
		return nil, err
	}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Layer, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// Place is the block placement intent packet (C2SPlace). Grid coordinates
// only — the server re-validates reach, emptiness and inventory. Toxum
// əkiləndə də eyni paket istifadə olunur (server item tipinə görə qərar
// verir: blok → yerə qoyulur, toxum → əkilir/calaq olunur).
type Place struct {
	SessionID uint32
	Seq       uint32
	TileX     uint16
	TileY     uint16
	Layer     byte
	ItemID    uint16
}

// Encode serializes the place packet.
func (p Place) Encode() []byte {
	return NewWriter(C2SPlace).U32(p.SessionID).U32(p.Seq).U16(p.TileX).U16(p.TileY).U8(p.Layer).U16(p.ItemID).Packet()
}

// DecodePlace parses a C2SPlace payload.
func DecodePlace(b []byte) (*Place, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SPlace {
		return nil, fmt.Errorf("%w: expected C2SPlace, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Place{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Seq, err = r.U32(); err != nil {
		return nil, err
	}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Layer, err = r.U8(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	return p, nil
}

// DropItem throws items out of the inventory (C2SDropItem).
type DropItem struct {
	SessionID uint32
	Seq       uint32
	ItemID    uint16
	Count     byte
}

// Encode serializes the drop-item packet.
func (p DropItem) Encode() []byte {
	return NewWriter(C2SDropItem).U32(p.SessionID).U32(p.Seq).U16(p.ItemID).U8(p.Count).Packet()
}

// DecodeDropItem parses a C2SDropItem payload.
func DecodeDropItem(b []byte) (*DropItem, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SDropItem {
		return nil, fmt.Errorf("%w: expected C2SDropItem, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &DropItem{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Seq, err = r.U32(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Count, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// Logout is a graceful disconnect notice (C2SLogout).
type Logout struct{ SessionID uint32 }

// Encode serializes the logout packet.
func (p Logout) Encode() []byte { return NewWriter(C2SLogout).U32(p.SessionID).Packet() }

// DecodeLogout parses a C2SLogout payload.
func DecodeLogout(b []byte) (*Logout, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SLogout {
		return nil, fmt.Errorf("%w: expected C2SLogout, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Logout{}
	p.SessionID, err = r.U32()
	return p, err
}

// LoginOK acknowledges a successful login and carries the world entry data.
type LoginOK struct {
	SessionID     uint32
	PlayerID      uint32 // entity id inside the world
	Token         string // JWT for reconnects
	SpawnX        int16
	SpawnY        int16
	WorldName     string
	WorldW        uint16
	WorldH        uint16
	SimRate       uint16 // server simulation Hz
	SnapshotEvery uint16 // snapshot sent every N sim ticks
	Role          byte   // Part 5: RBAC rolu (badge/rəng üçün)
}

// Encode serializes the login-ok packet.
func (p LoginOK) Encode() []byte {
	w := NewWriter(S2CLoginOK)
	w.U32(p.SessionID).U32(p.PlayerID).Str(p.Token)
	w.I16(p.SpawnX).I16(p.SpawnY)
	w.Str(p.WorldName).U16(p.WorldW).U16(p.WorldH)
	w.U16(p.SimRate).U16(p.SnapshotEvery).U8(p.Role)
	return w.Packet()
}

// LoginFail reports a rejected login.
type LoginFail struct {
	Code byte
	Msg  string
}

// Encode serializes the login-fail packet.
func (p LoginFail) Encode() []byte {
	return NewWriter(S2CLoginFail).U8(p.Code).Str(p.Msg).Packet()
}

// Kick force-disconnects a session.
type Kick struct {
	Code byte
	Msg  string
}

// Encode serializes the kick packet.
func (w Kick) Encode() []byte {
	return NewWriter(S2CKick).U8(w.Code).Str(w.Msg).Packet()
}

// WorldData carries the whole tile grid, zlib-compressed, as a single
// binary blob — exactly the same representation that is persisted in the
// database (see docs/ARCHITECTURE.md, "Binary Blobbing").
type WorldData struct {
	Name string
	W    uint16
	H    uint16
	Zlib []byte
}

// Encode serializes the world-data packet.
func (p WorldData) Encode() []byte {
	w := NewWriter(S2CWorldData)
	w.Str(p.Name).U16(p.W).U16(p.H)
	// length is implied by the remaining bytes
	return w.Bytes(p.Zlib).Packet()
}

// Entity is one remote player or floating item in a snapshot.
type Entity struct {
	ID    uint32
	X     int16
	Y     int16
	State byte
	Extra byte // v2: drop item id; v3+: 0; Part 5 (v5): oyunçu entity-si üçün RBAC rolu
}

// Snapshot is the authoritative world state broadcast (S2CSnapshot).
type Snapshot struct {
	ServerTick   uint32
	LastInputSeq uint32 // last input seq the server has *simulated* for you
	AckX         int16  // your authoritative position (the rubberband anchor)
	AckY         int16
	AckVX        int16
	AckVY        int16
	Entities     []Entity // other players inside your area of interest
}

// Encode serializes the snapshot for a receiving player.
func (p Snapshot) Encode() []byte {
	w := NewWriter(S2CSnapshot)
	w.U32(p.ServerTick).U32(p.LastInputSeq)
	w.I16(p.AckX).I16(p.AckY).I16(p.AckVX).I16(p.AckVY)
	n := len(p.Entities)
	if n > MaxEntitiesPerSnapshot {
		n = MaxEntitiesPerSnapshot
	}
	w.U16(uint16(n))
	for i := 0; i < n; i++ {
		e := &p.Entities[i]
		w.U32(e.ID).I16(e.X).I16(e.Y).U8(e.State).U8(e.Extra)
	}
	return w.Packet()
}

// DecodeSnapshot parses a S2CSnapshot payload.
func DecodeSnapshot(b []byte) (*Snapshot, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CSnapshot {
		return nil, fmt.Errorf("%w: expected S2CSnapshot, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Snapshot{}
	if p.ServerTick, err = r.U32(); err != nil {
		return nil, err
	}
	if p.LastInputSeq, err = r.U32(); err != nil {
		return nil, err
	}
	if p.AckX, err = r.I16(); err != nil {
		return nil, err
	}
	if p.AckY, err = r.I16(); err != nil {
		return nil, err
	}
	if p.AckVX, err = r.I16(); err != nil {
		return nil, err
	}
	if p.AckVY, err = r.I16(); err != nil {
		return nil, err
	}
	n, err := r.U16()
	if err != nil {
		return nil, err
	}
	if int(n) > MaxEntitiesPerSnapshot {
		return nil, fmt.Errorf("%w: too many entities (%d)", ErrMalformed, n)
	}
	if n > 0 {
		p.Entities = make([]Entity, n)
		for i := 0; i < int(n); i++ {
			e := &p.Entities[i]
			if e.ID, err = r.U32(); err != nil {
				return nil, err
			}
			if e.X, err = r.I16(); err != nil {
				return nil, err
			}
			if e.Y, err = r.I16(); err != nil {
				return nil, err
			}
			if e.State, err = r.U8(); err != nil {
				return nil, err
			}
			if e.Extra, err = r.U8(); err != nil {
				return nil, err
			}
		}
	}
	return p, nil
}

// Pong replies to a ping (S2CPong).
type Pong struct {
	ClientTime uint32 // echoed back
	ServerTime uint32 // ms since server start
}

// Encode serializes the pong packet.
func (p Pong) Encode() []byte {
	return NewWriter(S2CPong).U32(p.ClientTime).U32(p.ServerTime).Packet()
}

// BlockUpdate informs clients that a tile changed (break confirm or
// prediction rollback / rejection). Layer: 0=fg, 1=bg, 2=overlay.
type BlockUpdate struct {
	TileX   uint16
	TileY   uint16
	Layer   byte
	BlockID byte
}

// Encode serializes the block-update packet.
func (p BlockUpdate) Encode() []byte {
	return NewWriter(S2CBlockUpdate).U16(p.TileX).U16(p.TileY).U8(p.Layer).U8(p.BlockID).Packet()
}

// DecodeBlockUpdate parses a S2CBlockUpdate payload.
func DecodeBlockUpdate(b []byte) (*BlockUpdate, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CBlockUpdate {
		return nil, fmt.Errorf("%w: expected S2CBlockUpdate, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &BlockUpdate{}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Layer, err = r.U8(); err != nil {
		return nil, err
	}
	if p.BlockID, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// TileDamage broadcasts the damage state of a tile (crack overlay).
// Damage is 0..100 percent; 0 means fully healed (cracks cleared).
type TileDamage struct {
	TileX  uint16
	TileY  uint16
	Layer  byte
	Damage byte // 0-100
}

// Encode serializes the tile-damage packet.
func (p TileDamage) Encode() []byte {
	return NewWriter(S2CTileDamage).U16(p.TileX).U16(p.TileY).U8(p.Layer).U8(p.Damage).Packet()
}

// DropSpawn announces a new floating item in the world.
type DropSpawn struct {
	DropID uint32
	ItemID uint16
	Count  byte
	X      int16
	Y      int16
}

// Encode serializes the drop-spawn packet.
func (p DropSpawn) Encode() []byte {
	return NewWriter(S2CDropSpawn).U32(p.DropID).U16(p.ItemID).U8(p.Count).I16(p.X).I16(p.Y).Packet()
}

// DropRemove announces a floating item vanished (picked up or despawned).
type DropRemove struct {
	DropID uint32
}

// Encode serializes the drop-remove packet.
func (p DropRemove) Encode() []byte {
	return NewWriter(S2CDropRemove).U32(p.DropID).Packet()
}

// Inventory is the full inventory state of the receiving player (v3):
// slot tutumu + dolu slotlar.
type Inventory struct {
	SlotCount byte // ümumi slot sayı (standart 16)
	Slots     []InventorySlot
}

// InventorySlot is one item stack.
type InventorySlot struct {
	ItemID uint16
	Count  uint16
}

// Encode serializes the inventory packet.
func (p Inventory) Encode() []byte {
	w := NewWriter(S2CInventory).U8(p.SlotCount).U8(byte(len(p.Slots)))
	for i := range p.Slots {
		w.U16(p.Slots[i].ItemID).U16(p.Slots[i].Count)
	}
	return w.Packet()
}

// DecodeTileDamage parses an S2CTileDamage payload.
func DecodeTileDamage(b []byte) (*TileDamage, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CTileDamage {
		return nil, fmt.Errorf("%w: expected S2CTileDamage, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TileDamage{}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Layer, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Damage, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// DecodeDropSpawn parses an S2CDropSpawn payload.
func DecodeDropSpawn(b []byte) (*DropSpawn, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CDropSpawn {
		return nil, fmt.Errorf("%w: expected S2CDropSpawn, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &DropSpawn{}
	if p.DropID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Count, err = r.U8(); err != nil {
		return nil, err
	}
	if p.X, err = r.I16(); err != nil {
		return nil, err
	}
	if p.Y, err = r.I16(); err != nil {
		return nil, err
	}
	return p, nil
}

// DecodeDropRemove parses an S2CDropRemove payload.
func DecodeDropRemove(b []byte) (*DropRemove, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CDropRemove {
		return nil, fmt.Errorf("%w: expected S2CDropRemove, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &DropRemove{}
	if p.DropID, err = r.U32(); err != nil {
		return nil, err
	}
	return p, nil
}

// DecodeInventory parses an S2CInventory payload.
func DecodeInventory(b []byte) (*Inventory, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CInventory {
		return nil, fmt.Errorf("%w: expected S2CInventory, got 0x%02x", ErrMalformed, r.ID())
	}
	slotCount, err := r.U8()
	if err != nil {
		return nil, err
	}
	n, err := r.U8()
	if err != nil {
		return nil, err
	}
	p := &Inventory{SlotCount: slotCount, Slots: make([]InventorySlot, 0, n)}
	for i := 0; i < int(n); i++ {
		var slot InventorySlot
		if slot.ItemID, err = r.U16(); err != nil {
			return nil, err
		}
		if slot.Count, err = r.U16(); err != nil {
			return nil, err
		}
		p.Slots = append(p.Slots, slot)
	}
	return p, nil
}

// DecodePlayerEffect parses an S2CPlayerEffect payload.
func DecodePlayerEffect(b []byte) (*PlayerEffect, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CPlayerEffect {
		return nil, fmt.Errorf("%w: expected S2CPlayerEffect, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &PlayerEffect{}
	if p.EntityID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Effect, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Value, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// PlayerEffect is a visual/gameplay effect on a player (hazard hit...).
type PlayerEffect struct {
	EntityID uint32
	Effect   byte // 1 = hazard damage
	Value    byte
}

// Encode serializes the player-effect packet.
func (p PlayerEffect) Encode() []byte {
	return NewWriter(S2CPlayerEffect).U32(p.EntityID).U8(p.Effect).U8(p.Value).Packet()
}

// PlantUpdate announces a plant state change (TDD Part 3 §3/§4).
// ItemID=0 → xanadakı bitki silindi (yığıldı/qırıldı). NowSec server
// vaxtını daşıyır — klient saat fərqini (skew) bununla hesablayır və
// böyümə mərhələsini (NowSec - PlantedAt)/(HarvestAt - PlantedAt) ilə
// ÖZÜ render edir.
type PlantUpdate struct {
	TileX      uint16
	TileY      uint16
	ItemID     uint16 // toxum item id (0 = removed)
	NowSec     uint32 // server vaxtı (unix saniyə)
	HarvestSec uint32 // hazır olacaq vaxt (unix saniyə)
	Flags      byte   // PlantFlagSplice / PlantFlagHarvest
}

// Encode serializes the plant update packet.
func (p PlantUpdate) Encode() []byte {
	return NewWriter(S2CPlantUpdate).U16(p.TileX).U16(p.TileY).U16(p.ItemID).
		U32(p.NowSec).U32(p.HarvestSec).U8(p.Flags).Packet()
}

// DecodePlantUpdate parses an S2CPlantUpdate payload.
func DecodePlantUpdate(b []byte) (*PlantUpdate, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CPlantUpdate {
		return nil, fmt.Errorf("%w: expected S2CPlantUpdate, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &PlantUpdate{}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	if p.NowSec, err = r.U32(); err != nil {
		return nil, err
	}
	if p.HarvestSec, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Flags, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// Notify is a lightweight client notification (toast) code.
type Notify struct {
	Code byte
}

// Encode serializes the notify packet.
func (p Notify) Encode() []byte {
	return NewWriter(S2CNotify).U8(p.Code).Packet()
}

// DecodeNotify parses an S2CNotify payload.
func DecodeNotify(b []byte) (*Notify, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CNotify {
		return nil, fmt.Errorf("%w: expected S2CNotify, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Notify{}
	if p.Code, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// FailMsg returns a human readable message for a failure code.
func FailMsg(code byte) string {
	switch code {
	case FailBadVersion:
		return "protokol versiyasi uyğunsuzdur"
	case FailAuth:
		return "istifadəçi adı və ya şifrə yanlışdır"
	case FailUsernameTaken:
		return "bu istifadəçi adı artıq mövcuddur"
	case FailDeviceBanned:
		return "bu cihaz (HWID) serverdən qadağan edilib"
	case FailServerFull:
		return "server doludur"
	case FailProtocol:
		return "protokol xətası"
	case FailBadUsername:
		return "istifadəçi adı yanlışdır (3-16 hərf/rəqəm)"
	case FailTooManyAttempt:
		return "çoxlu uğursuz cəhd, bir az sonra yenidən cəhd edin"
	case FailRateLimit:
		return "paket limiti aşdı (rate limit)"
	}
	return "naməlum xəta"
}

// ---------------------------------------------------------------------------
// Part 4 paketləri (protokol v4) — kilidlər, trade, chat, qapılar, mağaza
// ---------------------------------------------------------------------------

// Chat — C2S: chat mesajı və ya /komanda (TDD Part 4 §5).
type Chat struct {
	SessionID uint32
	Text      string
}

// Encode serializes the chat packet.
func (p Chat) Encode() []byte {
	return NewWriter(C2SChat).U32(p.SessionID).Str(p.Text).Packet()
}

// DecodeChat parses a C2SChat payload.
func DecodeChat(b []byte) (*Chat, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SChat {
		return nil, fmt.Errorf("%w: expected C2SChat, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Chat{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Text, err = r.Str(MaxChatLen); err != nil {
		return nil, err
	}
	return p, nil
}

// ChatMsg — S2C: çat mesajı (lokal / broadcast / sistem).
type ChatMsg struct {
	EntityID uint32
	Name     string
	Text     string
	Kind     byte // ChatLocal / ChatBroadcast / ChatSystem
	Role     byte // Part 5: göndərənin rolu (badge/rəng üçün; sistem=0)
}

// Encode serializes the S2C chat packet.
func (p ChatMsg) Encode() []byte {
	return NewWriter(S2CChat).U32(p.EntityID).Str(p.Name).Str(p.Text).U8(p.Kind).U8(p.Role).Packet()
}

// DecodeChatMsg parses an S2CChat payload.
func DecodeChatMsg(b []byte) (*ChatMsg, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CChat {
		return nil, fmt.Errorf("%w: expected S2CChat, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &ChatMsg{}
	if p.EntityID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Name, err = r.Str(MaxUsernameLen); err != nil {
		return nil, err
	}
	if p.Text, err = r.Str(MaxChatLen); err != nil {
		return nil, err
	}
	if p.Kind, err = r.U8(); err != nil {
		return nil, err
	}
	// Part 5: son bayt roldur (yalnız varsa oxu — köhnə paketlər üçün 0)
	if r.Remaining() >= 1 {
		if p.Role, err = r.U8(); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// TradeReq — C2S: ticarət təklifi göndər (TDD Part 4 §4).
// Qarşı tərəf onsuz da səni dəvət edibsə → bu paket dəvəti QƏBUL edir.
type TradeReq struct {
	SessionID uint32
	Target    uint32 // hədəf entity id
}

// Encode serializes the trade request packet.
func (p TradeReq) Encode() []byte {
	return NewWriter(C2STradeReq).U32(p.SessionID).U32(p.Target).Packet()
}

// DecodeTradeReq parses a C2STradeReq payload.
func DecodeTradeReq(b []byte) (*TradeReq, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2STradeReq {
		return nil, fmt.Errorf("%w: expected C2STradeReq, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeReq{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Target, err = r.U32(); err != nil {
		return nil, err
	}
	return p, nil
}

// TradeOffer — C2S: təklifi dəyiş (yalnız Offer mərhələsində).
type TradeOffer struct {
	SessionID uint32
	Action    byte // TradeOfferAdd / TradeOfferRemove / TradeOfferClear
	ItemID    uint16
	Count     uint16
}

// Encode serializes the trade offer packet.
func (p TradeOffer) Encode() []byte {
	return NewWriter(C2STradeOffer).U32(p.SessionID).U8(p.Action).U16(p.ItemID).U16(p.Count).Packet()
}

// DecodeTradeOffer parses a C2STradeOffer payload.
func DecodeTradeOffer(b []byte) (*TradeOffer, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2STradeOffer {
		return nil, fmt.Errorf("%w: expected C2STradeOffer, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeOffer{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Action, err = r.U8(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Count, err = r.U16(); err != nil {
		return nil, err
	}
	return p, nil
}

// TradeAccept — C2S: mərhələni təsdiqlə.
// Phase=TradePhaseOffer → Offer təsdiqi (hər ikisi təsdiqləsə Lock mərhələsinə keçir).
// Phase=TradePhaseLock  → son "DO YOU AGREE?" təsdiqi (hər ikisində ATOMİK icra).
type TradeAccept struct {
	SessionID uint32
	Phase     byte
}

// Encode serializes the trade accept packet.
func (p TradeAccept) Encode() []byte {
	return NewWriter(C2STradeAccept).U32(p.SessionID).U8(p.Phase).Packet()
}

// DecodeTradeAccept parses a C2STradeAccept payload.
func DecodeTradeAccept(b []byte) (*TradeAccept, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2STradeAccept {
		return nil, fmt.Errorf("%w: expected C2STradeAccept, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeAccept{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Phase, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// TradeCancel — C2S: ticarəti ləğv et.
type TradeCancel struct {
	SessionID uint32
}

// Encode serializes the trade cancel packet.
func (p TradeCancel) Encode() []byte {
	return NewWriter(C2STradeCancel).U32(p.SessionID).Packet()
}

// DecodeTradeCancel parses a C2STradeCancel payload.
func DecodeTradeCancel(b []byte) (*TradeCancel, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2STradeCancel {
		return nil, fmt.Errorf("%w: expected C2STradeCancel, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeCancel{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	return p, nil
}

// TradeInvite — S2C: sənə ticarət təklifi gəldi (adı göstər, düymələr: Qəbul/Ləğv).
type TradeInvite struct {
	FromEntity uint32
	FromName   string
}

// Encode serializes the trade invite packet.
func (p TradeInvite) Encode() []byte {
	return NewWriter(S2CTradeInvite).U32(p.FromEntity).Str(p.FromName).Packet()
}

// DecodeTradeInvite parses an S2CTradeInvite payload.
func DecodeTradeInvite(b []byte) (*TradeInvite, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CTradeInvite {
		return nil, fmt.Errorf("%w: expected S2CTradeInvite, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeInvite{}
	if p.FromEntity, err = r.U32(); err != nil {
		return nil, err
	}
	if p.FromName, err = r.Str(MaxUsernameLen); err != nil {
		return nil, err
	}
	return p, nil
}

// TradeItem — bir tərəfin təklifindəki bir item növü.
type TradeItem struct {
	ItemID uint16
	Count  uint16
}

// TradeState — S2C: ticarət pəncərəsinin tam vəziyyəti (hər dəyişiklikdə göndərilir).
type TradeState struct {
	Phase        byte // TradePhaseOffer / TradePhaseLock
	PartnerName  string
	YouAccepted  byte
	TheyAccepted byte
	YouItems     []TradeItem
	TheyItems    []TradeItem
}

// Encode serializes the trade state packet.
func (p TradeState) Encode() []byte {
	w := NewWriter(S2CTradeState).U8(p.Phase).Str(p.PartnerName).
		U8(p.YouAccepted).U8(p.TheyAccepted)
	n := len(p.YouItems)
	if n > MaxTradeItems {
		n = MaxTradeItems
	}
	w.U8(byte(n))
	for i := 0; i < n; i++ {
		w.U16(p.YouItems[i].ItemID).U16(p.YouItems[i].Count)
	}
	m := len(p.TheyItems)
	if m > MaxTradeItems {
		m = MaxTradeItems
	}
	w.U8(byte(m))
	for i := 0; i < m; i++ {
		w.U16(p.TheyItems[i].ItemID).U16(p.TheyItems[i].Count)
	}
	return w.Packet()
}

// DecodeTradeState parses an S2CTradeState payload.
func DecodeTradeState(b []byte) (*TradeState, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CTradeState {
		return nil, fmt.Errorf("%w: expected S2CTradeState, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeState{}
	if p.Phase, err = r.U8(); err != nil {
		return nil, err
	}
	if p.PartnerName, err = r.Str(MaxUsernameLen); err != nil {
		return nil, err
	}
	if p.YouAccepted, err = r.U8(); err != nil {
		return nil, err
	}
	if p.TheyAccepted, err = r.U8(); err != nil {
		return nil, err
	}
	n, err := r.U8()
	if err != nil {
		return nil, err
	}
	if n > MaxTradeItems {
		return nil, fmt.Errorf("%w: trade item sayı %d > %d", ErrMalformed, n, MaxTradeItems)
	}
	p.YouItems = make([]TradeItem, n)
	for i := 0; i < int(n); i++ {
		if p.YouItems[i].ItemID, err = r.U16(); err != nil {
			return nil, err
		}
		if p.YouItems[i].Count, err = r.U16(); err != nil {
			return nil, err
		}
	}
	m, err := r.U8()
	if err != nil {
		return nil, err
	}
	if m > MaxTradeItems {
		return nil, fmt.Errorf("%w: trade item sayı %d > %d", ErrMalformed, m, MaxTradeItems)
	}
	p.TheyItems = make([]TradeItem, m)
	for i := 0; i < int(m); i++ {
		if p.TheyItems[i].ItemID, err = r.U16(); err != nil {
			return nil, err
		}
		if p.TheyItems[i].Count, err = r.U16(); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// TradeEnd — S2C: ticarət bitdi.
type TradeEnd struct {
	Result byte // TradeDone / TradeCancelled / TradePartnerLeft / TradeError
}

// Encode serializes the trade end packet.
func (p TradeEnd) Encode() []byte { return NewWriter(S2CTradeEnd).U8(p.Result).Packet() }

// DecodeTradeEnd parses an S2CTradeEnd payload.
func DecodeTradeEnd(b []byte) (*TradeEnd, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CTradeEnd {
		return nil, fmt.Errorf("%w: expected S2CTradeEnd, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TradeEnd{}
	if p.Result, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// LockManage — C2S: kilidin access listini idarə et (yalnız sahib).
type LockManage struct {
	SessionID uint32
	TileX     uint16
	TileY     uint16
	Action    byte // LockAddAccess / LockRemoveAccess
	Username  string
}

// Encode serializes the lock manage packet.
func (p LockManage) Encode() []byte {
	return NewWriter(C2SLockManage).U32(p.SessionID).U16(p.TileX).U16(p.TileY).U8(p.Action).Str(p.Username).Packet()
}

// DecodeLockManage parses a C2SLockManage payload.
func DecodeLockManage(b []byte) (*LockManage, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SLockManage {
		return nil, fmt.Errorf("%w: expected C2SLockManage, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &LockManage{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Action, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Username, err = r.Str(MaxUsernameLen); err != nil {
		return nil, err
	}
	return p, nil
}

// LockInfo — S2C: kilid məlumatı (sahib + access siyahısı; qoyulanda hamıya broadcast).
type LockInfo struct {
	TileX     uint16
	TileY     uint16
	LockItem  uint16 // kilid item id (20 WL, 23 Small, 24 Big, 25 Huge)
	OwnerName string
	Access    []string
}

// Encode serializes the lock info packet.
func (p LockInfo) Encode() []byte {
	w := NewWriter(S2CLockInfo).U16(p.TileX).U16(p.TileY).U16(p.LockItem).Str(p.OwnerName)
	n := len(p.Access)
	if n > MaxAccessNames {
		n = MaxAccessNames
	}
	w.U8(byte(n))
	for i := 0; i < n; i++ {
		w.Str(p.Access[i])
	}
	return w.Packet()
}

// DecodeLockInfo parses an S2CLockInfo payload.
func DecodeLockInfo(b []byte) (*LockInfo, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CLockInfo {
		return nil, fmt.Errorf("%w: expected S2CLockInfo, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &LockInfo{}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.LockItem, err = r.U16(); err != nil {
		return nil, err
	}
	if p.OwnerName, err = r.Str(MaxUsernameLen); err != nil {
		return nil, err
	}
	n, err := r.U8()
	if err != nil {
		return nil, err
	}
	if n > MaxAccessNames {
		return nil, fmt.Errorf("%w: access sayı %d > %d", ErrMalformed, n, MaxAccessNames)
	}
	p.Access = make([]string, n)
	for i := 0; i < int(n); i++ {
		if p.Access[i], err = r.Str(MaxUsernameLen); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// TileDeny — S2C: icazəsiz punch/place rədd edildi → klient qırmızı "punch effect"
// göstərib proqnozu geri alır (TDD Part 4 §1).
type TileDeny struct {
	TileX  uint16
	TileY  uint16
	Reason byte // 0 = locked
}

// Encode serializes the tile deny packet.
func (p TileDeny) Encode() []byte {
	return NewWriter(S2CTileDeny).U16(p.TileX).U16(p.TileY).U8(p.Reason).Packet()
}

// DecodeTileDeny parses an S2CTileDeny payload.
func DecodeTileDeny(b []byte) (*TileDeny, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CTileDeny {
		return nil, fmt.Errorf("%w: expected S2CTileDeny, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &TileDeny{}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Reason, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// DoorSet — C2S: qapı atributlarını təyin et (sahibi/redaktə haqqı olan).
type DoorSet struct {
	SessionID   uint32
	TileX       uint16
	TileY       uint16
	TargetWorld string
	DoorID      string
	Password    string
}

// Encode serializes the door set packet.
func (p DoorSet) Encode() []byte {
	return NewWriter(C2SDoorSet).U32(p.SessionID).U16(p.TileX).U16(p.TileY).
		Str(p.TargetWorld).Str(p.DoorID).Str(p.Password).Packet()
}

// DecodeDoorSet parses a C2SDoorSet payload.
func DecodeDoorSet(b []byte) (*DoorSet, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SDoorSet {
		return nil, fmt.Errorf("%w: expected C2SDoorSet, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &DoorSet{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TargetWorld, err = r.Str(MaxNameLen); err != nil {
		return nil, err
	}
	if p.DoorID, err = r.Str(MaxDoorIDLen); err != nil {
		return nil, err
	}
	if p.Password, err = r.Str(MaxDoorPassLen); err != nil {
		return nil, err
	}
	return p, nil
}

// DoorEnter — C2S: qapıdan keç (şifrəli qapılar üçün Password dolu göndərilir).
type DoorEnter struct {
	SessionID uint32
	TileX     uint16
	TileY     uint16
	Password  string
}

// Encode serializes the door enter packet.
func (p DoorEnter) Encode() []byte {
	return NewWriter(C2SDoorEnter).U32(p.SessionID).U16(p.TileX).U16(p.TileY).Str(p.Password).Packet()
}

// DecodeDoorEnter parses a C2SDoorEnter payload.
func DecodeDoorEnter(b []byte) (*DoorEnter, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SDoorEnter {
		return nil, fmt.Errorf("%w: expected C2SDoorEnter, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &DoorEnter{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Password, err = r.Str(MaxDoorPassLen); err != nil {
		return nil, err
	}
	return p, nil
}

// DoorInfo — S2C: qapı atributları. Qapıya vuranda göndərilir:
// owned=1 → klient redaktə paneli açır; hasPassword=1 və ya target boşdursa → keçid sorğusu.
type DoorInfo struct {
	TileX       uint16
	TileY       uint16
	TargetWorld string
	DoorID      string
	HasPassword byte
	Owned       byte
}

// Encode serializes the door info packet.
func (p DoorInfo) Encode() []byte {
	return NewWriter(S2CDoorInfo).U16(p.TileX).U16(p.TileY).
		Str(p.TargetWorld).Str(p.DoorID).U8(p.HasPassword).U8(p.Owned).Packet()
}

// DecodeDoorInfo parses an S2CDoorInfo payload.
func DecodeDoorInfo(b []byte) (*DoorInfo, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CDoorInfo {
		return nil, fmt.Errorf("%w: expected S2CDoorInfo, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &DoorInfo{}
	if p.TileX, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TileY, err = r.U16(); err != nil {
		return nil, err
	}
	if p.TargetWorld, err = r.Str(MaxNameLen); err != nil {
		return nil, err
	}
	if p.DoorID, err = r.Str(MaxDoorIDLen); err != nil {
		return nil, err
	}
	if p.HasPassword, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Owned, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}

// SwitchWorld — C2S: başqa dünyaya keçmək istəyirəm (TDD Part 4 §6).
type SwitchWorld struct {
	SessionID uint32
	WorldName string
}

// Encode serializes the switch world packet.
func (p SwitchWorld) Encode() []byte {
	return NewWriter(C2SSwitchWorld).U32(p.SessionID).Str(p.WorldName).Packet()
}

// DecodeSwitchWorld parses a C2SSwitchWorld payload.
func DecodeSwitchWorld(b []byte) (*SwitchWorld, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SSwitchWorld {
		return nil, fmt.Errorf("%w: expected C2SSwitchWorld, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &SwitchWorld{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.WorldName, err = r.Str(MaxNameLen); err != nil {
		return nil, err
	}
	return p, nil
}

// StoreBuy — C2S: mağazadan gems ilə satın al (TDD Part 4 §3).
type StoreBuy struct {
	SessionID uint32
	ItemID    uint16
	Count     uint16
}

// Encode serializes the store buy packet.
func (p StoreBuy) Encode() []byte {
	return NewWriter(C2SStoreBuy).U32(p.SessionID).U16(p.ItemID).U16(p.Count).Packet()
}

// DecodeStoreBuy parses a C2SStoreBuy payload.
func DecodeStoreBuy(b []byte) (*StoreBuy, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SStoreBuy {
		return nil, fmt.Errorf("%w: expected C2SStoreBuy, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &StoreBuy{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Count, err = r.U16(); err != nil {
		return nil, err
	}
	return p, nil
}

// Compress — C2S: valyuta compress/decompress (TDD Part 4 §3).
type Compress struct {
	SessionID uint32
	ItemID    uint16 // pack: bu item; unpack: hədəf item (məs. 21 DL aç)
	Action    byte   // 0 = pack (100 WL → 1 DL), 1 = unpack (1 DL → 100 WL)
	Count     uint16 // neçə dəfə (pack: count × 100 WL → count DL)
}

// Encode serializes the compress packet.
func (p Compress) Encode() []byte {
	return NewWriter(C2SCompress).U32(p.SessionID).U16(p.ItemID).U8(p.Action).U16(p.Count).Packet()
}

// DecodeCompress parses a C2SCompress payload.
func DecodeCompress(b []byte) (*Compress, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SCompress {
		return nil, fmt.Errorf("%w: expected C2SCompress, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Compress{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.ItemID, err = r.U16(); err != nil {
		return nil, err
	}
	if p.Action, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Count, err = r.U16(); err != nil {
		return nil, err
	}
	return p, nil
}

// ---------------------------------------------------------------------------
// Part 5 paketləri (protokol v5) — anti-bot, client hash, captcha
// ---------------------------------------------------------------------------

// ClientHash — C2S: klient öz icra faylının / resurslarının SHA-256
// bütövlük hash-ini göndərir (TDD Part 5 §2). Server tərəfdə gözlənilən
// dəyərlə müqayisə olunur; uyğun gəlmirsə bağlantı rədd edilir.
type ClientHash struct {
	SessionID uint32
	Hash      string // 64 hex simvol (SHA-256)
}

// Encode serializes the client hash packet.
func (p ClientHash) Encode() []byte {
	return NewWriter(C2SClientHash).U32(p.SessionID).Str(p.Hash).Packet()
}

// DecodeClientHash parses a C2SClientHash payload.
func DecodeClientHash(b []byte) (*ClientHash, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SClientHash {
		return nil, fmt.Errorf("%w: expected C2SClientHash, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &ClientHash{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Hash, err = r.Str(128); err != nil {
		return nil, err
	}
	return p, nil
}

// CaptchaAnswer — C2S: captcha çağırışına cavab (3 rəqəmli kod).
type CaptchaAnswer struct {
	SessionID uint32
	Code      string
}

// Encode serializes the captcha answer packet.
func (p CaptchaAnswer) Encode() []byte {
	return NewWriter(C2SCaptchaAnswer).U32(p.SessionID).Str(p.Code).Packet()
}

// DecodeCaptchaAnswer parses a C2SCaptchaAnswer payload.
func DecodeCaptchaAnswer(b []byte) (*CaptchaAnswer, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != C2SCaptchaAnswer {
		return nil, fmt.Errorf("%w: expected C2SCaptchaAnswer, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &CaptchaAnswer{}
	if p.SessionID, err = r.U32(); err != nil {
		return nil, err
	}
	if p.Code, err = r.Str(8); err != nil {
		return nil, err
	}
	return p, nil
}

// Captcha — S2C: bot-suspect aşkarlandı → vizual captcha çağırışı.
// Klient kodu "ağacın üstündə" göstərir; Seconds ərzində düzgün cavab
// gəlmədikdə oyunçu serverdən atılır (TDD Part 5 §1).
type Captcha struct {
	Code    string // 3 rəqəmli kod (vizual olaraq göstərilir)
	Reason  byte   // 0 = interval analizi (auto-clicker), 1 = auto-farm
	Seconds byte   // cavab üçün saniyə (standart 60)
}

// Encode serializes the captcha packet.
func (p Captcha) Encode() []byte {
	return NewWriter(S2CCaptcha).Str(p.Code).U8(p.Reason).U8(p.Seconds).Packet()
}

// DecodeCaptcha parses an S2CCaptcha payload.
func DecodeCaptcha(b []byte) (*Captcha, error) {
	r, err := NewReader(b)
	if err != nil {
		return nil, err
	}
	if r.ID() != S2CCaptcha {
		return nil, fmt.Errorf("%w: expected S2CCaptcha, got 0x%02x", ErrMalformed, r.ID())
	}
	p := &Captcha{}
	if p.Code, err = r.Str(8); err != nil {
		return nil, err
	}
	if p.Reason, err = r.U8(); err != nil {
		return nil, err
	}
	if p.Seconds, err = r.U8(); err != nil {
		return nil, err
	}
	return p, nil
}
