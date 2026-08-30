package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/settargt/gtcore/internal/ratelimit"
)

func TestArgon2HashAndVerify(t *testing.T) {
	hash, err := HashPassword("parol123")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("PHC formatında olmalıdır: %s", hash)
	}
	ok, err := VerifyPassword("parol123", hash)
	if err != nil || !ok {
		t.Fatalf("düz şifrə təsdiqlənməlidir: %v %v", ok, err)
	}
	ok, err = VerifyPassword("parol124", hash)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("yanlış şifrə rədd edilməlidir")
	}
	// iki dəfə hash → müxtəlif salt
	hash2, _ := HashPassword("parol123")
	if hash == hash2 {
		t.Fatal("salt təsadüfi olmalıdır")
	}
}

func TestJWTIssueAndVerify(t *testing.T) {
	s := NewJWTSigner("test-secret-key-32-bytes-xxxxxxxxx", time.Hour)
	token, exp, err := s.Issue(7, "Settar", "web-abc")
	if err != nil {
		t.Fatal(err)
	}
	if !exp.After(time.Now()) {
		t.Fatal("expiry gələcəkdə olmalıdır")
	}
	claims, err := s.Verify(token, "web-abc")
	if err != nil {
		t.Fatal(err)
	}
	if claims.UserID != 7 || claims.Username != "Settar" {
		t.Fatalf("claims yanlış: %+v", claims)
	}
	// başqa cihazda (stolen token) rədd edilməlidir
	if _, err := s.Verify(token, "web-xyz"); err == nil {
		t.Fatal("başqa HWID-də token işləməməlidir")
	}
	// saxta imza
	bad := NewJWTSigner("another-secret-key-32-bytes-yyyyyyy", time.Hour)
	if _, err := bad.Verify(token, "web-abc"); err == nil {
		t.Fatal("yanlış açar rədd edilməlidir")
	}
}

func TestJWTExpiry(t *testing.T) {
	s := NewJWTSigner("test-secret-key-32-bytes-xxxxxxxxx", -time.Minute)
	token, _, err := s.Issue(1, "u", "h")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(token, "h"); err == nil {
		t.Fatal("vaxtı bitmiş token rədd edilməlidir")
	}
}

func TestRateLimiter(t *testing.T) {
	b := ratelimit.New(5, 1) // 5 burst, 1/san
	for i := 0; i < 5; i++ {
		if !b.Take(1) {
			t.Fatal("ilk 5 paket keçməlidir")
		}
	}
	if b.Take(1) {
		t.Fatal("6-cı paket rədd edilməlidir (burst bitib)")
	}
	time.Sleep(1100 * time.Millisecond)
	if !b.Take(1) {
		t.Fatal("1 saniyədən sonra token doluşur")
	}
}
