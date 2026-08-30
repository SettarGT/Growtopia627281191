package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argonParams are the Argon2id cost parameters.
// m=64MB, t=2, p=2 gives ~100ms on a modest server CPU, which is far too
// slow for bulk password guessing while staying invisible for real logins.
type argonParams struct {
	time    uint32
	memory  uint32 // KiB
	threads uint8
	keyLen  uint32
}

func defaultParams() argonParams {
	return argonParams{time: 2, memory: 64 * 1024, threads: 2, keyLen: 32}
}

// HashPassword hashes a password with a random salt using Argon2id and
// returns the standard PHC string format:
//
//	$argon2id$v=19$m=65536,t=2,p=2$<salt-b64>$<hash-b64>
func HashPassword(password string) (string, error) {
	return hashWith(password, defaultParams())
}

func hashWith(password string, p argonParams) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: salt generation failed: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, p.keyLen)
	return fmt.Sprintf(
		"$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.memory, p.time, p.threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword checks a password against a stored PHC hash using a
// constant-time comparison.
func VerifyPassword(password, phc string) (bool, error) {
	p, salt, want, err := parsePHC(phc)
	if err != nil {
		return false, err
	}
	got := argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, p.keyLen)
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

func parsePHC(phc string) (p argonParams, salt, hash []byte, err error) {
	parts := strings.Split(phc, "$")
	// ["", "argon2id", "v=19", "m=...,t=...,p=...", "salt", "hash"]
	if len(parts) != 6 || parts[1] != "argon2id" {
		return p, nil, nil, fmt.Errorf("auth: invalid hash format")
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return p, nil, nil, fmt.Errorf("auth: unsupported argon2 version")
	}
	fields := strings.Split(parts[3], ",")
	if len(fields) != 3 {
		return p, nil, nil, fmt.Errorf("auth: invalid argon2 parameters")
	}
	for _, f := range fields {
		var name rune
		var value int
		if _, err := fmt.Sscanf(f, "%c=%d", &name, &value); err != nil {
			return p, nil, nil, fmt.Errorf("auth: invalid argon2 parameter %q", f)
		}
		switch name {
		case 'm':
			p.memory = uint32(value)
		case 't':
			p.time = uint32(value)
		case 'p':
			p.threads = uint8(value)
		default:
			return p, nil, nil, fmt.Errorf("auth: unknown argon2 parameter %q", f)
		}
	}
	if salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil {
		return p, nil, nil, fmt.Errorf("auth: invalid salt encoding")
	}
	if hash, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil {
		return p, nil, nil, fmt.Errorf("auth: invalid hash encoding")
	}
	p.keyLen = uint32(len(hash))
	if p.memory < 1024 || p.time < 1 || p.threads < 1 {
		return p, nil, nil, fmt.Errorf("auth: unsafe argon2 parameters")
	}
	return p, salt, hash, nil
}
