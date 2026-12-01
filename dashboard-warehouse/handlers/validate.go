package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"smart-warehouse-backend/models"
	"strings"
	"unicode/utf8"
)

var (
	skuRe      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`) // tanpa spasi dan "|" (pemisah QR)
	serialRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`) // sama dengan kolom item_units.serial
	usernameRe = regexp.MustCompile(`^[a-z0-9._-]{3,50}$`)
)

const (
	minPasswordLen = 10
	maxPasswordLen = 128
)

func validSKU(s string) bool      { return skuRe.MatchString(s) }
func validSerial(s string) bool   { return serialRe.MatchString(s) }
func validUsername(s string) bool { return usernameRe.MatchString(s) }

// decodeJSON membaca body; kegagalan dibalas 400 dengan pesan umum (bukan teks error decoder).
func decodeJSON(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PAYLOAD", "Gagal memproses payload request")
		return false
	}
	return true
}

// isDup true jika error MySQL berupa duplicate key (1062).
func isDup(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "1062") || strings.Contains(err.Error(), "Duplicate entry"))
}

// newID membuat ID perintah acak: <prefix>-<8 hex>, mis. cmd-stop-1a2b3c4d (maks 24 karakter
// dengan prefix biasa; cek batas buffer command_id di firmware ESP32).
func newID(prefix string) string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand gagal = lingkungan rusak, jangan lanjut mengirim perintah ke mesin
	}
	return prefix + "-" + hex.EncodeToString(b)
}

// validateItemReq merapikan dan memvalidasi isian barang (create & update).
// Format SKU hanya dicek untuk barang baru agar SKU lama yang sudah beredar tidak terblokir.
// Berat dan min_stock belum divalidasi di sini karena tipe model CreateItemRequest tidak ada
// di paket yang direview; tambahkan di sini bila tipenya sudah dikonfirmasi.
func validateItemReq(w http.ResponseWriter, req *models.CreateItemRequest, newItem bool) bool {
	req.SKU = strings.TrimSpace(req.SKU)
	req.Name = strings.TrimSpace(req.Name)
	if req.SKU == "" || req.Name == "" {
		writeError(w, http.StatusBadRequest, "REQUIRED_FIELDS", "SKU dan Nama Barang wajib diisi")
		return false
	}
	if newItem && !validSKU(req.SKU) {
		writeError(w, http.StatusBadRequest, "INVALID_SKU", "SKU hanya boleh huruf, angka, titik, minus, dan garis bawah (maks 64), tanpa spasi atau '|'")
		return false
	}
	if utf8.RuneCountInString(req.Name) > 191 {
		writeError(w, http.StatusBadRequest, "INVALID_NAME", "Nama barang maksimal 191 karakter")
		return false
	}
	if req.WeightTolerancePct <= 0 {
		req.WeightTolerancePct = 10.0
	}
	if req.WeightTolerancePct > 100 {
		writeError(w, http.StatusBadRequest, "INVALID_TOLERANCE", "Toleransi berat maksimal 100%")
		return false
	}
	return true
}
