// Package auth: hash password (PBKDF2-HMAC-SHA256) dan token login bertanda tangan HMAC-SHA256.
// Hanya memakai library standar Go, jadi tidak perlu dependensi baru di go.mod/vendor.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	RoleAdmin = "admin"
	RoleStaff = "staff"

	pbkdf2Iterations = 600000 // rekomendasi OWASP untuk PBKDF2-HMAC-SHA256
	pbkdf2KeyLen     = 32
	saltLen          = 16
)

var (
	ErrInvalidToken = errors.New("token tidak valid")
	ErrExpiredToken = errors.New("token kedaluwarsa")
)

// ---------------------------------------------------------------- password

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hLen := prf.Size()
	numBlocks := (keyLen + hLen - 1) / hLen

	var buf [4]byte
	dk := make([]byte, 0, numBlocks*hLen)
	u := make([]byte, hLen)
	for block := 1; block <= numBlocks; block++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(buf[:], uint32(block))
		prf.Write(buf[:4])
		dk = prf.Sum(dk)
		t := dk[len(dk)-hLen:]
		copy(u, t)
		for n := 2; n <= iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = u[:0]
			u = prf.Sum(u)
			for x := range u {
				t[x] ^= u[x]
			}
		}
	}
	return dk[:keyLen]
}

// HashPassword menghasilkan string "pbkdf2$<iter>$<salt-b64>$<hash-b64>".
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, pbkdf2KeyLen)
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk)), nil
}

// CheckPassword membandingkan password dengan hash hasil HashPassword (constant-time).
func CheckPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got := pbkdf2SHA256([]byte(password), salt, iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// NeedsRehash true jika hash masih memakai iterasi lebih rendah dari standar sekarang
// (hash lama 120.000 iterasi tetap valid, lalu di-upgrade otomatis saat login berhasil).
func NeedsRehash(encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	return err == nil && iter < pbkdf2Iterations
}

// ---------------------------------------------------------------- token

type Claims struct {
	UserID   int64  `json:"uid"`
	Username string `json:"usr"`
	Role     string `json:"rol"`
	Expires  int64  `json:"exp"` // unix detik
	Ver      int    `json:"ver"` // = users.token_version saat token dibuat
}

func sign(secret []byte, msg string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// NewSecret membuat secret acak 32 byte (dipakai jika JWT_SECRET tidak di-set).
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// IssueToken membuat token "<payload-b64>.<signature-b64>".
func IssueToken(secret string, c Claims, ttl time.Duration) (string, time.Time) {
	exp := time.Now().Add(ttl)
	c.Expires = exp.Unix()
	payload, _ := json.Marshal(c)
	p := base64.RawURLEncoding.EncodeToString(payload)
	return p + "." + sign([]byte(secret), p), exp
}

// ParseToken memverifikasi tanda tangan dan masa berlaku token.
func ParseToken(secret, token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return nil, ErrInvalidToken
	}
	want := sign([]byte(secret), parts[0])
	if !hmac.Equal([]byte(want), []byte(parts[1])) {
		return nil, ErrInvalidToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrInvalidToken
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, ErrInvalidToken
	}
	if time.Now().Unix() >= c.Expires {
		return nil, ErrExpiredToken
	}
	return &c, nil
}
