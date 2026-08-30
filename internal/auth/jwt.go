package auth

import (
	"fmt"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Claims is the JWT payload issued on every successful login.
type Claims struct {
	UserID   int64  `json:"uid"`
	Username string `json:"usr"`
	HWID     string `json:"hwid"`
	jwt.RegisteredClaims
}

// JWTSigner issues and verifies session tokens (HS256).
type JWTSigner struct {
	key []byte
	ttl time.Duration
}

// NewJWTSigner creates a signer. The key must be at least 32 bytes.
func NewJWTSigner(secret string, ttl time.Duration) *JWTSigner {
	return &JWTSigner{key: []byte(secret), ttl: ttl}
}

// Issue returns a signed token for the given user bound to its HWID.
func (s *JWTSigner) Issue(userID int64, username, hwid string) (string, time.Time, error) {
	now := time.Now()
	exp := now.Add(s.ttl)
	claims := &Claims{
		UserID:   userID,
		Username: username,
		HWID:     hwid,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    "gtcore",
			Subject:   strconv.FormatInt(userID, 10),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.key)
	return token, exp, err
}

// Verify validates signature, expiry and issuer, and returns the claims.
// A token issued for device A does not authenticate on device B because the
// HWID claim must match the connecting client's HWID.
func (s *JWTSigner) Verify(token, wantHWID string) (*Claims, error) {
	claims := &Claims{}
	_, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("auth: unexpected signing method %v", t.Header["alg"])
		}
		return s.key, nil
	}, jwt.WithIssuer("gtcore"), jwt.WithExpirationRequired())
	if err != nil {
		return nil, fmt.Errorf("auth: invalid token: %w", err)
	}
	if wantHWID != "" && claims.HWID != wantHWID {
		return nil, fmt.Errorf("auth: token device mismatch (stolen token?)")
	}
	return claims, nil
}
