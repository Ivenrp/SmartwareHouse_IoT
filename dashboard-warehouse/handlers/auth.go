package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"smart-warehouse-backend/auth"
	"smart-warehouse-backend/db"
	"smart-warehouse-backend/models"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type ctxKey struct{}

// CurrentUser mengambil user yang sudah lolos middleware dari context request (nil jika tidak ada).
func CurrentUser(r *http.Request) *models.User {
	u, _ := r.Context().Value(ctxKey{}).(*models.User)
	return u
}

// requireRoles memverifikasi token Bearer, memuat user dari database (jadi akun yang
// dinonaktifkan/dihapus atau diubah rolenya langsung berlaku), lalu mengecek role.
func (h *APIHandler) requireRoles(next http.HandlerFunc, roles ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		parts := strings.Fields(authHeader)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Silakan login terlebih dahulu")
			return
		}
		claims, err := auth.ParseToken(h.cfg.JWTSecret, parts[1])
		if err != nil {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Sesi tidak valid atau sudah berakhir, silakan login ulang")
			return
		}
		user, err := db.GetUserByID(claims.UserID)
		if err != nil {
			dbError(w, err)
			return
		}
		if user == nil || !user.IsActive {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Akun tidak ditemukan atau dinonaktifkan")
			return
		}
		if claims.Ver != user.TokenVersion { // password sudah diganti sejak token ini dibuat
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Sesi tidak valid atau sudah berakhir, silakan login ulang")
			return
		}
		allowed := false
		for _, role := range roles {
			if user.Role == role {
				allowed = true
				break
			}
		}
		if !allowed {
			writeError(w, http.StatusForbidden, "FORBIDDEN", "Akun Anda tidak memiliki akses ke fitur ini")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, user)))
	}
}

// Middleware 1: admin DAN staff (fitur QR: generate & scan).
func (h *APIHandler) StaffAccess(next http.HandlerFunc) http.HandlerFunc {
	return h.requireRoles(next, auth.RoleAdmin, auth.RoleStaff)
}

// Middleware 2: hanya admin (dashboard, kendali lift, stok, alarm, pengaturan, akun).
func (h *APIHandler) AdminOnly(next http.HandlerFunc) http.HandlerFunc {
	return h.requireRoles(next, auth.RoleAdmin)
}

// ---------------------------------------------------------------- login

// Pembatas percobaan login: 5 kali gagal per (IP, username) -> dikunci 1 menit.
type loginLimiter struct {
	mu    sync.Mutex
	fails map[string]*failInfo
}
type failInfo struct {
	count int
	until time.Time
}

var limiter = &loginLimiter{fails: map[string]*failInfo{}}

func (l *loginLimiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.fails[key]
	return f != nil && time.Now().Before(f.until)
}
func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) > 5000 { // cegah map membengkak oleh serangan
		now := time.Now()
		for k, v := range l.fails {
			if now.After(v.until) {
				delete(l.fails, k)
			}
		}
	}
	f := l.fails[key]
	if f == nil {
		f = &failInfo{}
		l.fails[key] = f
	}
	f.count++
	if f.count >= 5 {
		f.count = 0
		f.until = time.Now().Add(time.Minute)
	}
}
func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}

// clientIP: di belakang reverse proxy (Nginx/Caddy/PaaS) set TRUST_PROXY=true agar IP asli
// klien dibaca dari X-Forwarded-For; kalau tidak, semua klien tampak satu IP dan saling mengunci.
// Yang dipakai entri TERAKHIR: itu yang ditambahkan proxy kita. Entri pertama bisa dipalsukan
// klien (menambah header sendiri) sehingga pembatas login bisa dilewati.
func clientIP(r *http.Request) string {
	if os.Getenv("TRUST_PROXY") == "true" {
		if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
			parts := strings.Split(xf, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// hash palsu agar waktu respons sama baik user ada maupun tidak
var dummyHash, _ = auth.HashPassword("dummy-password-for-timing")

// POST /api/v1/auth/login   {"username":"...","password":"..."}  (publik)
func (h *APIHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req models.LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Gagal memproses payload request")
		return
	}
	req.Username = strings.ToLower(strings.TrimSpace(req.Username))
	if req.Username == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "REQUIRED_FIELDS", "Username dan password wajib diisi")
		return
	}
	key := clientIP(r) + "|" + req.Username
	if limiter.blocked(key) {
		writeError(w, http.StatusTooManyRequests, "TOO_MANY_ATTEMPTS", "Terlalu banyak percobaan login. Coba lagi sekitar 1 menit.")
		return
	}

	user, err := db.GetUserByUsername(req.Username)
	if err != nil {
		dbError(w, err)
		return
	}
	hash := dummyHash
	if user != nil {
		hash = user.PasswordHash
	}
	ok := auth.CheckPassword(req.Password, hash)
	if user == nil || !ok || !user.IsActive {
		limiter.fail(key)
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Username atau password salah")
		return
	}
	limiter.reset(key)
	db.TouchLastLogin(user.ID)
	if auth.NeedsRehash(user.PasswordHash) { // upgrade hash lama ke iterasi terbaru
		if err := db.RehashPassword(user.ID, req.Password); err != nil {
			log.Printf("[Auth] gagal upgrade hash user=%s: %v", user.Username, err)
		}
	}

	token, exp := h.issueToken(user)
	writeSuccess(w, map[string]interface{}{
		"token":      token,
		"expires_at": exp.Format(time.RFC3339),
		"user":       user,
	})
}

func (h *APIHandler) issueToken(user *models.User) (string, time.Time) {
	ttl := time.Duration(h.cfg.TokenTTLHours) * time.Hour
	return auth.IssueToken(h.cfg.JWTSecret, auth.Claims{UserID: user.ID, Username: user.Username, Role: user.Role, Ver: user.TokenVersion}, ttl)
}

// GET /api/v1/auth/me
func (h *APIHandler) Me(w http.ResponseWriter, r *http.Request) {
	writeSuccess(w, CurrentUser(r))
}

// POST /api/v1/auth/password   {"old_password":"...","new_password":"..."}
func (h *APIHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	var req models.ChangePasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Gagal memproses payload request")
		return
	}
	if len(req.NewPassword) < minPasswordLen || len(req.NewPassword) > maxPasswordLen {
		writeError(w, http.StatusBadRequest, "WEAK_PASSWORD", fmt.Sprintf("Password baru %d-%d karakter", minPasswordLen, maxPasswordLen))
		return
	}
	user := CurrentUser(r)
	if !auth.CheckPassword(req.OldPassword, user.PasswordHash) {
		writeError(w, http.StatusBadRequest, "WRONG_PASSWORD", "Password lama salah")
		return
	}
	if req.NewPassword == req.OldPassword {
		writeError(w, http.StatusBadRequest, "SAME_PASSWORD", "Password baru harus berbeda dari password lama")
		return
	}
	if err := db.UpdateUserPassword(user.ID, req.NewPassword); err != nil {
		dbError(w, err)
		return
	}
	// Semua token lama (termasuk sesi ini) kini tidak berlaku; kirim token baru untuk sesi ini.
	fresh, err := db.GetUserByID(user.ID)
	if err != nil || fresh == nil {
		writeSuccess(w, map[string]string{"result": "PASSWORD_UPDATED"})
		return
	}
	token, exp := h.issueToken(fresh)
	writeSuccess(w, map[string]string{"result": "PASSWORD_UPDATED", "token": token, "expires_at": exp.Format(time.RFC3339)})
}

// ---------------------------------------------------------------- manajemen akun (admin)

// GET /api/v1/users
func (h *APIHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := db.ListUsers()
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, users)
}

// POST /api/v1/users
func (h *APIHandler) CreateUser(w http.ResponseWriter, r *http.Request) {
	var req models.CreateUserRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Gagal memproses payload request")
		return
	}
	req.Username = strings.ToLower(strings.TrimSpace(req.Username))
	req.FullName = strings.TrimSpace(req.FullName)
	if !validUsername(req.Username) {
		writeError(w, http.StatusBadRequest, "INVALID_USERNAME", "Username 3-50 karakter: huruf kecil, angka, titik, minus, garis bawah")
		return
	}
	if utf8.RuneCountInString(req.FullName) > 100 {
		writeError(w, http.StatusBadRequest, "INVALID_NAME", "Nama lengkap maksimal 100 karakter")
		return
	}
	if len(req.Password) < minPasswordLen || len(req.Password) > maxPasswordLen {
		writeError(w, http.StatusBadRequest, "WEAK_PASSWORD", fmt.Sprintf("Password %d-%d karakter", minPasswordLen, maxPasswordLen))
		return
	}
	if req.Role != auth.RoleAdmin && req.Role != auth.RoleStaff {
		writeError(w, http.StatusBadRequest, "INVALID_ROLE", "Role harus admin atau staff")
		return
	}
	if existing, _ := db.GetUserByUsername(req.Username); existing != nil {
		writeError(w, http.StatusConflict, "USER_EXISTS", "Username sudah dipakai")
		return
	}
	user, err := db.CreateUser(req)
	if isDup(err) { // dua request bersamaan dengan username sama
		writeError(w, http.StatusConflict, "USER_EXISTS", "Username sudah dipakai")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, user)
}

// PATCH /api/v1/users/{id}/active   {"active":true|false}
func (h *APIHandler) SetUserActive(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "ID tidak valid")
		return
	}
	var req struct {
		Active bool `json:"active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Gagal memproses payload request")
		return
	}
	if me := CurrentUser(r); me != nil && me.ID == id && !req.Active {
		writeError(w, http.StatusBadRequest, "SELF_DISABLE", "Anda tidak dapat menonaktifkan akun sendiri")
		return
	}
	if !req.Active {
		if !h.canRemoveAdmin(w, id) {
			return
		}
	}
	if err := db.SetUserActive(id, req.Active); err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, map[string]interface{}{"id": id, "active": req.Active})
}

// DELETE /api/v1/users/{id}
func (h *APIHandler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "ID tidak valid")
		return
	}
	if me := CurrentUser(r); me != nil && me.ID == id {
		writeError(w, http.StatusBadRequest, "SELF_DELETE", "Anda tidak dapat menghapus akun sendiri")
		return
	}
	if !h.canRemoveAdmin(w, id) {
		return
	}
	if err := db.DeleteUser(id); err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, map[string]string{"result": "DELETED"})
}

// canRemoveAdmin menolak menonaktifkan/menghapus admin aktif terakhir.
func (h *APIHandler) canRemoveAdmin(w http.ResponseWriter, id int64) bool {
	target, err := db.GetUserByID(id)
	if err != nil {
		dbError(w, err)
		return false
	}
	if target == nil {
		writeError(w, http.StatusNotFound, "USER_NOT_FOUND", "Akun tidak ditemukan")
		return false
	}
	if target.Role == auth.RoleAdmin && target.IsActive {
		n, err := db.CountActiveAdmins()
		if err != nil {
			dbError(w, err)
			return false
		}
		if n <= 1 {
			writeError(w, http.StatusBadRequest, "LAST_ADMIN", "Tidak dapat menghapus/menonaktifkan admin aktif terakhir")
			return false
		}
	}
	return true
}
