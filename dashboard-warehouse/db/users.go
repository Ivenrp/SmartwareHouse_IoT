package db

import (
	"database/sql"
	"fmt"
	"log"
	"smart-warehouse-backend/auth"
	"smart-warehouse-backend/models"
	"strings"
)

// EnsureUsersTable membuat tabel users bila belum ada. Tidak menyentuh tabel lain,
// jadi aman dijalankan di database yang sudah berisi data.
func EnsureUsersTable() error {
	_, err := DB.Exec(`CREATE TABLE IF NOT EXISTS users (
		id            BIGINT AUTO_INCREMENT PRIMARY KEY,
		username      VARCHAR(50)  NOT NULL,
		full_name     VARCHAR(100) NOT NULL DEFAULT '',
		password_hash VARCHAR(255) NOT NULL,
		role          VARCHAR(10)  NOT NULL DEFAULT 'staff',
		is_active     TINYINT(1)   NOT NULL DEFAULT 1,
		created_at    DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP,
		last_login    DATETIME     NULL,
		UNIQUE KEY uq_users_username (username)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`)
	if err != nil {
		return err
	}
	// Kolom token_version untuk membatalkan token lama saat password diganti.
	// Error 1060 = kolom sudah ada (normal pada start berikutnya).
	if _, err := DB.Exec("ALTER TABLE users ADD COLUMN token_version INT NOT NULL DEFAULT 0"); err != nil && !strings.Contains(err.Error(), "1060") {
		return err
	}
	return nil
}

// CountUsers menghitung seluruh akun.
func CountUsers() (int, error) {
	var n int
	err := DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

// SeedDefaultUsers membuat akun awal "admin" dan "staff" hanya jika tabel users masih kosong.
func SeedDefaultUsers(adminPass, staffPass string) error {
	var n int
	if err := DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if _, err := CreateUser(models.CreateUserRequest{Username: "admin", FullName: "Administrator", Password: adminPass, Role: auth.RoleAdmin}); err != nil {
		return err
	}
	if _, err := CreateUser(models.CreateUserRequest{Username: "staff", FullName: "Staff Gudang", Password: staffPass, Role: auth.RoleStaff}); err != nil {
		return err
	}
	log.Println("[Auth] Akun awal dibuat: admin & staff. SEGERA ganti password lewat menu Akun.")
	return nil
}

const userCols = "id, username, full_name, password_hash, role, is_active, created_at, last_login, token_version"

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanUser(s rowScanner) (*models.User, error) {
	var u models.User
	var active bool
	var last sql.NullTime
	if err := s.Scan(&u.ID, &u.Username, &u.FullName, &u.PasswordHash, &u.Role, &active, &u.CreatedAt, &last, &u.TokenVersion); err != nil {
		return nil, err
	}
	u.IsActive = active
	if last.Valid {
		t := last.Time
		u.LastLogin = &t
	}
	return &u, nil
}

func GetUserByUsername(username string) (*models.User, error) {
	u, err := scanUser(DB.QueryRow("SELECT "+userCols+" FROM users WHERE username = ?", username))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return u, err
}

func GetUserByID(id int64) (*models.User, error) {
	u, err := scanUser(DB.QueryRow("SELECT "+userCols+" FROM users WHERE id = ?", id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return u, err
}

func ListUsers() ([]models.User, error) {
	rows, err := DB.Query("SELECT " + userCols + " FROM users ORDER BY role ASC, username ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []models.User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

func CreateUser(req models.CreateUserRequest) (*models.User, error) {
	if req.Role != auth.RoleAdmin && req.Role != auth.RoleStaff {
		return nil, fmt.Errorf("role harus admin atau staff")
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		return nil, err
	}
	res, err := DB.Exec("INSERT INTO users (username, full_name, password_hash, role) VALUES (?, ?, ?, ?)",
		req.Username, req.FullName, hash, req.Role)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return GetUserByID(id)
}

func UpdateUserPassword(id int64, newPassword string) error {
	hash, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}
	_, err = DB.Exec("UPDATE users SET password_hash = ?, token_version = token_version + 1 WHERE id = ?", hash, id)
	return err
}

// RehashPassword menyimpan ulang hash dengan iterasi terbaru TANPA membatalkan sesi yang berjalan.
func RehashPassword(id int64, password string) error {
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	_, err = DB.Exec("UPDATE users SET password_hash = ? WHERE id = ?", hash, id)
	return err
}

func SetUserActive(id int64, active bool) error {
	_, err := DB.Exec("UPDATE users SET is_active = ? WHERE id = ?", active, id)
	return err
}

func TouchLastLogin(id int64) {
	_, _ = DB.Exec("UPDATE users SET last_login = NOW() WHERE id = ?", id)
}

func DeleteUser(id int64) error {
	_, err := DB.Exec("DELETE FROM users WHERE id = ?", id)
	return err
}

// CountActiveAdmins menghitung akun admin yang aktif (untuk mencegah gudang tanpa admin).
func CountActiveAdmins() (int, error) {
	var n int
	err := DB.QueryRow("SELECT COUNT(*) FROM users WHERE role = ? AND is_active = 1", auth.RoleAdmin).Scan(&n)
	return n, err
}
