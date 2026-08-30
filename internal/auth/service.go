package auth

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/settargt/gtcore/internal/ratelimit"
	"github.com/settargt/gtcore/internal/store"
)

// Result is the outcome of a login attempt.
type Result struct {
	User   store.User
	Token  string
	Expiry time.Time
}

// Params are the Argon2id cost parameters (overridable from config).
type Params struct {
	Time      uint32
	MemoryMB  uint32
	Threads   uint8
}

func (p Params) internal() argonParams {
	return argonParams{time: p.Time, memory: p.MemoryMB * 1024, threads: p.Threads, keyLen: 32}
}

// Manager performs authentication: register, password login and token
// (JWT) login, including HWID ban enforcement and brute-force throttling.
// Argon2 hashing is intentionally CPU heavy, so logins run inside a
// bounded worker pool to keep the packet threads responsive.
type Manager struct {
	users    store.Users
	bans     store.HWIDBans
	signer   *JWTSigner
	log      *slog.Logger
	params   Params
	sem      chan struct{} // bounds concurrent Argon2 computations
	attempts sync.Map      // username -> *ratelimit.Bucket
}

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// NewManager creates the auth manager.
func NewManager(users store.Users, bans store.HWIDBans, signer *JWTSigner, log *slog.Logger, maxArgon2 int, p Params) *Manager {
	if maxArgon2 < 1 {
		maxArgon2 = 1
	}
	if p.Time == 0 || p.MemoryMB == 0 || p.Threads == 0 {
		p = Params{Time: 2, MemoryMB: 64, Threads: 2}
	}
	return &Manager{
		users:  users,
		bans:   bans,
		signer: signer,
		log:    log,
		params: p,
		sem:    make(chan struct{}, maxArgon2),
	}
}

// hashPassword uses the configured cost parameters.
func (m *Manager) hashPassword(pw string) (string, error) {
	return hashWith(pw, m.params.internal())
}

// Login authenticates or registers an account.
//
// mode: protocol.LoginModePassword / LoginModeRegister / LoginModeToken
func (m *Manager) Login(ctx context.Context, mode byte, username, secret, hwid string) (*Result, byte, string) {
	if !usernameRe.MatchString(username) {
		return nil, 7, "istifadəçi adı 3-16 hərf/rəqəm/alt xətt olmalıdır"
	}
	if hwid == "" || len(hwid) > 64 {
		return nil, 6, "cihaz identifikatoru (HWID) tələb olunur"
	}

	// Device ban check happens before any password work: a banned device
	// cannot even attempt to authenticate.
	if reason, banned, err := m.bans.BannedHWID(ctx, hwid); err == nil && banned {
		return nil, 4, "cihaz qadağan edilib: " + reason
	}

	switch mode {
	case 1: // register
		if len(secret) < 6 {
			return nil, 2, "şifrə ən azı 6 simvol olmalıdır"
		}
		m.sem <- struct{}{}
		hash, err := m.hashPassword(secret)
		<-m.sem
		if err != nil {
			m.log.Error("argon2 hash failed", "err", err)
			return nil, 6, "daxili xəta"
		}
		u, err := m.users.CreateUser(ctx, username, hash)
		if err != nil {
			if errors.Is(err, store.ErrUsernameTaken) {
				return nil, 3, "bu ad artıq götürülüb"
			}
			m.log.Error("create user failed", "err", err)
			return nil, 6, "bazaya yazma alınmadı"
		}
		return m.finishLogin(ctx, u, hwid)

	case 0: // password
		b := m.loginBucket(strings.ToLower(username))
		if !b.Take(1) {
			return nil, 8, "çoxlu uğursuz cəhd — bir az gözləyin"
		}
		u, err := m.users.UserByName(ctx, strings.ToLower(username))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// burn some CPU so timing does not reveal whether the user exists
				m.sem <- struct{}{}
				_, _ = m.hashPassword(secret) // timing-safe dummy burn
				<-m.sem
				return nil, 2, "istifadəçi adı və ya şifrə yanlışdır"
			}
			m.log.Error("user lookup failed", "err", err)
			return nil, 6, "baza xətası"
		}
		m.sem <- struct{}{}
		ok, err := VerifyPassword(secret, u.PasswordHash)
		<-m.sem
		if err != nil || !ok {
			return nil, 2, "istifadəçi adı və ya şifrə yanlışdır"
		}
		return m.finishLogin(ctx, u, hwid)

	case 2: // JWT token (reconnect)
		claims, err := m.signer.Verify(secret, hwid)
		if err != nil {
			return nil, 2, "token etibarsızdır və ya vaxtı bitib"
		}
		u, err := m.users.UserByID(ctx, claims.UserID)
		if err != nil {
			return nil, 2, "hesab tapılmadı"
		}
		return m.finishLogin(ctx, u, hwid)
	}
	return nil, 6, "naməlum login modu"
}

// finishLogin touches the account, links the device and issues a fresh JWT.
// Part 5: hesab səviyyəli ban burada yoxlanılır (müddəti bitibsə avtomatik açılır).
func (m *Manager) finishLogin(ctx context.Context, u store.User, hwid string) (*Result, byte, string) {
	if u.BannedUntil != nil {
		if u.BannedUntil.IsZero() || u.BannedUntil.After(time.Now()) {
			until := "qalıcı"
			if !u.BannedUntil.IsZero() {
				until = u.BannedUntil.Format("2006-01-02 15:04")
			}
			return nil, 4, "hesab banlanıb (" + until + "): " + u.BanReason
		}
		// müddət bitib — banı təmizlə (best-effort)
		if ab, ok := m.users.(store.AccountBanner); ok {
			_ = ab.UnbanAccount(ctx, u.ID)
		}
	}
	if err := m.users.TouchLogin(ctx, u.ID, hwid, time.Now()); err != nil {
		m.log.Warn("touch login failed", "err", err, "user", u.Username)
	}
	token, exp, err := m.signer.Issue(u.ID, u.Username, hwid)
	if err != nil {
		m.log.Error("jwt issue failed", "err", err)
		return nil, 6, "token yaradıla bilmədi"
	}
	return &Result{User: u, Token: token, Expiry: exp}, 0, ""
}

// loginBucket returns (creating if needed) the brute-force bucket of a user.
func (m *Manager) loginBucket(username string) *ratelimit.Bucket {
	if v, ok := m.attempts.Load(username); ok {
		return v.(*ratelimit.Bucket)
	}
	b := ratelimit.New(5, 0.05) // 5 attempts burst, 1 new attempt / 20s
	actual, _ := m.attempts.LoadOrStore(username, b)
	// opportunistic cleanup: drop idle buckets so the map stays small
	m.attempts.Range(func(k, v any) bool {
		if v.(*ratelimit.Bucket).Peek() >= 4.99 { // untouched for a long time
			m.attempts.Delete(k)
		}
		return false // continue ranging
	})
	return actual.(*ratelimit.Bucket)
}
