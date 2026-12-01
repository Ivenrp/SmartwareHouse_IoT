package db

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	"smart-warehouse-backend/auth"
	"smart-warehouse-backend/models"
)

// Tes integrasi ke MySQL/MariaDB sungguhan. MENGHAPUS isi tabel, jadi hanya jalan jika
// TEST_DB_DSN diisi dan nama database mengandung "_test". Butuh schema.sql sudah diimpor ke DB itu
// (memakai seq_1_to_N milik MariaDB). Contoh:
//
//	TEST_DB_DSN='u:p@tcp(127.0.0.1:3306)/smart_warehouse_test?parseTime=true' go test ./db -run Integration
func TestIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DB_DSN")
	if dsn == "" || !strings.Contains(dsn, "_test") {
		t.Skip("set TEST_DB_DSN ke database khusus tes (nama mengandung _test)")
	}
	var err error
	DB, err = sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DELETE FROM commands", "DELETE FROM item_units", "DELETE FROM items", "DELETE FROM telemetry", "DROP TABLE IF EXISTS users"} {
		if _, err := DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}

	// users + token_version
	if err := EnsureUsersTable(); err != nil {
		t.Fatal(err)
	}
	if err := EnsureUsersTable(); err != nil { // kedua kali: ALTER kena 1060, harus diabaikan
		t.Fatalf("EnsureUsersTable kedua kali: %v", err)
	}
	u, err := CreateUser(models.CreateUserRequest{Username: "adm", FullName: "A", Password: "password-panjang-1", Role: auth.RoleAdmin})
	if err != nil || u.TokenVersion != 0 {
		t.Fatalf("create: %v %+v", err, u)
	}
	if _, err := CreateUser(models.CreateUserRequest{Username: "adm", Password: "x", Role: auth.RoleStaff}); err == nil {
		t.Fatal("username kembar harus error duplikat")
	}
	if err := UpdateUserPassword(u.ID, "password-baru-22"); err != nil {
		t.Fatal(err)
	}
	u, _ = GetUserByID(u.ID)
	if u.TokenVersion != 1 || !auth.CheckPassword("password-baru-22", u.PasswordHash) {
		t.Fatalf("setelah ganti password: %+v", u)
	}
	if err := RehashPassword(u.ID, "password-baru-22"); err != nil {
		t.Fatal(err)
	}
	u, _ = GetUserByID(u.ID)
	if u.TokenVersion != 1 {
		t.Fatalf("rehash tidak boleh menaikkan token_version, dapat %d", u.TokenVersion)
	}
	if n, _ := CountUsers(); n != 1 {
		t.Fatalf("CountUsers=%d", n)
	}

	// item & unit
	res, _ := DB.Exec("INSERT INTO items (sku,name) VALUES ('S1','Satu')")
	itemID, _ := res.LastInsertId()
	if sku, err := ItemSKU(itemID); err != nil || sku != "S1" {
		t.Fatalf("ItemSKU: %q %v", sku, err)
	}
	if _, err := ItemSKU(99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ItemSKU tidak ada: %v", err)
	}
	mk := func(serial, status string) int64 {
		r, err := DB.Exec("INSERT INTO item_units (item_id,serial,qr_code,status) VALUES (?,?,?,?)", itemID, serial, "WH|S1|"+serial, status)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := r.LastInsertId()
		return id
	}
	reg := mk("1", "REGISTERED")

	// ClaimUnit: 20 goroutine berebut, harus tepat satu yang menang
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := ClaimUnit(reg, "REGISTERED", "PENDING_IN")
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("ClaimUnit: pemenang=%d, harusnya 1", wins)
	}

	// DeleteUnit
	if err := DeleteUnit(reg); !errors.Is(err, ErrUnitInUse) {
		t.Fatalf("PENDING_IN tidak boleh terhapus: %v", err)
	}
	if err := DeleteUnit(424242); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unit tidak ada: %v", err)
	}
	clean := mk("2", "REGISTERED")
	if err := DeleteUnit(clean); err != nil {
		t.Fatalf("REGISTERED tanpa riwayat harus terhapus: %v", err)
	}
	withHist := mk("3", "REGISTERED")
	DB.Exec("INSERT INTO commands (command_id,unit_id,action) VALUES ('c1',?, 'STORE')", withHist)
	if err := DeleteUnit(withHist); !errors.Is(err, ErrUnitInUse) {
		t.Fatalf("unit berriwayat harus ditolak FK: %v", err)
	}
	if err := DeleteItem(itemID); !errors.Is(err, ErrItemHasUnits) {
		t.Fatalf("barang berunit harus ditolak: %v", err)
	}

	// PurgeTelemetry lintas beberapa batch (10.001 baris lama + 1 baru)
	DB.Exec("INSERT INTO telemetry (device_id,recorded_at) SELECT 'd', NOW() - INTERVAL 40 DAY FROM seq_1_to_10001")
	DB.Exec("INSERT INTO telemetry (device_id) VALUES ('d')")
	n, err := PurgeTelemetry(30)
	if err != nil || n != 10001 {
		t.Fatalf("PurgeTelemetry n=%d err=%v", n, err)
	}
	var left int
	DB.QueryRow("SELECT COUNT(*) FROM telemetry").Scan(&left)
	if left != 1 {
		t.Fatalf("sisa telemetri=%d", left)
	}
}
