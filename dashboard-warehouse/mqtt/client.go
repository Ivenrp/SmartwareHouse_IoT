package mqtt

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"smart-warehouse-backend/config"
	"smart-warehouse-backend/db"
	"smart-warehouse-backend/models"
	"strconv"
	"strings"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
)

// ============================================================================
// Jembatan dashboard <-> firmware ESP32 (SMART-WH-LIFT-01)
//
// Firmware bekerja otomatis dari sensor (load cell -> lift naik -> U3 -> turun) dan hanya
// mengenal perintah CMD_*. Dashboard bekerja dengan transaksi QR (STORE / RETRIEVE) dan
// kendali manual. Paket ini menerjemahkan keduanya:
//
//   STORE     : tidak ada pesan ke firmware. Operator meletakkan barang di platform Lantai 1,
//               firmware menaikkan lift sendiri. Transaksi SELESAI saat stok versi U3
//               (device_stock_count) bertambah setelah lift sempat naik.
//   RETRIEVE  : mode MANUAL -> CMD_MOVE_FLOOR_2. Setelah U3 mengonfirmasi stok rak
//               berkurang 1 (barang diambil dari rak), CMD_MOVE_FLOOR_1. SELESAI saat
//               barang diambil di Lantai 1; mode dikembalikan ke AUTO supaya firmware
//               tidak menaikkan barang itu lagi.
//   MOVE/HOME/JOG/TARE/RESET/SET_MODE/STOP : dipetakan ke CMD_* yang setara.
// ============================================================================

const (
	offlineAfter    = 10 * time.Second // firmware mengirim telemetri tiap ~2 dtk
	qrTxnTimeout    = 10 * time.Minute // operator butuh waktu meletakkan/memindahkan barang
	moveTimeout     = 3 * time.Minute
	returnStockWait = 30 * time.Second // lift sudah kembali, tunggu U3 mengonfirmasi stok (firmware: 5 dtk)
	itemStableFor   = 2 * time.Second
	defaultJogSteps = 200
	publishTimeout  = 5 * time.Second
	defaultStoreLvl = 2

	// Toleransi berat tetap (gram) di atas berat acuan barang; berlaku untuk semua SKU.
	weightToleranceG = 500.0
)

// AckInfo = ack terakhir dari firmware, ditampilkan di dashboard (mis. "tare ditolak").
type AckInfo struct {
	CommandID  string    `json:"command_id"`
	Status     string    `json:"status"`
	ReasonCode string    `json:"reason_code"`
	Message    string    `json:"message"`
	At         time.Time `json:"at"`
}

// pendingCmd = satu transaksi (STORE / RETRIEVE / MOVE) yang sedang ditunggu hasilnya.
type pendingCmd struct {
	CommandID     string
	Action        string // STORE | RETRIEVE | MOVE
	TargetLevel   int
	StartedAt     time.Time
	BaselineStock int       // STORE: device_stock_count saat perintah dibuat
	Phase         string    // RETRIEVE: UP -> WAIT_ITEM -> DOWN -> WAIT_REMOVE
	Left          bool      // STORE/MOVE: lift pernah bergerak
	ReturnedAt    time.Time // STORE: kapan lift kembali ke Lantai 1
	Weight        float64   // berat terukur load cell (gram)
	stableSince   time.Time
}

// outcome = pekerjaan yang harus dilakukan SETELAH mutex dilepas (I/O DB & MQTT).
type outcome struct {
	p      *pendingCmd
	result string // "", "COMPLETE", "FAILED"
	reason string
	send   []models.FirmwareCommand
	alarms []models.Alarm
}

type MQTTService struct {
	client paho.Client
	cfg    *config.Config
	prefix string

	mu                sync.RWMutex
	latestTele        models.Telemetry
	lastSeen          time.Time // nol = belum pernah menerima telemetri
	deviceOnline      bool      // false bila topik status melaporkan OFFLINE (LWT)
	offlineAlarmFired bool
	pending           *pendingCmd
	lastAck           *AckInfo
	lastAlert         string
	moveStarted       time.Time

	// Hanya diisi simulator: bila ada, perintah dikirim ke sini, bukan ke broker.
	commandHandler func(cmd models.FirmwareCommand)
}

var Instance *MQTTService

func NewMQTTService(cfg *config.Config) *MQTTService {
	prefix := strings.TrimRight(strings.TrimSpace(cfg.MQTTTopicPrefix), "/")
	if prefix == "" {
		prefix = "warehouse/lift-01"
	}
	s := &MQTTService{
		cfg:          cfg,
		prefix:       prefix,
		deviceOnline: true, // sampai topik status menyatakan OFFLINE
		latestTele: models.Telemetry{
			CurrentLevel:   1,
			FlowState:      "IDLE",
			LiftStatus:     "STOPPED",
			Enabled:        true,
			Mode:           "AUTO",
			PositionStatus: "FLOOR_1",
		},
	}
	Instance = s
	return s
}

func (s *MQTTService) Start() {
	if s.cfg.MQTTBroker != "" {
		opts := paho.NewClientOptions()
		opts.AddBroker(s.cfg.MQTTBroker)
		opts.SetClientID(s.cfg.MQTTClientID + "-" + strconv.FormatInt(time.Now().Unix(), 10))
		if s.cfg.MQTTUsername != "" {
			opts.SetUsername(s.cfg.MQTTUsername)
			opts.SetPassword(s.cfg.MQTTPassword)
		}
		opts.SetTLSConfig(&tls.Config{InsecureSkipVerify: true})
		opts.SetAutoReconnect(true)
		opts.SetConnectRetry(true)
		opts.SetConnectRetryInterval(5 * time.Second)

		opts.OnConnect = func(c paho.Client) {
			log.Println("[MQTT] Connected to broker:", s.cfg.MQTTBroker, "| prefix:", s.prefix)
			s.subscribeTopics(c)
		}
		opts.OnConnectionLost = func(c paho.Client, err error) {
			log.Printf("[MQTT] Connection lost: %v. Reconnecting...", err)
		}

		client := paho.NewClient(opts)
		s.mu.Lock()
		s.client = client
		s.mu.Unlock()

		// Dengan ConnectRetry, token baru selesai setelah broker tersambung. Jangan blok
		// startup server HTTP: sambungkan di latar belakang.
		go func() {
			if token := client.Connect(); token.Wait() && token.Error() != nil {
				log.Printf("[MQTT] Warning: tidak dapat terhubung ke broker (%v).", token.Error())
			}
		}()
	} else {
		log.Println("[MQTT] MQTT_BROKER kosong: tidak ada koneksi ke ESP32 (hanya simulator bila ENABLE_SIMULATOR=true).")
	}

	go s.watchdog()
}

func (s *MQTTService) subscribeTopics(c paho.Client) {
	c.Subscribe(s.prefix+"/telemetry", 0, func(_ paho.Client, m paho.Message) {
		var fw models.FirmwareTelemetry
		if err := json.Unmarshal(m.Payload(), &fw); err != nil {
			log.Printf("[MQTT] telemetri tidak bisa dibaca: %v", err)
			return
		}
		s.HandleTelemetry(fw, m.Retained())
	})

	c.Subscribe(s.prefix+"/ack", 1, func(_ paho.Client, m paho.Message) {
		var ack models.FirmwareAck
		if err := json.Unmarshal(m.Payload(), &ack); err != nil {
			log.Printf("[MQTT] ack tidak bisa dibaca: %v", err)
			return
		}
		s.HandleAck(ack)
	})

	c.Subscribe(s.prefix+"/status", 1, func(_ paho.Client, m paho.Message) {
		var st struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(m.Payload(), &st); err != nil {
			return
		}
		s.mu.Lock()
		s.deviceOnline = strings.EqualFold(st.Status, "ONLINE")
		s.mu.Unlock()
	})
}

// ---------------------------------------------------------------------------
// Pengiriman perintah (dashboard -> firmware)
// ---------------------------------------------------------------------------

func (s *MQTTService) getClient() paho.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.client
}

// publishFW mengirim satu pesan CMD_* ke firmware (atau ke simulator bila aktif).
func (s *MQTTService) publishFW(c models.FirmwareCommand) error {
	if s.commandHandler != nil {
		s.commandHandler(c)
		return nil
	}
	client := s.getClient()
	if client == nil || !client.IsConnected() {
		return fmt.Errorf("MQTT belum terhubung ke broker")
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	token := client.Publish(s.prefix+"/command", 1, false, data)
	if !token.WaitTimeout(publishTimeout) {
		return fmt.Errorf("timeout mengirim perintah ke broker")
	}
	return token.Error()
}

// PublishCommand menerjemahkan perintah tingkat dashboard ke protokol firmware.
func (s *MQTTService) PublishCommand(cmd models.MQTTCommandPayload) error {
	switch cmd.Action {

	case "STORE":
		s.startPending(&pendingCmd{CommandID: cmd.CommandID, Action: "STORE", TargetLevel: cmd.TargetLevel, Phase: "WAIT_ITEM"})
		if s.commandHandler != nil { // simulator: letakkan barang virtual di platform
			s.commandHandler(models.FirmwareCommand{
				CommandID: cmd.CommandID,
				Action:    "SIM_PLACE_ITEM",
				Payload:   map[string]interface{}{"weight_grams": cmd.ExpectedWeightG},
			})
		}
		return nil

	case "RETRIEVE":
		s.startPending(&pendingCmd{CommandID: cmd.CommandID, Action: "RETRIEVE", TargetLevel: cmd.TargetLevel, Phase: "UP"})
		if err := s.publishFW(setModeCmd(cmd.CommandID+"-m", "MANUAL")); err != nil {
			s.dropPending(cmd.CommandID)
			return err
		}
		if err := s.publishFW(moveCmd(cmd.CommandID, 2)); err != nil {
			s.dropPending(cmd.CommandID)
			_ = s.publishFW(setModeCmd(cmd.CommandID+"-r", "AUTO"))
			return err
		}
		if s.commandHandler != nil {
			s.commandHandler(models.FirmwareCommand{
				CommandID: cmd.CommandID,
				Action:    "SIM_TAKE_ITEM",
				Payload:   map[string]interface{}{"weight_grams": cmd.ExpectedWeightG},
			})
		}
		return nil

	case "MOVE":
		s.startPending(&pendingCmd{CommandID: cmd.CommandID, Action: "MOVE", TargetLevel: cmd.TargetLevel})
		if err := s.publishFW(moveCmd(cmd.CommandID, cmd.TargetLevel)); err != nil {
			s.dropPending(cmd.CommandID)
			return err
		}
		return nil

	case "HOME":
		return s.publishFW(moveCmd(cmd.CommandID, 1))

	case "STOP":
		if err := s.publishFW(models.FirmwareCommand{CommandID: cmd.CommandID, Action: "CMD_EMERGENCY_STOP"}); err != nil {
			return err
		}
		s.cancelPending("Dibatalkan: Emergency Stop ditekan")
		return nil

	case "RESET":
		return s.publishFW(models.FirmwareCommand{CommandID: cmd.CommandID, Action: "CMD_RESET_ALARM"})

	case "SET_MODE":
		return s.publishFW(setModeCmd(cmd.CommandID, cmd.Mode))

	case "JOG":
		return s.publishFW(models.FirmwareCommand{
			CommandID: cmd.CommandID,
			Action:    "CMD_JOG",
			Payload:   map[string]interface{}{"direction": cmd.Direction, "steps": defaultJogSteps},
		})

	case "TARE":
		return s.publishFW(models.FirmwareCommand{
			CommandID: cmd.CommandID,
			Action:    "CMD_TARE_LOADCELL",
			Payload:   map[string]interface{}{"force": cmd.Force},
		})

	case "ENABLE", "DISABLE":
		return fmt.Errorf("firmware tidak punya perintah %s (pin ENABLE A4988 tidak disambungkan)", cmd.Action)
	}
	return fmt.Errorf("aksi %q tidak dikenal", cmd.Action)
}

func setModeCmd(id, mode string) models.FirmwareCommand {
	return models.FirmwareCommand{CommandID: id, Action: "CMD_SET_MODE", Payload: map[string]interface{}{"mode": mode}}
}

func moveCmd(id string, level int) models.FirmwareCommand {
	if level == 2 {
		// force_override: rak penuh tidak boleh menghalangi lift naik untuk mengambil barang
		return models.FirmwareCommand{CommandID: id, Action: "CMD_MOVE_FLOOR_2", Payload: map[string]interface{}{"force_override": true}}
	}
	return models.FirmwareCommand{CommandID: id, Action: "CMD_MOVE_FLOOR_1"}
}

func (s *MQTTService) SetCommandHandler(h func(cmd models.FirmwareCommand)) {
	s.commandHandler = h
}

func (s *MQTTService) startPending(p *pendingCmd) {
	s.mu.Lock()
	p.StartedAt = time.Now()
	p.BaselineStock = s.latestTele.DeviceStockCount
	s.pending = p
	s.mu.Unlock()
}

func (s *MQTTService) dropPending(commandID string) {
	s.mu.Lock()
	if s.pending != nil && s.pending.CommandID == commandID {
		s.pending = nil
	}
	s.mu.Unlock()
}

func (s *MQTTService) cancelPending(reason string) {
	s.mu.Lock()
	p := s.pending
	s.pending = nil
	s.mu.Unlock()
	if p != nil {
		go s.finalize(p, "FAILED", reason)
	}
}

// HasPendingCommand true bila masih ada transaksi QR / gerak manual yang ditunggu hasilnya.
func (s *MQTTService) HasPendingCommand() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pending != nil
}

func (s *MQTTService) GetLastAck() *AckInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lastAck == nil {
		return nil
	}
	a := *s.lastAck
	return &a
}

// ---------------------------------------------------------------------------
// Penerimaan data (firmware -> dashboard)
// ---------------------------------------------------------------------------

func isHaltAlert(a string) bool {
	return a == "EMERGENCY_STOP_TRIGGERED" || a == "ERR_ALIGNMENT_TIMEOUT" || a == "ERR_HOME_ALIGNMENT_TIMEOUT"
}

func isMovingPos(pos string) bool {
	return strings.HasPrefix(pos, "MOVING_") || strings.HasPrefix(pos, "JOG_")
}

func haltReason(a string) string {
	switch a {
	case "EMERGENCY_STOP_TRIGGERED":
		return "Emergency stop aktif"
	case "ERR_ALIGNMENT_TIMEOUT":
		return "Lift tidak menemukan Lantai 2 (ERR_ALIGNMENT_TIMEOUT)"
	case "ERR_HOME_ALIGNMENT_TIMEOUT":
		return "Lift tidak menemukan Lantai 1 (ERR_HOME_ALIGNMENT_TIMEOUT)"
	}
	return a
}

// deriveFlow memetakan keadaan firmware ke flow_state yang dipakai handler/dashboard.
// IDLE = siap menerima perintah baru.
func deriveFlow(pos, mode, alert string, itemOn bool) string {
	switch {
	case isHaltAlert(alert):
		return "ERROR"
	case isMovingPos(pos):
		return "MOVING"
	case pos == "FLOOR_2":
		if mode == "AUTO" {
			return "UNLOADING" // firmware menunggu U3 membaca barang bertambah
		}
		return "IDLE"
	case pos == "FLOOR_1":
		if alert == "ERR_OVERWEIGHT" || alert == "ERR_FLOOR_2_FULL" {
			return "WAITING"
		}
		if itemOn && mode == "AUTO" {
			return "VALIDASI" // firmware sedang menimbang / segera menaikkan lift
		}
		return "IDLE"
	}
	return "POS_UNKNOWN"
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// deriveLocked mengubah telemetri firmware (bersarang) menjadi models.Telemetry (datar).
// Harus dipanggil dengan s.mu terkunci (memakai s.latestTele & s.moveStarted).
func (s *MQTTService) deriveLocked(fw models.FirmwareTelemetry, now time.Time) models.Telemetry {
	pos := fw.LiftState.PositionStatus
	alert := ""
	if fw.ActiveAlert != nil {
		alert = *fw.ActiveAlert
	}
	flow := deriveFlow(pos, fw.OperationMode, alert, fw.Cargo.ItemOnLiftU1)

	liftStatus := "STOPPED"
	switch {
	case isHaltAlert(alert):
		liftStatus = "FAULT"
	case pos == "MOVING_TO_FLOOR_2" || pos == "JOG_UP":
		liftStatus = "UP"
	case pos == "MOVING_TO_FLOOR_1" || pos == "JOG_DOWN":
		liftStatus = "DOWN"
	}

	travel := 0.0
	if flow == "MOVING" {
		if s.latestTele.FlowState != "MOVING" || s.moveStarted.IsZero() {
			s.moveStarted = now
		}
		travel = round1(now.Sub(s.moveStarted).Seconds())
	} else {
		s.moveStarted = time.Time{}
	}

	cmdID := ""
	if s.pending != nil {
		cmdID = s.pending.CommandID
	}

	return models.Telemetry{
		DeviceID:      fw.DeviceID,
		CurrentLevel:  fw.LiftState.CurrentFloor,
		DistanceCm:    fw.LiftState.U2DistanceCm,
		WeightG:       fw.Cargo.WeightGrams,
		Estop:         false, // tidak ada tombol E-stop fisik; e-stop lewat dashboard => alert + LiftStatus FAULT
		FlowState:     flow,
		LiftStatus:    liftStatus,
		TravelTimeSec: travel,
		Enabled:       true, // pin ENABLE A4988 tidak dipasang: driver selalu aktif (motor_enabled firmware hanya penanda software)
		Mode:          fw.OperationMode,
		CommandID:     cmdID,
		RecordedAt:    now,

		PositionStatus:   pos,
		ActiveAlert:      alert,
		ItemOnPlatform:   fw.Cargo.ItemOnLiftU1,
		U3DistanceCm:     fw.Stock.U3DistanceCm,
		Floor2FreeSlots:  fw.Stock.RemainingEmptySlots,
		DeviceStockCount: fw.Stock.CurrentStockCount,
	}
}

func alarmForAlert(t models.Telemetry) *models.Alarm {
	switch t.ActiveAlert {
	case "ERR_OVERWEIGHT":
		return &models.Alarm{Type: "OVERLOAD", Message: fmt.Sprintf("Beban di platform melebihi batas (%.0f g). Angkat sebagian barang.", t.WeightG)}
	case "ERR_FLOOR_2_FULL":
		return &models.Alarm{Type: "FLOOR_2_FULL", Message: "Rak Lantai 2 penuh: lift menunggu ada ruang kosong."}
	case "WARN_WAIT_U3_TIMEOUT":
		return &models.Alarm{Type: "WAIT_TIMEOUT", Message: "Lift menunggu barang di Lantai 2 lebih dari 60 detik (U3 belum membaca penambahan barang)."}
	case "ERR_ALIGNMENT_TIMEOUT", "ERR_HOME_ALIGNMENT_TIMEOUT":
		return &models.Alarm{Type: "TRAVEL_TIMEOUT", Message: haltReason(t.ActiveAlert) + ". Periksa sensor Ultrasonik 2 dan arah motor."}
	}
	return nil // EMERGENCY_STOP_TRIGGERED dicatat oleh handler StopLift
}

// HandleTelemetry dipanggil untuk tiap pesan telemetri (atau dari simulator).
// retained=true: salinan lama yang disimpan broker; nilainya ditampilkan tetapi tidak
// dianggap bukti perangkat sedang hidup.
func (s *MQTTService) HandleTelemetry(fw models.FirmwareTelemetry, retained bool) {
	now := time.Now()

	s.mu.Lock()
	t := s.deriveLocked(fw, now)
	if retained {
		t.RecordedAt = time.Time{}
		s.latestTele = t
		s.mu.Unlock()
		return
	}

	s.lastSeen = now
	s.deviceOnline = true
	s.offlineAlarmFired = false
	s.latestTele = t

	out := s.evaluateLocked(t, now)
	if t.ActiveAlert != s.lastAlert {
		s.lastAlert = t.ActiveAlert
		if a := alarmForAlert(t); a != nil {
			a.CommandID = t.CommandID
			out.alarms = append(out.alarms, *a)
		}
	}
	s.mu.Unlock()

	go s.runOutcome(out)
	go func(tc models.Telemetry) { _ = db.SaveTelemetry(&tc) }(t)
}

// HandleAck memproses balasan firmware atas sebuah perintah.
func (s *MQTTService) HandleAck(a models.FirmwareAck) {
	info := AckInfo{CommandID: a.CommandID, Status: a.Status, ReasonCode: a.ReasonCode, Message: a.Message, At: time.Now()}

	s.mu.Lock()
	s.lastAck = &info
	var p *pendingCmd
	if a.Status == "REJECTED" && s.pending != nil &&
		(a.CommandID == s.pending.CommandID || a.CommandID == s.pending.CommandID+"-d" || a.CommandID == s.pending.CommandID+"-m") {
		p = s.pending
		s.pending = nil
	}
	s.mu.Unlock()

	log.Printf("[MQTT Ack] %s %s %s %s", a.CommandID, a.Status, a.ReasonCode, a.Message)

	if p != nil {
		reason := a.Message
		if a.ReasonCode != "" {
			reason += " (" + a.ReasonCode + ")"
		}
		go s.finalize(p, "FAILED", reason)
	}
}

// ---------------------------------------------------------------------------
// Kemajuan transaksi
// ---------------------------------------------------------------------------

func (s *MQTTService) timeoutLocked(now time.Time) outcome {
	var out outcome
	p := s.pending
	if p == nil {
		return out
	}
	limit := qrTxnTimeout
	if p.Action == "MOVE" {
		limit = moveTimeout
	}
	if now.Sub(p.StartedAt) > limit {
		out.p, out.result = p, "FAILED"
		out.reason = "Waktu transaksi habis (barang tidak diproses lift dalam batas waktu)"
		s.pending = nil
	}
	return out
}

// evaluateLocked memajukan transaksi yang sedang berjalan berdasarkan telemetri terbaru.
func (s *MQTTService) evaluateLocked(t models.Telemetry, now time.Time) outcome {
	p := s.pending
	if p == nil {
		return outcome{}
	}
	var out outcome
	fail := func(reason string) { out.p, out.result, out.reason = p, "FAILED", reason; s.pending = nil }
	done := func() { out.p, out.result = p, "COMPLETE"; s.pending = nil }

	if isHaltAlert(t.ActiveAlert) {
		fail(haltReason(t.ActiveAlert))
		return out
	}
	if to := s.timeoutLocked(now); to.result != "" {
		return to
	}

	pos := t.PositionStatus
	switch p.Action {

	case "STORE":
		if pos == "MOVING_TO_FLOOR_2" || pos == "FLOOR_2" {
			p.Left = true
		}
		if pos == "FLOOR_1" && t.ItemOnPlatform && t.WeightG > 0 {
			p.Weight = t.WeightG // berat terakhir yang terbaca di Lantai 1 sebelum lift naik
		}
		if p.Left && t.DeviceStockCount > p.BaselineStock {
			done()
			return out
		}
		if p.Left && pos == "FLOOR_1" {
			if p.ReturnedAt.IsZero() {
				p.ReturnedAt = now
			} else if now.Sub(p.ReturnedAt) > returnStockWait {
				fail("Lift sudah kembali ke Lantai 1 tetapi sensor U3 tidak mencatat penambahan barang")
			}
		} else {
			p.ReturnedAt = time.Time{}
		}

	case "RETRIEVE":
		switch p.Phase {
		case "UP":
			if pos == "FLOOR_2" {
				p.Phase = "WAIT_ITEM"
				p.stableSince = time.Time{}
			}
		case "WAIT_ITEM":
			// Turun otomatis hanya setelah Ultrasonik 3 (U3) mengonfirmasi stok rak
			// berkurang 1 (operator benar-benar mengambil barang dari rak). Deteksi
			// barang di platform (load cell) tidak lagi disyaratkan.
			stockDecreased := t.DeviceStockCount <= p.BaselineStock-1
			if pos == "FLOOR_2" && stockDecreased {
				if p.stableSince.IsZero() {
					p.stableSince = now
				} else if now.Sub(p.stableSince) >= itemStableFor {
					p.Weight = t.WeightG
					p.Phase = "DOWN"
					p.stableSince = time.Time{}
					out.send = append(out.send, models.FirmwareCommand{CommandID: p.CommandID + "-d", Action: "CMD_MOVE_FLOOR_1"})
				}
			} else {
				p.stableSince = time.Time{}
			}
		case "DOWN":
			if pos == "FLOOR_1" {
				p.Phase = "WAIT_REMOVE"
				p.stableSince = time.Time{}
			}
		case "WAIT_REMOVE":
			if pos == "FLOOR_1" && !t.ItemOnPlatform {
				if p.stableSince.IsZero() {
					p.stableSince = now
				} else if now.Sub(p.stableSince) >= itemStableFor {
					done()
				}
			} else {
				p.stableSince = time.Time{}
			}
		}

	case "MOVE":
		if isMovingPos(pos) {
			p.Left = true
		}
		targetPos := "FLOOR_" + strconv.Itoa(p.TargetLevel)
		if (p.Left && pos == targetPos) || (!p.Left && pos == targetPos && now.Sub(p.StartedAt) >= 3*time.Second) {
			done()
		}
	}
	return out
}

func (s *MQTTService) runOutcome(out outcome) {
	for _, c := range out.send {
		if err := s.publishFW(c); err != nil {
			log.Printf("[MQTT] gagal kirim %s: %v", c.Action, err)
		}
	}
	for _, a := range out.alarms {
		alarm := a
		if err := db.CreateAlarm(&alarm); err != nil {
			log.Printf("[DB] gagal mencatat alarm %s: %v", alarm.Type, err)
		}
	}
	if out.p != nil && out.result != "" {
		s.finalize(out.p, out.result, out.reason)
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// weightMismatch memvalidasi berat yang terbaca di load cell terhadap berat acuan barang.
//
// Rentang valid TIDAK simetris: minimum = berat acuan apa adanya (barang tidak mungkin
// lebih ringan dari dirinya sendiri), maksimum = acuan + weightToleranceG (toleransi tetap
// dalam gram, sama untuk semua barang). Contoh: acuan 300 g -> kisaran valid 300-800 g.
func weightMismatch(item *models.Item, weight float64) (bool, string) {
	if item == nil || item.ExpectedWeightG <= 0 || weight <= 0 {
		return false, ""
	}
	min := item.ExpectedWeightG
	max := item.ExpectedWeightG + weightToleranceG
	if weight >= min && weight <= max {
		return false, ""
	}
	return true, fmt.Sprintf("Berat sensor (%.2fg) di luar kisaran valid %.2fg-%.2fg (acuan %.2fg, toleransi +%.0fg)",
		weight, min, max, item.ExpectedWeightG, weightToleranceG)
}

// finalize menuliskan hasil transaksi ke database (status perintah, status unit, buku besar, alarm).
func (s *MQTTService) finalize(p *pendingCmd, result, reason string) {
	if p.Action == "RETRIEVE" {
		// Kembalikan AUTO agar barang yang diambil di Lantai 1 tidak dinaikkan lagi oleh firmware.
		if err := s.publishFW(setModeCmd(p.CommandID+"-r", "AUTO")); err != nil {
			log.Printf("[MQTT] gagal mengembalikan mode AUTO setelah RETRIEVE %s: %v (ubah manual di dashboard)", p.CommandID, err)
		}
	}

	cmd, err := db.GetCommandByID(p.CommandID)
	if err != nil || cmd == nil {
		log.Printf("[MQTT] perintah %s tidak ditemukan di DB (err=%v)", p.CommandID, err)
		return
	}

	if result == "COMPLETE" {
		s.completeCommand(p, cmd)
		return
	}
	s.failCommand(p, cmd, reason)
}

func (s *MQTTService) completeCommand(p *pendingCmd, cmd *models.Command) {
	if cmd.UnitID != nil {
		unit, _ := db.GetUnitByID(*cmd.UnitID)
		if unit != nil {
			switch p.Action {
			case "STORE":
				item, _ := db.GetItemByID(unit.ItemID)
				if bad, msg := weightMismatch(item, p.Weight); bad {
					_ = db.UpdateCommandStatus(p.CommandID, "FAILED", &msg)
					_ = db.CreateAlarm(&models.Alarm{Type: "WEIGHT_MISMATCH", Message: msg, CommandID: p.CommandID})
					_ = db.UpdateUnitStatus(unit.ID, "FAILED", nil, nil)
					return
				}
				level := p.TargetLevel
				if level == 0 {
					level = defaultStoreLvl
				}
				var w *float64
				if p.Weight > 0 {
					w = &p.Weight
				}
				_ = db.UpdateUnitStatus(unit.ID, "STORED", &level, w)
				_ = db.RecordMovement(&models.StockMovement{
					UnitID: &unit.ID, CommandID: p.CommandID, Type: "IN", Level: &level, WeightG: w,
					Status: "SUCCESS", Note: "Simpan barang via QR scan",
				})
			case "RETRIEVE":
				item, _ := db.GetItemByID(unit.ItemID)
				if bad, msg := weightMismatch(item, p.Weight); bad {
					_ = db.UpdateCommandStatus(p.CommandID, "FAILED", &msg)
					_ = db.CreateAlarm(&models.Alarm{Type: "WEIGHT_MISMATCH", Message: msg, CommandID: p.CommandID})
					_ = db.UpdateUnitStatus(unit.ID, "FAILED", nil, nil) // barang sudah di Lantai 1: perlu dicek admin
					return
				}
				level := cmd.TargetLevel
				var w *float64
				if p.Weight > 0 {
					w = &p.Weight
				}
				_ = db.UpdateUnitStatus(unit.ID, "OUT", nil, nil)
				_ = db.RecordMovement(&models.StockMovement{
					UnitID: &unit.ID, CommandID: p.CommandID, Type: "OUT", Level: level, WeightG: w,
					Status: "SUCCESS", Note: "Ambil barang ke level 1",
				})
			}
		}
	}
	_ = db.UpdateCommandStatus(p.CommandID, "COMPLETE", nil)
}

func (s *MQTTService) failCommand(p *pendingCmd, cmd *models.Command, reason string) {
	reason = truncate(reason, 250)
	_ = db.UpdateCommandStatus(p.CommandID, "FAILED", &reason)
	_ = db.CreateAlarm(&models.Alarm{
		Type:      "LIFT_FAULT",
		Message:   truncate("Perintah lift gagal: "+reason, 250),
		CommandID: p.CommandID,
	})

	if cmd.UnitID == nil {
		return
	}
	id := *cmd.UnitID
	switch p.Action {
	case "STORE":
		if !p.Left {
			// Lift belum bergerak: tidak ada yang berubah secara fisik, unit bisa dipindai ulang.
			_, _ = db.ClaimUnit(id, "PENDING_IN", "REGISTERED")
		} else {
			_ = db.UpdateUnitStatus(id, "FAILED", nil, nil) // posisi barang tidak pasti: perlu dicek admin
		}
	case "RETRIEVE":
		if p.Phase == "DOWN" || p.Phase == "WAIT_REMOVE" {
			_ = db.UpdateUnitStatus(id, "FAILED", nil, nil) // barang sudah di platform: perlu dicek admin
		} else {
			_, _ = db.ClaimUnit(id, "PENDING_OUT", "STORED") // barang masih di rak
		}
	}
}

// ---------------------------------------------------------------------------
// Watchdog & akses status
// ---------------------------------------------------------------------------

func (s *MQTTService) statusLocked(now time.Time) string {
	if s.deviceOnline && !s.lastSeen.IsZero() && now.Sub(s.lastSeen) <= offlineAfter {
		return "online"
	}
	return "offline"
}

func (s *MQTTService) watchdog() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		now := time.Now()
		var out outcome

		s.mu.Lock()
		out = s.timeoutLocked(now)
		fireAlarm := false
		if !s.lastSeen.IsZero() && s.statusLocked(now) == "offline" && !s.offlineAlarmFired {
			s.offlineAlarmFired = true
			fireAlarm = true
		}
		s.mu.Unlock()

		if fireAlarm {
			go func() {
				_ = db.CreateAlarm(&models.Alarm{
					Type:    "DEVICE_OFFLINE",
					Message: "Perangkat ESP32 offline (tidak ada telemetri > 10 detik)",
				})
			}()
		}
		if out.result != "" {
			go s.runOutcome(out)
		}
	}
}

func (s *MQTTService) GetCurrentState() (models.Telemetry, string, time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.latestTele, s.statusLocked(time.Now()), s.lastSeen
}

func (s *MQTTService) UpdateStateDirectly(tele models.Telemetry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastSeen = time.Now()
	s.deviceOnline = true
	s.latestTele = tele
}
