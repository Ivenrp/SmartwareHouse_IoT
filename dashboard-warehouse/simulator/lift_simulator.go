package simulator

import (
	"log"
	"math"
	"smart-warehouse-backend/models"
	"smart-warehouse-backend/mqtt"
	"sync"
	"time"
)

// ============================================================================
// Emulator firmware ESP32 (SMART-WH-LIFT-01) untuk menguji dashboard tanpa alat.
// Meniru alur firmware: barang >= 400 g terdeteksi load cell -> lift naik -> menunggu U3
// membaca barang bertambah -> turun. Menerima perintah CMD_* yang sama, membalas ack, dan
// mengirim telemetri bersarang. Operator manusia disimulasikan (SIM_PLACE_ITEM /
// SIM_TAKE_ITEM dari transaksi STORE / RETRIEVE di dashboard).
// ============================================================================

const (
	deviceID          = "SMART-WH-LIFT-01"
	u2Floor1          = 19.8 // pembacaan U2 saat di Lantai 1
	u2Floor2          = 3.2  // pembacaan U2 saat di Lantai 2
	u2Floor2Threshold = 3.8  // U2 < nilai ini = Lantai 2 (sama dengan firmware)
	u2Floor1Arrive    = 19.6 // U2 > nilai ini = Lantai 1 (sama dengan firmware)
	u2ValidMax        = 30.0
	u3Empty           = 24.5
	slotWidth         = 5.2
	maxSlots          = 4
	itemOnG           = 400.0
	itemOffG          = 300.0
	maxWeightG        = 3000.0
	stepCm            = 0.3 // cm per tick (100 ms)
	cmPerFullTravel   = 22.3
	stepsPerTravel    = 3000.0
	tickEvery         = 100 * time.Millisecond
	telemetryEvery    = 2 * time.Second
	operatorDelay     = 3 * time.Second
)

type LiftSimulator struct {
	mu     sync.Mutex
	svc    *mqtt.MQTTService
	stopCh chan struct{}

	mode  string // AUTO | MANUAL
	state string // IDLE, ASCEND, UNLOAD, DESCEND, ERROR_OVER, WAIT_FULL, HALT, JOG
	pos   string // position_status firmware
	floor int
	u2    float64
	alert string

	weight    float64
	item      bool // itemPresent (dengan histeresis seperti firmware)
	idleSince time.Time

	rack        int // barang fisik di rak Lantai 2 (dibaca U3)
	stock       int // stok versi firmware (terkonfirmasi 5 detik)
	stockCand   int
	stockTiming bool
	stockSince  time.Time

	baseline    int
	baselineSet bool
	arrivedAt   time.Time
	detecting   bool
	detectSince time.Time

	jogDir string
	jogEnd time.Time
	jogCm  float64

	retrieving bool
	opWeight   float64
	opAt       time.Time
}

func NewLiftSimulator() *LiftSimulator {
	return &LiftSimulator{
		stopCh: make(chan struct{}),
		mode:   "AUTO",
		state:  "IDLE",
		pos:    "FLOOR_1",
		floor:  1,
		u2:     u2Floor1,
	}
}

func (sim *LiftSimulator) Start(svc *mqtt.MQTTService) {
	log.Println("[Simulator] Emulator firmware ESP32 aktif (device_id " + deviceID + ")")
	sim.svc = svc
	svc.SetCommandHandler(sim.ExecuteCommand)
	go sim.loop()
}

func (sim *LiftSimulator) loop() {
	tick := time.NewTicker(tickEvery)
	defer tick.Stop()
	var lastSent time.Time
	for {
		select {
		case now := <-tick.C:
			var tele models.FirmwareTelemetry
			send := false
			sim.mu.Lock()
			sim.step(now)
			if now.Sub(lastSent) >= telemetryEvery {
				lastSent = now
				tele = sim.telemetryLocked()
				send = true
			}
			sim.mu.Unlock()
			if send {
				sim.svc.HandleTelemetry(tele, false)
			}
		case <-sim.stopCh:
			return
		}
	}
}

// ---------------------------------------------------------------------------
// Fisika & FSM sederhana
// ---------------------------------------------------------------------------

func (sim *LiftSimulator) moving() bool {
	return sim.state == "ASCEND" || sim.state == "DESCEND" || sim.state == "JOG"
}

func (sim *LiftSimulator) slotsFree() int { return maxSlots - sim.rack }

func (sim *LiftSimulator) startAscend() {
	sim.state, sim.pos, sim.alert = "ASCEND", "MOVING_TO_FLOOR_2", ""
}

func (sim *LiftSimulator) startDescend() {
	sim.state, sim.pos, sim.alert = "DESCEND", "MOVING_TO_FLOOR_1", ""
	sim.detecting = false
}

func (sim *LiftSimulator) arriveFloor2(now time.Time) {
	sim.state, sim.pos, sim.floor, sim.alert = "UNLOAD", "FLOOR_2", 2, ""
	sim.arrivedAt = now
	sim.baselineSet = false
	sim.detecting = false
}

func (sim *LiftSimulator) arriveFloor1() {
	sim.state, sim.pos, sim.floor, sim.alert = "IDLE", "FLOOR_1", 1, ""
	sim.idleSince = time.Time{}
}

func (sim *LiftSimulator) tryAscend() {
	switch {
	case sim.weight > maxWeightG:
		sim.state, sim.alert = "ERROR_OVER", "ERR_OVERWEIGHT"
	case sim.slotsFree() <= 0:
		sim.state, sim.alert = "WAIT_FULL", "ERR_FLOOR_2_FULL"
	default:
		sim.startAscend()
	}
}

func (sim *LiftSimulator) step(now time.Time) {
	// histeresis load cell
	if !sim.item && sim.weight >= itemOnG {
		sim.item = true
	} else if sim.item && sim.weight <= itemOffG {
		sim.item = false
	}

	switch sim.state {
	case "ASCEND":
		sim.u2 -= stepCm
		if sim.u2 < u2Floor2Threshold {
			sim.u2 = u2Floor2
			sim.arriveFloor2(now)
		}
	case "DESCEND":
		sim.u2 += stepCm
		if sim.u2 > u2Floor1Arrive {
			sim.u2 = u2Floor1
			sim.arriveFloor1()
		}
	case "JOG":
		if now.After(sim.jogEnd) {
			sim.finishJog(now)
		}
	case "IDLE":
		if sim.mode == "AUTO" && sim.item && sim.pos == "FLOOR_1" {
			if sim.idleSince.IsZero() {
				sim.idleSince = now
			} else if now.Sub(sim.idleSince) >= 2*time.Second {
				sim.idleSince = time.Time{}
				sim.tryAscend()
			}
		} else {
			sim.idleSince = time.Time{}
		}
	case "ERROR_OVER":
		if sim.weight <= maxWeightG {
			sim.state, sim.alert = "IDLE", ""
		}
	case "WAIT_FULL":
		if !sim.item {
			sim.state, sim.alert = "IDLE", ""
		} else if sim.slotsFree() > 0 && sim.mode == "AUTO" {
			sim.startAscend()
		}
	case "UNLOAD":
		sim.unload(now)
	}

	sim.operator(now)
	sim.updateStock(now)
}

// Lantai 2 mode AUTO: tunggu U3 membaca barang bertambah (stabil 1 detik), lalu turun.
func (sim *LiftSimulator) unload(now time.Time) {
	if sim.mode != "AUTO" {
		return
	}
	if !sim.baselineSet {
		if now.Sub(sim.arrivedAt) >= 1500*time.Millisecond {
			sim.baseline = sim.rack
			sim.baselineSet = true
		}
		return
	}
	if sim.rack > sim.baseline {
		if !sim.detecting {
			sim.detecting = true
			sim.detectSince = now
		} else if now.Sub(sim.detectSince) >= time.Second {
			sim.detecting = false
			sim.startDescend()
		}
		return
	}
	sim.detecting = false
	if sim.alert == "" && now.Sub(sim.arrivedAt) >= 60*time.Second {
		sim.alert = "WARN_WAIT_U3_TIMEOUT"
	}
}

// Operator virtual: memindahkan barang antara platform dan rak, atau mengambil barang di Lantai 1.
func (sim *LiftSimulator) operator(now time.Time) {
	act := ""
	switch {
	case sim.pos == "FLOOR_2" && sim.item && !sim.retrieving:
		act = "put_rack"
	case sim.pos == "FLOOR_2" && sim.retrieving && !sim.item:
		act = "take_rack"
	case sim.pos == "FLOOR_1" && sim.state == "IDLE" && sim.retrieving && sim.item:
		act = "take_out"
	}
	if act == "" {
		sim.opAt = time.Time{}
		return
	}
	if sim.opAt.IsZero() {
		sim.opAt = now.Add(operatorDelay)
		return
	}
	if now.Before(sim.opAt) {
		return
	}
	sim.opAt = time.Time{}
	switch act {
	case "put_rack":
		sim.weight = 0
		if sim.rack < maxSlots {
			sim.rack++
		}
	case "take_rack":
		if sim.rack > 0 {
			sim.rack--
		}
		sim.weight = sim.opWeight
	case "take_out":
		sim.weight = 0
		sim.retrieving = false
	}
}

// Stok firmware baru berubah setelah pembacaan U3 stabil 5 detik dan lift tidak bergerak.
func (sim *LiftSimulator) updateStock(now time.Time) {
	if sim.moving() || sim.rack == sim.stock {
		sim.stockTiming = false
		return
	}
	if !sim.stockTiming || sim.rack != sim.stockCand {
		sim.stockTiming, sim.stockCand, sim.stockSince = true, sim.rack, now
	} else if now.Sub(sim.stockSince) >= 5*time.Second {
		sim.stockTiming = false
		sim.stock = sim.rack
	}
}

func (sim *LiftSimulator) finishJog(now time.Time) {
	if sim.jogDir == "UP" {
		sim.u2 -= sim.jogCm
	} else {
		sim.u2 += sim.jogCm
	}
	sim.u2 = math.Min(math.Max(sim.u2, 2.5), u2ValidMax+5)

	switch {
	case sim.u2 > u2Floor1Arrive && sim.u2 < u2ValidMax:
		sim.state, sim.pos, sim.floor = "IDLE", "FLOOR_1", 1
	case sim.u2 < u2Floor2Threshold:
		sim.arriveFloor2(now)
	default:
		sim.state, sim.pos = "IDLE", "MID_TRANSIT_STOPPED"
	}
}

// ---------------------------------------------------------------------------
// Perintah (meniru mqttCallback firmware)
// ---------------------------------------------------------------------------

func payloadFloat(m map[string]interface{}, key string, def float64) float64 {
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return def
}

func payloadBool(m map[string]interface{}, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func payloadString(m map[string]interface{}, key, def string) string {
	if s, ok := m[key].(string); ok && s != "" {
		return s
	}
	return def
}

func newAck(id string, ok bool, code, msg string) *models.FirmwareAck {
	st := "EXECUTED"
	if !ok {
		st = "REJECTED"
	}
	return &models.FirmwareAck{CommandID: id, Status: st, ReasonCode: code, Message: msg}
}

func (sim *LiftSimulator) ExecuteCommand(c models.FirmwareCommand) {
	sim.mu.Lock()
	ack := sim.apply(c, time.Now())
	tele := sim.telemetryLocked()
	sim.mu.Unlock()

	log.Printf("[Simulator] %s (%s)", c.Action, c.CommandID)
	if ack != nil {
		sim.svc.HandleAck(*ack)
	}
	sim.svc.HandleTelemetry(tele, false)
}

func (sim *LiftSimulator) apply(c models.FirmwareCommand, now time.Time) *models.FirmwareAck {
	switch c.Action {

	case "CMD_EMERGENCY_STOP":
		sim.state, sim.pos, sim.alert = "HALT", "MID_TRANSIT_STOPPED", "EMERGENCY_STOP_TRIGGERED"
		return newAck(c.CommandID, true, "OK", "Emergency stop diaktifkan. Motor dihentikan.")

	case "CMD_RESET_ALARM":
		sim.alert = ""
		switch {
		case sim.u2 > u2Floor1Arrive && sim.u2 < u2ValidMax:
			sim.state, sim.pos, sim.floor = "IDLE", "FLOOR_1", 1
		case sim.u2 < u2Floor2Threshold:
			sim.arriveFloor2(now)
		default:
			sim.state = "IDLE"
		}
		return newAck(c.CommandID, true, "OK", "Status alarm berhasil di-reset.")

	case "CMD_SET_MODE":
		m := payloadString(c.Payload, "mode", "AUTO")
		if m != "AUTO" && m != "MANUAL" {
			return newAck(c.CommandID, false, "INVALID_MODE", "Mode tidak dikenal.")
		}
		sim.mode = m
		return newAck(c.CommandID, true, "OK", "Mode diubah ke "+m)

	case "CMD_MOVE_FLOOR_2":
		if sim.state == "HALT" {
			return newAck(c.CommandID, false, "ERR_EMERGENCY_LOCKED", "Reset emergency stop terlebih dahulu.")
		}
		if sim.weight > maxWeightG {
			return newAck(c.CommandID, false, "ERR_OVERWEIGHT", "Beban melebihi batas maksimal.")
		}
		if !payloadBool(c.Payload, "force_override") && sim.slotsFree() <= 0 {
			return newAck(c.CommandID, false, "ERR_FLOOR_2_FULL", "Ruang penyimpanan Lantai 2 penuh.")
		}
		sim.startAscend()
		return newAck(c.CommandID, true, "OK", "Lift bergerak naik menuju Lantai 2.")

	case "CMD_MOVE_FLOOR_1":
		if sim.state == "HALT" {
			return newAck(c.CommandID, false, "ERR_EMERGENCY_LOCKED", "Reset emergency stop terlebih dahulu.")
		}
		sim.startDescend()
		return newAck(c.CommandID, true, "OK", "Lift bergerak turun menuju Lantai 1.")

	case "CMD_TARE_LOADCELL":
		if sim.moving() {
			return newAck(c.CommandID, false, "ERR_LIFT_MOVING", "Tare ditolak saat lift bergerak.")
		}
		if sim.item && !payloadBool(c.Payload, "force") {
			return newAck(c.CommandID, false, "ERR_PLATFORM_NOT_EMPTY", "Kosongkan barang sebelum tare (atau kirim force=true).")
		}
		sim.weight, sim.item = 0, false
		return newAck(c.CommandID, true, "OK", "Load cell berhasil di-tare (nol).")

	case "CMD_JOG":
		if sim.state == "HALT" {
			return newAck(c.CommandID, false, "ERR_EMERGENCY_LOCKED", "Reset emergency stop terlebih dahulu.")
		}
		steps := math.Min(math.Max(payloadFloat(c.Payload, "steps", 200), 1), 3000)
		sim.jogDir = payloadString(c.Payload, "direction", "UP")
		sim.jogCm = steps / stepsPerTravel * cmPerFullTravel
		sim.jogEnd = now.Add(time.Duration(steps/400.0*float64(time.Second)) + 200*time.Millisecond)
		sim.state = "JOG"
		sim.pos = "JOG_UP"
		if sim.jogDir == "DOWN" {
			sim.pos = "JOG_DOWN"
		}
		return newAck(c.CommandID, true, "OK", "Jog manual "+sim.jogDir)

	// --- hanya simulator: tindakan operator manusia dari transaksi dashboard ---
	case "SIM_PLACE_ITEM":
		w := payloadFloat(c.Payload, "weight_grams", 0)
		if w <= 0 {
			w = 500
		}
		if w < itemOnG {
			log.Printf("[Simulator] PERINGATAN: berat %.0f g < %.0f g (ITEM_ON_GRAMS). Firmware asli juga TIDAK akan mendeteksi barang ini.", w, itemOnG)
		}
		sim.weight, sim.retrieving = w, false
		return nil

	case "SIM_TAKE_ITEM":
		w := payloadFloat(c.Payload, "weight_grams", 0)
		if w <= 0 {
			w = 500
		}
		if w < itemOnG {
			log.Printf("[Simulator] PERINGATAN: berat %.0f g < %.0f g (ITEM_ON_GRAMS). Firmware asli juga TIDAK akan mendeteksi barang ini.", w, itemOnG)
		}
		if sim.rack == 0 {
			sim.rack, sim.stock = 1, 1 // anggap barang itu memang sudah tersimpan di rak
		}
		sim.retrieving, sim.opWeight = true, w
		return nil
	}
	return newAck(c.CommandID, false, "UNKNOWN_ACTION", "Perintah tidak dikenal.")
}

// ---------------------------------------------------------------------------
// Telemetri (format sama dengan publishTelemetry() firmware)
// ---------------------------------------------------------------------------

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func (sim *LiftSimulator) telemetryLocked() models.FirmwareTelemetry {
	var alert *string
	if sim.alert != "" {
		a := sim.alert
		alert = &a
	}
	free := sim.slotsFree()
	storage := "AVAILABLE"
	if free <= 0 {
		storage = "FULL"
	}
	return models.FirmwareTelemetry{
		DeviceID:      deviceID,
		OperationMode: sim.mode,
		LiftState: models.FirmwareLiftState{
			CurrentFloor:   sim.floor,
			PositionStatus: sim.pos,
			U2DistanceCm:   round1(sim.u2),
			IsAligned:      sim.pos == "FLOOR_1" || sim.pos == "FLOOR_2",
			MotorEnabled:   sim.moving(),
		},
		Stock: models.FirmwareStock{
			CurrentStockCount:   sim.stock,
			MaxCapacitySlots:    maxSlots,
			RemainingEmptySlots: free,
			U3DistanceCm:        round1(u3Empty - float64(sim.rack)*slotWidth),
			StorageStatus:       storage,
			WaitingItemOnU3:     sim.state == "UNLOAD",
		},
		Cargo: models.FirmwareCargo{
			ItemOnLiftU1:        sim.item,
			ItemDetectedBy:      "LOADCELL",
			WeightGrams:         round1(sim.weight),
			MaxWeightLimitGrams: maxWeightG,
			IsOverweight:        sim.weight > maxWeightG,
			LoadcellOK:          true,
			CalibrationFactor:   50.5,
		},
		ActiveAlert: alert,
	}
}
