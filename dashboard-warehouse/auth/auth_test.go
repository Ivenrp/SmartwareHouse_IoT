package auth

import (
	"fmt"
	"testing"
	"time"
)

func TestPasswordHashAndCheck(t *testing.T) {
	h, err := HashPassword("rahasia123")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword("rahasia123", h) {
		t.Fatal("password benar harus lolos")
	}
	if CheckPassword("salah", h) {
		t.Fatal("password salah harus ditolak")
	}
	if CheckPassword("rahasia123", "bukan-hash") {
		t.Fatal("hash rusak harus ditolak")
	}
	h2, _ := HashPassword("rahasia123")
	if h == h2 {
		t.Fatal("salt harus acak: dua hash dari password sama tidak boleh identik")
	}
}

func TestTokenRoundTrip(t *testing.T) {
	secret := "test-secret"
	tok, _ := IssueToken(secret, Claims{UserID: 7, Username: "staff", Role: RoleStaff}, time.Hour)
	c, err := ParseToken(secret, tok)
	if err != nil {
		t.Fatal(err)
	}
	if c.UserID != 7 || c.Username != "staff" || c.Role != RoleStaff {
		t.Fatalf("claims tidak cocok: %+v", c)
	}
}

func TestTokenRejected(t *testing.T) {
	secret := "test-secret"
	tok, _ := IssueToken(secret, Claims{UserID: 1, Username: "admin", Role: RoleAdmin}, time.Hour)

	if _, err := ParseToken("secret-lain", tok); err == nil {
		t.Fatal("secret berbeda harus ditolak")
	}
	if _, err := ParseToken(secret, tok+"x"); err == nil {
		t.Fatal("tanda tangan diubah harus ditolak")
	}
	if _, err := ParseToken(secret, "sampah"); err == nil {
		t.Fatal("token sembarang harus ditolak")
	}
	expired, _ := IssueToken(secret, Claims{UserID: 1, Role: RoleAdmin}, -time.Minute)
	if _, err := ParseToken(secret, expired); err != ErrExpiredToken {
		t.Fatalf("token kedaluwarsa harus ErrExpiredToken, dapat %v", err)
	}
}

// Vektor uji standar PBKDF2-HMAC-SHA256 (P="password", S="salt"), dicocokkan dengan
// implementasi referensi (Python hashlib.pbkdf2_hmac). Test round-trip saja tidak cukup:
// implementasi yang salah tetap lolos round-trip.
func TestPBKDF2KnownAnswer(t *testing.T) {
	cases := []struct {
		iter int
		want string
	}{
		{1, "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b"},
		{2, "ae4d0c95af6b46d32d0adff928f06dd02a303f8ef3c251dfd6e2d85a95474c43"},
		{4096, "c5e478d59288c841aa530db6845c4c8d962893a001ce4e11a4963873aa98134a"},
	}
	for _, c := range cases {
		got := fmt.Sprintf("%x", pbkdf2SHA256([]byte("password"), []byte("salt"), c.iter, 32))
		if got != c.want {
			t.Fatalf("iter=%d: dapat %s, harusnya %s", c.iter, got, c.want)
		}
	}
}

func TestNeedsRehash(t *testing.T) {
	old := "pbkdf2$120000$c2FsdA$aGFzaA"
	if !NeedsRehash(old) {
		t.Fatal("hash 120000 iterasi harus di-upgrade")
	}
	h, _ := HashPassword("x")
	if NeedsRehash(h) {
		t.Fatal("hash baru tidak perlu di-upgrade")
	}
	if NeedsRehash("bukan-hash") {
		t.Fatal("string rusak bukan urusan rehash")
	}
}

func TestTokenKeepsVersion(t *testing.T) {
	tok, _ := IssueToken("s", Claims{UserID: 1, Role: RoleAdmin, Ver: 3}, time.Hour)
	c, err := ParseToken("s", tok)
	if err != nil || c.Ver != 3 {
		t.Fatalf("ver harus terbawa di token: %+v %v", c, err)
	}
}
