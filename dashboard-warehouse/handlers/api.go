package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"smart-warehouse-backend/config"
	"smart-warehouse-backend/db"
	"smart-warehouse-backend/models"
	"smart-warehouse-backend/mqtt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	storeLevel      = 2      // Lantai 1 = area input (kapasitas 0 di shelf_levels); simpan selalu ke Lantai 2
	maxLoadCeilingG = 3000.0 // batas atas yang boleh diset di Pengaturan; samakan dengan MAX_WEIGHT_GRAMS firmware
	busyGrace       = 5 * time.Second
)

var errBadMaxLoad = errors.New("setting max_load_g tidak valid")

type APIHandler struct {
	cfg     *config.Config
	mqttSvc *mqtt.MQTTService

	// cmdMu membuat urutan "cek -> klaim unit -> kirim MQTT" tidak bisa berselang-seling antar
	// request. busyUntil menutup jeda telemetri: lift baru tampak tidak-IDLE beberapa detik
	// setelah perintah terkirim (asumsi jeda telemetri <= busyGrace).
	cmdMu     sync.Mutex
	busyUntil time.Time
}

func NewAPIHandler(cfg *config.Config, mqttSvc *mqtt.MQTTService) *APIHandler {
	return &APIHandler{
		cfg:     cfg,
		mqttSvc: mqttSvc,
	}
}

// Helper to write JSON response
func writeJSON(w http.ResponseWriter, status int, data interface{}, apiErr *models.APIError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(models.APIResponse{
		Data:  data,
		Error: apiErr,
	})
}

func writeSuccess(w http.ResponseWriter, data interface{}) {
	writeJSON(w, http.StatusOK, data, nil)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, nil, &models.APIError{
		Code:    code,
		Message: msg,
	})
}

// ---------------------- LIFT STATUS & CONTROL ----------------------

// GET /api/v1/lift/status
func (h *APIHandler) GetLiftStatus(w http.ResponseWriter, r *http.Request) {
	tele, status, lastSeen := h.mqttSvc.GetCurrentState()
	writeSuccess(w, map[string]interface{}{
		"device_id":         tele.DeviceID,
		"status":            status, // "online" or "offline"
		"last_seen":         lastSeen.Format(time.RFC3339),
		"current_level":     tele.CurrentLevel,
		"distance_cm":       tele.DistanceCm,
		"weight_g":          tele.WeightG,
		"estop":             tele.Estop,
		"flow_state":        tele.FlowState,
		"lift_status":       tele.LiftStatus,
		"travel_time_sec":   tele.TravelTimeSec,
		"enabled":           tele.Enabled,
		"mode":              tele.Mode,
		"active_command_id": tele.CommandID,
		"recorded_at":       tele.RecordedAt.Format(time.RFC3339),

		// Diagnostik dari firmware ESP32
		"position_status":    tele.PositionStatus,
		"active_alert":       tele.ActiveAlert,
		"item_on_platform":   tele.ItemOnPlatform,
		"u3_distance_cm":     tele.U3DistanceCm,
		"floor2_free_slots":  tele.Floor2FreeSlots,
		"device_stock_count": tele.DeviceStockCount,
		"last_ack":           h.mqttSvc.GetLastAck(), // balasan terakhir firmware (mis. tare ditolak)
	})
}

// GET /api/v1/lift/telemetry?minutes=30
func (h *APIHandler) GetLiftTelemetry(w http.ResponseWriter, r *http.Request) {
	minutes := 30
	if mStr := r.URL.Query().Get("minutes"); mStr != "" {
		if m, err := strconv.Atoi(mStr); err == nil && m > 0 {
			minutes = m
			if minutes > 1440 {
				minutes = 1440
			}
		}
	}
	trend, err := db.GetTelemetryTrend(minutes)
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, trend)
}

// maxLoadFromSettings membaca max_load_g. Nilai rusak = gagal (fail-closed), bukan diam-diam 800.
func maxLoadFromSettings() (float64, error) {
	settings, err := db.GetSettings()
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(settings["max_load_g"]), 64)
	if err != nil || v <= 0 {
		return 0, errBadMaxLoad
	}
	return v, nil
}

// POST /api/v1/commands (PRD 9.2 & 9.3)
func (h *APIHandler) CreateCommand(w http.ResponseWriter, r *http.Request) {
	var req models.CreateCommandRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	// Pencatat transaksi = akun yang login (bukan isian dari klien)
	if u := CurrentUser(r); u != nil {
		req.RequestedBy = u.Username
	}

	if req.Action != "STORE" && req.Action != "RETRIEVE" {
		writeError(w, http.StatusBadRequest, "INVALID_ACTION", "Aksi tidak dikenal (harus STORE atau RETRIEVE)")
		return
	}

	// 1. Validasi Format QR: WH|<SKU>|<SERIAL>
	qrParts := strings.Split(req.QR, "|")
	if len(qrParts) != 3 || qrParts[0] != "WH" || len(qrParts[1]) > 64 || !validSerial(qrParts[2]) {
		writeError(w, http.StatusBadRequest, "QR_INVALID", "Format QR Code tidak valid (harus WH|<SKU>|<SERIAL>)")
		return
	}
	sku := qrParts[1]
	serial := qrParts[2]

	// Satu perintah QR pada satu waktu (lihat komentar di struct APIHandler).
	h.cmdMu.Lock()
	defer h.cmdMu.Unlock()
	if time.Now().Before(h.busyUntil) {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Lift baru saja menerima perintah. Tunggu beberapa detik.")
		return
	}
	// STORE tidak mengirim apa pun ke firmware (lift baru bergerak saat barang diletakkan), jadi
	// lift tetap tampak IDLE selama transaksi menunggu operator. Tanpa pengecekan ini, scan kedua
	// akan membuat dua transaksi menunggu barang yang sama.
	if h.mqttSvc.HasPendingCommand() {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Masih ada transaksi yang berjalan. Selesaikan dulu, atau tekan Emergency Stop untuk membatalkan.")
		return
	}

	// 2. Cek Master SKU
	item, err := db.GetItemBySKU(sku)
	if err != nil {
		dbError(w, err)
		return
	}
	if item == nil {
		writeError(w, http.StatusBadRequest, "ITEM_NOT_FOUND", fmt.Sprintf("SKU %s tidak terdaftar di master barang", sku))
		return
	}

	// 3. Cek Unit Fisik
	unit, err := db.GetUnitByQR(req.QR)
	if err != nil {
		dbError(w, err)
		return
	}
	if unit == nil {
		// Hanya STORE yang boleh mendaftarkan unit baru, dengan QR persis seperti yang dipindai.
		if req.Action != "STORE" {
			writeError(w, http.StatusNotFound, "UNIT_NOT_FOUND", "Unit dengan QR tersebut belum terdaftar")
			return
		}
		unit, err = db.CreateUnitFromQR(item.ID, req.QR, serial)
		if err != nil || unit == nil {
			if err != nil {
				log.Printf("[DB] CreateUnitFromQR: %v", err)
			}
			writeError(w, http.StatusInternalServerError, "DB_ERROR", "Gagal mendaftarkan unit baru")
			return
		}
	}

	// 4. Cek Status Unit berdasarkan Action
	if req.Action == "STORE" {
		if unit.Status == "STORED" {
			writeError(w, http.StatusBadRequest, "UNIT_ALREADY_STORED", "Unit ini sudah tersimpan di dalam rak")
			return
		}
	} else { // RETRIEVE
		if unit.Status != "STORED" {
			writeError(w, http.StatusBadRequest, "UNIT_NOT_STORED", "Unit belum berstatus STORED di rak")
			return
		}
		if unit.Level == nil {
			writeError(w, http.StatusConflict, "UNIT_LEVEL_UNKNOWN", "Lantai penyimpanan unit tidak tercatat. Perbaiki lewat Penyesuaian Stok.")
			return
		}
		req.TargetLevel = *unit.Level
	}

	// 5. Cek Kondisi Lift
	tele, status, _ := h.mqttSvc.GetCurrentState()
	if status == "offline" {
		writeError(w, http.StatusServiceUnavailable, "DEVICE_OFFLINE", "Perangkat ESP32 offline, tidak dapat menerima perintah")
		return
	}
	if !tele.Enabled {
		writeError(w, http.StatusBadRequest, "LIFT_DISABLED", "Lift sedang dinonaktifkan. Aktifkan driver terlebih dahulu")
		return
	}
	if tele.Mode != "AUTO" {
		writeError(w, http.StatusBadRequest, "MODE_MISMATCH", "Lift berada di mode MANUAL. Ubah ke mode AUTO untuk transaksi QR")
		return
	}
	if tele.Estop {
		writeError(w, http.StatusBadRequest, "ESTOP_ACTIVE", "Emergency Stop sedang aktif")
		return
	}
	if tele.LiftStatus == "FAULT" {
		writeError(w, http.StatusBadRequest, "LIFT_FAULT", "Lift sedang dalam status FAULT. Reset FAULT terlebih dahulu")
		return
	}
	if tele.FlowState != "IDLE" {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Lift sedang sibuk memproses perintah lain")
		return
	}

	// 6. Cek Kapasitas Level (untuk STORE). Gagal baca DB = tolak (fail-closed).
	if req.Action == "STORE" {
		req.TargetLevel = storeLevel
		isFull, err := db.IsShelfFull(req.TargetLevel)
		if err != nil {
			dbError(w, err)
			return
		}
		if isFull {
			writeError(w, http.StatusBadRequest, "LEVEL_FULL", fmt.Sprintf("Lantai rak %d sudah penuh", req.TargetLevel))
			return
		}
		// Firmware menolak menaikkan barang bila U3 membaca rak penuh, walau database belum penuh.
		if tele.Floor2FreeSlots <= 0 {
			writeError(w, http.StatusBadRequest, "LEVEL_FULL", "Sensor U3 melaporkan rak Lantai 2 penuh")
			return
		}
	}

	// 7. Ambil Setting Batas Max Load
	maxLoadG, err := maxLoadFromSettings()
	if errors.Is(err, errBadMaxLoad) {
		writeError(w, http.StatusInternalServerError, "SETTING_INVALID", "Pengaturan max_load_g tidak valid. Perbaiki di menu Pengaturan.")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}

	// 8. Klaim unit secara atomik (UPDATE ... WHERE status = status lama). Jika gagal, scan lain
	// sudah lebih dulu memproses unit ini.
	cmdID := newCmdID()
	oldStatus := string(unit.Status)
	newUnitStatus := "PENDING_IN"
	if req.Action == "RETRIEVE" {
		newUnitStatus = "PENDING_OUT"
	}
	claimed, err := db.ClaimUnit(unit.ID, oldStatus, newUnitStatus)
	if err != nil {
		dbError(w, err)
		return
	}
	if !claimed {
		writeError(w, http.StatusConflict, "UNIT_BUSY", "Unit ini baru saja diproses oleh perintah lain")
		return
	}
	rollback := func() { _, _ = db.ClaimUnit(unit.ID, newUnitStatus, oldStatus) }

	// Create command record in DB
	cmd := &models.Command{
		CommandID:   cmdID,
		UnitID:      &unit.ID,
		Action:      req.Action,
		Source:      "QR",
		TargetLevel: &req.TargetLevel,
		Status:      "PENDING",
		RequestedBy: req.RequestedBy,
	}
	if err := db.CreateCommand(cmd); err != nil {
		rollback()
		dbError(w, err)
		return
	}

	// Publish to MQTT warehouse/lift01/command
	mqttPayload := models.MQTTCommandPayload{
		CommandID:       cmdID,
		Action:          req.Action,
		QR:              req.QR,
		TargetLevel:     req.TargetLevel,
		ExpectedWeightG: item.ExpectedWeightG,
		MaxLoadG:        maxLoadG,
		RequestedBy:     req.RequestedBy,
	}
	if err := h.mqttSvc.PublishCommand(mqttPayload); err != nil {
		reason := err.Error()
		log.Printf("[MQTT] gagal kirim %s %s: %v", req.Action, cmdID, err)
		_ = db.UpdateCommandStatus(cmdID, "FAILED", &reason)
		rollback()
		writeError(w, http.StatusBadGateway, "COMMAND_NOT_SENT", "Perintah gagal dikirim ke lift. Periksa koneksi MQTT.")
		return
	}
	h.busyUntil = time.Now().Add(busyGrace)

	writeSuccess(w, map[string]interface{}{
		"command_id":   cmdID,
		"action":       req.Action,
		"target_level": req.TargetLevel,
		"status":       "PENDING",
		"sku":          item.SKU,
		"item_name":    item.Name,
		"serial":       serial,
	})
}

// GET /api/v1/commands/{id}
func (h *APIHandler) GetCommand(w http.ResponseWriter, r *http.Request) {
	cmdID := r.PathValue("id")
	if cmdID == "" {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "Command ID required")
		return
	}
	cmd, err := db.GetCommandByID(cmdID)
	if err != nil {
		dbError(w, err)
		return
	}
	if cmd == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Perintah tidak ditemukan")
		return
	}
	writeSuccess(w, cmd)
}

// POST /api/v1/lift/stop
// Sengaja TIDAK diblokir saat offline (tetap dicoba kirim), tetapi hasilnya jujur: "STOP_SENT"
// berarti terkirim ke broker, bukan bukti lift sudah berhenti.
func (h *APIHandler) StopLift(w http.ResponseWriter, r *http.Request) {
	cmdID := newID("cmd-stop")
	if !h.sendControl(w, models.MQTTCommandPayload{
		CommandID: cmdID,
		Action:    "STOP",
		Source:    "MANUAL",
	}) {
		return
	}
	if err := db.CreateAlarm(&models.Alarm{
		Type:      "E-STOP",
		Message:   "Perintah Emergency STOP ditekan oleh " + actor(r),
		CommandID: cmdID,
	}); err != nil {
		log.Printf("[DB] gagal mencatat alarm E-STOP %s: %v", cmdID, err)
	}
	_, status, _ := h.mqttSvc.GetCurrentState()
	writeSuccess(w, map[string]interface{}{"result": "STOP_SENT", "device_online": status != "offline"})
}

// POST /api/v1/lift/reset
func (h *APIHandler) ResetLift(w http.ResponseWriter, r *http.Request) {
	if !h.requireOnline(w) {
		return
	}
	tele, _, _ := h.mqttSvc.GetCurrentState()
	if tele.Estop {
		writeError(w, http.StatusBadRequest, "ESTOP_ACTIVE", "Lepas tombol E-stop fisik sebelum melakukan reset FAULT")
		return
	}
	if !h.sendControl(w, models.MQTTCommandPayload{
		CommandID: newID("cmd-reset"),
		Action:    "RESET",
		Source:    "MANUAL",
	}) {
		return
	}
	writeSuccess(w, map[string]string{"result": "RESET_SENT"})
}

// POST /api/v1/lift/enable  &  /disable
// Firmware tidak punya perintah ENABLE/DISABLE: pin ENABLE A4988 tidak disambungkan sehingga
// driver selalu aktif. Endpoint dipertahankan agar klien lama mendapat jawaban yang jelas.
func (h *APIHandler) EnableLift(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, "NOT_SUPPORTED", "Firmware tidak mendukung ENABLE/DISABLE: driver motor selalu aktif.")
}

func (h *APIHandler) DisableLift(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, "NOT_SUPPORTED", "Firmware tidak mendukung ENABLE/DISABLE: driver motor selalu aktif.")
}

// POST /api/v1/lift/mode
func (h *APIHandler) SetLiftMode(w http.ResponseWriter, r *http.Request) {
	var req models.ModeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Mode = strings.ToUpper(req.Mode)
	if req.Mode != "AUTO" && req.Mode != "MANUAL" {
		writeError(w, http.StatusBadRequest, "INVALID_MODE", "Mode harus bernilai AUTO atau MANUAL")
		return
	}
	if !h.requireOnline(w) {
		return
	}
	tele, _, _ := h.mqttSvc.GetCurrentState()
	if tele.FlowState == "MOVING" {
		writeError(w, http.StatusBadRequest, "LIFT_BUSY", "Mode tidak dapat diubah saat lift bergerak")
		return
	}
	if h.mqttSvc.HasPendingCommand() {
		writeError(w, http.StatusBadRequest, "LIFT_BUSY", "Mode tidak dapat diubah saat ada transaksi yang berjalan")
		return
	}
	if !h.sendControl(w, models.MQTTCommandPayload{
		CommandID: newID("cmd-mode"),
		Action:    "SET_MODE",
		Mode:      req.Mode,
	}) {
		return
	}
	writeSuccess(w, map[string]string{"mode": req.Mode})
}

// POST /api/v1/lift/move
func (h *APIHandler) ManualMove(w http.ResponseWriter, r *http.Request) {
	var req models.ManualMoveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if u := CurrentUser(r); u != nil {
		req.RequestedBy = u.Username
	}
	if req.TargetLevel != 1 && req.TargetLevel != 2 {
		writeError(w, http.StatusBadRequest, "INVALID_LEVEL", "Target lantai harus 1 atau 2")
		return
	}
	tele, status, _ := h.mqttSvc.GetCurrentState()
	if status == "offline" {
		writeError(w, http.StatusServiceUnavailable, "DEVICE_OFFLINE", "Perangkat ESP32 offline")
		return
	}
	// Catatan: firmware hanya mengaktifkan driver saat bergerak (motor_enabled=false saat diam),
	// jadi status Enabled tidak dipakai sebagai syarat gerak.
	if tele.Mode != "MANUAL" {
		writeError(w, http.StatusBadRequest, "MODE_MISMATCH", "Pindahkan mode ke MANUAL terlebih dahulu")
		return
	}
	if tele.FlowState != "IDLE" {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Lift sedang bergerak")
		return
	}
	if h.mqttSvc.HasPendingCommand() {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Masih ada transaksi yang berjalan")
		return
	}

	cmdID := newID("cmd-man")
	cmd := &models.Command{
		CommandID:   cmdID,
		Action:      "MOVE",
		Source:      "MANUAL",
		TargetLevel: &req.TargetLevel,
		Status:      "MOVING",
		RequestedBy: req.RequestedBy,
	}
	// Tanpa catatan perintah, hasil dari ESP32 tidak punya induk: jangan gerakkan mesin.
	if err := db.CreateCommand(cmd); err != nil {
		dbError(w, err)
		return
	}

	if err := h.mqttSvc.PublishCommand(models.MQTTCommandPayload{
		CommandID:   cmdID,
		Action:      "MOVE",
		TargetLevel: req.TargetLevel,
		Source:      "MANUAL",
		RequestedBy: req.RequestedBy,
	}); err != nil {
		reason := err.Error()
		log.Printf("[MQTT] gagal kirim MOVE %s: %v", cmdID, err)
		_ = db.UpdateCommandStatus(cmdID, "FAILED", &reason)
		writeError(w, http.StatusBadGateway, "COMMAND_NOT_SENT", "Perintah gagal dikirim ke lift. Periksa koneksi MQTT.")
		return
	}
	writeSuccess(w, map[string]interface{}{"command_id": cmdID, "status": "MOVING"})
}

// POST /api/v1/lift/jog
func (h *APIHandler) JogLift(w http.ResponseWriter, r *http.Request) {
	var req models.JogRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Direction = strings.ToUpper(req.Direction)
	if req.Direction != "UP" && req.Direction != "DOWN" {
		writeError(w, http.StatusBadRequest, "INVALID_DIRECTION", "Direction harus UP atau DOWN")
		return
	}
	if !h.requireOnline(w) {
		return
	}
	tele, _, _ := h.mqttSvc.GetCurrentState()
	if tele.Mode != "MANUAL" {
		writeError(w, http.StatusBadRequest, "MODE_MISMATCH", "Jog hanya dapat dilakukan di mode MANUAL")
		return
	}
	if tele.FlowState == "MOVING" {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Lift sedang bergerak")
		return
	}
	if !h.sendControl(w, models.MQTTCommandPayload{
		CommandID: newID("cmd-jog"),
		Action:    "JOG",
		Direction: req.Direction,
		Source:    "MANUAL",
	}) {
		return
	}
	writeSuccess(w, map[string]string{"jog": req.Direction})
}

// POST /api/v1/lift/home
func (h *APIHandler) HomeLift(w http.ResponseWriter, r *http.Request) {
	if !h.requireOnline(w) {
		return
	}
	if tele, _, _ := h.mqttSvc.GetCurrentState(); tele.FlowState == "MOVING" {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Lift sedang bergerak. Tekan Emergency Stop dulu bila perlu.")
		return
	}
	cmdID := newID("cmd-home")
	if !h.sendControl(w, models.MQTTCommandPayload{
		CommandID: cmdID,
		Action:    "HOME",
		Source:    "MANUAL",
	}) {
		return
	}
	writeSuccess(w, map[string]string{"command_id": cmdID, "status": "HOMING"})
}

// POST /api/v1/lift/tare  (body opsional: {"force": true})
// Nol-kan load cell. Firmware menolak jika terbaca ada barang, kecuali force=true.
func (h *APIHandler) TareLift(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Force bool `json:"force"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req) // body opsional

	if !h.requireOnline(w) {
		return
	}
	tele, _, _ := h.mqttSvc.GetCurrentState()
	if tele.FlowState != "IDLE" {
		writeError(w, http.StatusConflict, "LIFT_BUSY", "Tare hanya dapat dilakukan saat lift IDLE")
		return
	}
	cmdID := newID("cmd-tare")
	if !h.sendControl(w, models.MQTTCommandPayload{
		CommandID: cmdID,
		Action:    "TARE",
		Force:     req.Force,
		Source:    "MANUAL",
	}) {
		return
	}
	writeSuccess(w, map[string]interface{}{"command_id": cmdID, "force": req.Force, "result": "TARE_SENT"})
}

// ---------------------- ITEMS & UNITS ----------------------

// GET /api/v1/items
func (h *APIHandler) GetItems(w http.ResponseWriter, r *http.Request) {
	items, err := db.GetItems()
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, items)
}

// POST /api/v1/items
func (h *APIHandler) CreateItem(w http.ResponseWriter, r *http.Request) {
	var req models.CreateItemRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateItemReq(w, &req, true) {
		return
	}
	item, err := db.CreateItem(req)
	if isDup(err) {
		writeError(w, http.StatusConflict, "SKU_EXISTS", "SKU sudah terdaftar")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, item)
}

// PUT /api/v1/items/{id}
// SKU dikunci di server (bukan hanya di UI): SKU tertanam di QR yang sudah dicetak.
func (h *APIHandler) UpdateItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req models.CreateItemRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validateItemReq(w, &req, false) {
		return
	}
	cur, err := db.ItemSKU(id)
	if errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "ITEM_NOT_FOUND", "Barang tidak ditemukan")
		return
	}
	if err != nil {
		dbError(w, err)
		return
	}
	if req.SKU != cur {
		writeError(w, http.StatusConflict, "SKU_LOCKED", "SKU tidak dapat diubah karena sudah tertanam di label QR")
		return
	}
	item, err := db.UpdateItem(id, req)
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, item)
}

// POST /api/v1/items/{id}/units (Generate Batch Units & QR)
func (h *APIHandler) GenerateUnits(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req models.GenerateUnitsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Count <= 0 {
		req.Count = 1
	}
	if req.Count > 100 {
		writeError(w, http.StatusBadRequest, "INVALID_COUNT", "Jumlah label maksimal 100 per permintaan")
		return
	}
	if _, err := db.ItemSKU(id); errors.Is(err, db.ErrNotFound) {
		writeError(w, http.StatusNotFound, "ITEM_NOT_FOUND", "Barang tidak ditemukan")
		return
	} else if err != nil {
		dbError(w, err)
		return
	}
	units, err := db.CreateBatchUnits(id, req)
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, units)
}

// GET /api/v1/units/{qr}/history  -> jejak lengkap satu unit (traceability)
// QR berisi "|" sehingga harus di-URL-encode, mis. WH%7CSKU-001%7C000001
func (h *APIHandler) GetUnitHistory(w http.ResponseWriter, r *http.Request) {
	qr := r.PathValue("qr")
	unit, err := db.GetUnitByQR(qr)
	if err != nil {
		dbError(w, err)
		return
	}
	if unit == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Unit barang dengan QR tersebut tidak ditemukan")
		return
	}
	cmds, err := db.GetCommandsByUnit(unit.ID)
	if err != nil {
		dbError(w, err)
		return
	}
	moves, err := db.GetMovementsByUnit(unit.ID)
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, map[string]interface{}{
		"unit":      unit,
		"commands":  cmds,  // semua percobaan transaksi, termasuk yang gagal + siapa yang meminta
		"movements": moves, // buku besar IN/OUT/ADJUST beserta berat dan level
	})
}

// GET /api/v1/units/{qr}
func (h *APIHandler) GetUnitByQR(w http.ResponseWriter, r *http.Request) {
	qr := r.PathValue("qr")
	if qr == "" {
		writeError(w, http.StatusBadRequest, "QR_REQUIRED", "QR parameter wajib")
		return
	}
	unit, err := db.GetUnitByQR(qr)
	if err != nil {
		dbError(w, err)
		return
	}
	if unit == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Unit barang dengan QR tersebut tidak ditemukan")
		return
	}
	writeSuccess(w, unit)
}

// ---------------------- STOCK & MOVEMENTS ----------------------

// GET /api/v1/stock/summary (PRD 6.4 Query 1)
func (h *APIHandler) GetStockSummary(w http.ResponseWriter, r *http.Request) {
	items, err := db.GetItems()
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, items)
}

// GET /api/v1/stock/levels (PRD 6.4 Query 2)
func (h *APIHandler) GetStockLevels(w http.ResponseWriter, r *http.Request) {
	levels, err := db.GetShelfLevels()
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, levels)
}

// Status yang boleh diset manual. PENDING_* sengaja tidak ada: itu hanya milik alur perintah,
// dan admin memakai penyesuaian ini justru untuk MEMBERESKAN unit yang tersangkut di PENDING_*.
var adjustStatuses = map[string]bool{"REGISTERED": true, "STORED": true, "OUT": true, "FAILED": true}

// POST /api/v1/stock/adjust (PRD 7.4 FR-34)
func (h *APIHandler) AdjustStock(w http.ResponseWriter, r *http.Request) {
	var req models.StockAdjustRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if u := CurrentUser(r); u != nil {
		req.RequestedBy = u.Username
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" {
		writeError(w, http.StatusBadRequest, "REASON_REQUIRED", "Alasan penyesuaian stok wajib diisi")
		return
	}
	req.NewStatus = strings.ToUpper(strings.TrimSpace(req.NewStatus))
	if req.NewStatus == "" {
		writeError(w, http.StatusBadRequest, "STATUS_REQUIRED", "Status baru wajib diisi")
		return
	}
	if !adjustStatuses[req.NewStatus] {
		writeError(w, http.StatusBadRequest, "INVALID_STATUS", "Status harus salah satu dari: REGISTERED, STORED, OUT, FAILED")
		return
	}
	if req.TargetLevel != nil && (*req.TargetLevel < 1 || *req.TargetLevel > 2) {
		writeError(w, http.StatusBadRequest, "INVALID_LEVEL", "Level harus 1 atau 2")
		return
	}
	if req.NewStatus == "STORED" && req.TargetLevel == nil {
		writeError(w, http.StatusBadRequest, "LEVEL_REQUIRED", "Status STORED wajib menyertakan level lantai")
		return
	}
	if req.NewStatus != "STORED" {
		req.TargetLevel = nil // unit yang tidak di rak tidak punya level
	}
	unit, err := db.GetUnitByID(req.UnitID)
	if err != nil {
		dbError(w, err)
		return
	}
	if unit == nil {
		writeError(w, http.StatusNotFound, "UNIT_NOT_FOUND", "Unit tidak ditemukan")
		return
	}
	if err := db.UpdateUnitStatus(unit.ID, req.NewStatus, req.TargetLevel, nil); err != nil {
		dbError(w, err)
		return
	}
	if err := db.RecordMovement(&models.StockMovement{
		UnitID:    &unit.ID,
		CommandID: "MANUAL-ADJUST",
		Type:      "ADJUST",
		Level:     req.TargetLevel,
		Status:    "SUCCESS",
		Note:      fmt.Sprintf("[%s] %s", req.RequestedBy, req.Reason),
	}); err != nil {
		// Status sudah berubah tetapi riwayat gagal tercatat: jangan pura-pura sukses.
		log.Printf("[DB] ADJUST unit=%d -> %s berhasil, riwayat GAGAL dicatat: %v", unit.ID, req.NewStatus, err)
		writeError(w, http.StatusInternalServerError, "LEDGER_FAILED", "Status unit berubah, tetapi riwayatnya gagal dicatat. Hubungi teknisi.")
		return
	}

	writeSuccess(w, map[string]string{"result": "ADJUSTED"})
}

// GET /api/v1/movements (PRD 6.4 Query 3 & FR-40)
func (h *APIHandler) GetMovements(w http.ResponseWriter, r *http.Request) {
	limit := 50
	offset := 0
	if lStr := r.URL.Query().Get("limit"); lStr != "" {
		if l, err := strconv.Atoi(lStr); err == nil && l > 0 {
			limit = l
			if limit > 500 {
				limit = 500
			}
		}
	}
	if oStr := r.URL.Query().Get("offset"); oStr != "" {
		if o, err := strconv.Atoi(oStr); err == nil && o >= 0 {
			offset = o
		}
	}

	sku := r.URL.Query().Get("sku")
	mType := r.URL.Query().Get("type")
	qrSearch := r.URL.Query().Get("search")
	var levelPtr *int
	if lvlStr := r.URL.Query().Get("level"); lvlStr != "" {
		if lvl, err := strconv.Atoi(lvlStr); err == nil {
			levelPtr = &lvl
		}
	}

	list, total, err := db.GetMovements(limit, offset, sku, levelPtr, mType, qrSearch)
	if err != nil {
		dbError(w, err)
		return
	}

	writeSuccess(w, map[string]interface{}{
		"items":  list,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}

// ---------------------- ALARMS & SETTINGS ----------------------

// GET /api/v1/alarms (PRD 7.5 FR-41)
func (h *APIHandler) GetAlarms(w http.ResponseWriter, r *http.Request) {
	unack := r.URL.Query().Get("unack") == "true"
	alarms, err := db.GetAlarms(unack)
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, alarms)
}

// PATCH /api/v1/alarms/{id}/ack
func (h *APIHandler) AckAlarm(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "ID tidak valid")
		return
	}
	var req struct {
		User string `json:"user"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if u := CurrentUser(r); u != nil {
		req.User = u.Username
	}
	if req.User == "" {
		req.User = "Supervisor"
	}
	if err := db.AckAlarm(id, req.User); err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, map[string]string{"result": "ACKNOWLEDGED"})
}

// GET /api/v1/settings
func (h *APIHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	s, err := db.GetSettings()
	if err != nil {
		dbError(w, err)
		return
	}
	writeSuccess(w, s)
}

// PUT /api/v1/settings
func (h *APIHandler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	if !decodeJSON(w, r, &body) {
		return
	}
	current, err := db.GetSettings()
	if err != nil {
		dbError(w, err)
		return
	}
	for k, v := range body {
		if _, known := current[k]; !known {
			writeError(w, http.StatusBadRequest, "UNKNOWN_SETTING", "Pengaturan tidak dikenal: "+k)
			return
		}
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 255 {
			writeError(w, http.StatusBadRequest, "INVALID_VALUE", "Nilai pengaturan wajib diisi (maks 255 karakter): "+k)
			return
		}
		if k == "max_load_g" {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || n <= 0 || n > maxLoadCeilingG {
				writeError(w, http.StatusBadRequest, "INVALID_VALUE", fmt.Sprintf("max_load_g harus angka antara 1 dan %.0f gram", maxLoadCeilingG))
				return
			}
		}
	}
	for k, v := range body {
		if err := db.UpdateSetting(k, strings.TrimSpace(v)); err != nil {
			dbError(w, err)
			return
		}
		log.Printf("[Audit] %s mengubah pengaturan %s=%s", actor(r), k, strings.TrimSpace(v))
	}
	writeSuccess(w, map[string]string{"result": "UPDATED"})
}
