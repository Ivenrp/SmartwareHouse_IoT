package handlers

import (
	"errors"
	"log"
	"net/http"
	"smart-warehouse-backend/db"
	"smart-warehouse-backend/models"
	"strconv"
	"time"
)

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "ID tidak valid")
		return 0, false
	}
	return id, true
}

func actor(r *http.Request) string {
	if u := CurrentUser(r); u != nil {
		return u.Username
	}
	return "?"
}

// DELETE /api/v1/items/{id}
func (h *APIHandler) DeleteItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	switch err := db.DeleteItem(id); {
	case err == nil:
		log.Printf("[Audit] %s menghapus barang id=%d", actor(r), id)
		writeSuccess(w, map[string]string{"result": "DELETED"})
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, "ITEM_NOT_FOUND", "Barang tidak ditemukan")
	case errors.Is(err, db.ErrItemHasUnits):
		writeError(w, http.StatusConflict, "ITEM_HAS_UNITS", "Barang masih memiliki unit/QR. Hapus dulu unit yang belum pernah dipakai; barang yang sudah punya riwayat tidak bisa dihapus.")
	default:
		dbError(w, err)
	}
}

// GET /api/v1/items/{id}/units
func (h *APIHandler) ListItemUnits(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	units, err := db.ListUnitsByItem(id)
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, units)
}

// DELETE /api/v1/units/{id}
func (h *APIHandler) DeleteUnit(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	switch err := db.DeleteUnit(id); {
	case err == nil:
		log.Printf("[Audit] %s menghapus unit id=%d", actor(r), id)
		writeSuccess(w, map[string]string{"result": "DELETED"})
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, "UNIT_NOT_FOUND", "Unit tidak ditemukan")
	case errors.Is(err, db.ErrUnitInUse):
		writeError(w, http.StatusConflict, "UNIT_IN_USE", "Unit tidak bisa dihapus: sedang diproses atau sudah pernah dipakai transaksi (punya riwayat).")
	default:
		dbError(w, err)
	}
}

// dbError mencatat detail kesalahan di log server, tetapi hanya mengirim pesan umum ke klien
// (detail SQL tidak boleh bocor ke internet).
func dbError(w http.ResponseWriter, err error) {
	log.Printf("[DB] error: %v", err)
	writeError(w, http.StatusInternalServerError, "DB_ERROR", "Terjadi kesalahan pada database")
}

// newCmdID membuat ID perintah cmd-YYYYMMDD-XXXXXXXX (8 hex acak dari crypto/rand).
// Sebelumnya dari mikrodetik (6 digit) sehingga bisa bentrok; command_id berkonstrain UNIQUE.
func newCmdID() string {
	return newID("cmd-" + time.Now().Format("20060102"))
}

// requireOnline menolak perintah kontrol bila telemetri menandai ESP32 offline.
func (h *APIHandler) requireOnline(w http.ResponseWriter) bool {
	if _, status, _ := h.mqttSvc.GetCurrentState(); status == "offline" {
		writeError(w, http.StatusServiceUnavailable, "DEVICE_OFFLINE", "Perangkat ESP32 offline, perintah tidak dikirim")
		return false
	}
	return true
}

// sendControl mengirim perintah kontrol ke lift dan melaporkan kegagalan MQTT ke klien.
// Detail error (alamat broker dsb.) hanya masuk log server.
func (h *APIHandler) sendControl(w http.ResponseWriter, p models.MQTTCommandPayload) bool {
	if err := h.mqttSvc.PublishCommand(p); err != nil {
		log.Printf("[MQTT] gagal kirim %s: %v", p.Action, err)
		writeError(w, http.StatusBadGateway, "COMMAND_NOT_SENT", "Perintah gagal dikirim ke lift. Periksa koneksi MQTT.")
		return false
	}
	return true
}
