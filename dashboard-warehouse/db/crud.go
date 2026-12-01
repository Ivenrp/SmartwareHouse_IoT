package db

import (
	"database/sql"
	"errors"
	"strings"
)

// Kesalahan yang dipetakan handler ke kode HTTP yang tepat.
var (
	ErrNotFound     = errors.New("data tidak ditemukan")
	ErrItemHasUnits = errors.New("barang masih memiliki unit/QR")
	ErrUnitInUse    = errors.New("unit tidak dapat dihapus")
)

func isFKError(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "foreign key") || strings.Contains(s, "1451")
}

// DeleteItem menghapus master barang. Ditolak bila masih punya unit (QR).
// Pengecekan COUNT ini dipertahankan walau FK sudah RESTRICT (migrations/001), supaya
// tetap aman di database lama yang belum dimigrasi dan memberi pesan error yang jelas.
func DeleteItem(id int64) error {
	var n int
	if err := DB.QueryRow("SELECT COUNT(*) FROM item_units WHERE item_id = ?", id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrItemHasUnits
	}
	res, err := DB.Exec("DELETE FROM items WHERE id = ?", id)
	if err != nil {
		if isFKError(err) {
			return ErrItemHasUnits
		}
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		return ErrNotFound
	}
	return nil
}

// ListUnitsByItem mengembalikan unit (QR) milik satu barang apa adanya dari tabel
// (kolom mengikuti schema, tanpa menebak nama kolom), terbaru dulu, maksimal 500.
func ListUnitsByItem(itemID int64) ([]map[string]any, error) {
	rows, err := DB.Query("SELECT * FROM item_units WHERE item_id = ? ORDER BY id DESC LIMIT 500", itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				m[c] = string(b)
			} else {
				m[c] = vals[i]
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteUnit menghapus satu unit/QR. Hanya unit REGISTERED yang boleh dihapus; kondisi status
// ada di dalam DELETE itu sendiri (atomik), jadi unit yang baru saja berubah jadi PENDING_*
// oleh scan lain tidak bisa ikut terhapus. Unit yang pernah punya perintah/riwayat ditolak FK.
func DeleteUnit(id int64) error {
	res, err := DB.Exec("DELETE FROM item_units WHERE id = ? AND status = 'REGISTERED'", id)
	if err != nil {
		if isFKError(err) {
			return ErrUnitInUse
		}
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var one int
	switch err := DB.QueryRow("SELECT 1 FROM item_units WHERE id = ?", id).Scan(&one); {
	case err == sql.ErrNoRows:
		return ErrNotFound
	case err != nil:
		return err
	}
	return ErrUnitInUse
}

// ClaimUnit mengubah status unit hanya jika statusnya masih `from` (compare-and-set).
// false = unit sudah diubah pihak lain; pemanggil harus berhenti. Level/berat tidak disentuh.
func ClaimUnit(id int64, from, to string) (bool, error) {
	res, err := DB.Exec("UPDATE item_units SET status = ? WHERE id = ? AND status = ?", to, id, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ItemSKU mengembalikan SKU barang (ErrNotFound bila id tidak ada).
func ItemSKU(id int64) (string, error) {
	var sku string
	err := DB.QueryRow("SELECT sku FROM items WHERE id = ?", id).Scan(&sku)
	if err == sql.ErrNoRows {
		return "", ErrNotFound
	}
	return sku, err
}

// PurgeTelemetry menghapus snapshot telemetri lebih tua dari `days` hari (per 10.000 baris
// agar tidak mengunci tabel lama-lama). Mengembalikan jumlah baris yang dihapus.
func PurgeTelemetry(days int) (int64, error) {
	var total int64
	for {
		res, err := DB.Exec("DELETE FROM telemetry WHERE recorded_at < NOW() - INTERVAL ? DAY LIMIT 10000", days)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < 10000 {
			return total, nil
		}
	}
}
