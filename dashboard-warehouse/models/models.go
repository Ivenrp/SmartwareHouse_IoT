package models

import "time"

// JSON Response Wrapper as specified in PRD Section 9.3
type APIResponse struct {
	Data  interface{} `json:"data"`
	Error *APIError   `json:"error"`
}

type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Item struct {
	ID                 int64     `json:"id"`
	SKU                string    `json:"sku"`
	Name               string    `json:"name"`
	Category           string    `json:"category"`
	ExpectedWeightG    float64   `json:"expected_weight_g"`
	WeightTolerancePct float64   `json:"weight_tolerance_pct"`
	MinStock           int       `json:"min_stock"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
	CurrentStock       int       `json:"current_stock,omitempty"`
}

type ItemUnit struct {
	ID        int64      `json:"id"`
	ItemID    int64      `json:"item_id"`
	SKU       string     `json:"sku,omitempty"`
	ItemName  string     `json:"item_name,omitempty"`
	Category  string     `json:"category,omitempty"`
	Serial    string     `json:"serial"`
	QRCode    string     `json:"qr_code"`
	Status    string     `json:"status"` // REGISTERED, PENDING_IN, STORED, PENDING_OUT, OUT, FAILED
	Level     *int       `json:"level"`
	WeightInG *float64   `json:"weight_in_g"`
	StoredAt  *time.Time `json:"stored_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type ShelfLevel struct {
	Level         int     `json:"level"`
	Capacity      int     `json:"capacity"`
	RefDistanceCm float64 `json:"ref_distance_cm"`
	IsInputArea   bool    `json:"is_input_area"`
	OccupiedCount int     `json:"occupied_count"`
	AvailableSlot int     `json:"available_slot"`
}

type Command struct {
	ID          int64      `json:"id"`
	CommandID   string     `json:"command_id"`
	UnitID      *int64     `json:"unit_id"`
	QRCode      string     `json:"qr_code,omitempty"`
	Action      string     `json:"action"` // STORE, RETRIEVE, ENABLE, DISABLE, SET_MODE, MOVE, JOG, HOME, STOP, RESET
	Source      string     `json:"source"` // QR, MANUAL
	TargetLevel *int       `json:"target_level"`
	Status      string     `json:"status"` // PENDING, MOVING, VERIFYING, COMPLETE, FAILED
	FaultReason *string    `json:"fault_reason"`
	RequestedBy string     `json:"requested_by"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type StockMovement struct {
	ID        int64     `json:"id"`
	UnitID    *int64    `json:"unit_id"`
	SKU       string    `json:"sku,omitempty"`
	Serial    string    `json:"serial,omitempty"`
	CommandID string    `json:"command_id"`
	Type      string    `json:"type"` // IN, OUT, ADJUST
	Level     *int      `json:"level"`
	WeightG   *float64  `json:"weight_g"`
	Status    string    `json:"status"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

type Telemetry struct {
	ID            int64     `json:"id,omitempty"`
	DeviceID      string    `json:"device_id"`
	CurrentLevel  int       `json:"current_level"`
	DistanceCm    float64   `json:"distance_cm"`
	WeightG       float64   `json:"weight_g"`
	Estop         bool      `json:"estop"`
	FlowState     string    `json:"flow_state"` // IDLE, VALIDASI, MOVING, VERIFY, COMPLETE
	LiftStatus    string    `json:"lift_status"` // STOPPED, UP, DOWN, BRAKING, FAULT
	TravelTimeSec float64   `json:"travel_time_sec"`
	Enabled       bool      `json:"enabled"`
	Mode          string    `json:"mode"` // AUTO, MANUAL
	CommandID     string    `json:"command_id,omitempty"`
	Timestamp     string    `json:"timestamp,omitempty"`
	RecordedAt    time.Time `json:"recorded_at"`

	// Diagnostik dari firmware ESP32 (tidak disimpan ke tabel telemetry).
	PositionStatus   string  `json:"position_status,omitempty"`
	ActiveAlert      string  `json:"active_alert,omitempty"`
	ItemOnPlatform   bool    `json:"item_on_platform,omitempty"`
	U3DistanceCm     float64 `json:"u3_distance_cm,omitempty"`
	Floor2FreeSlots  int     `json:"floor2_free_slots,omitempty"`
	DeviceStockCount int     `json:"device_stock_count,omitempty"`
}

type Alarm struct {
	ID             int64      `json:"id"`
	Type           string     `json:"type"` // E-STOP, OVERLOAD, TRAVEL_TIMEOUT, WEIGHT_MISMATCH, DEVICE_OFFLINE, LIFT_FAULT
	Message        string     `json:"message"`
	CommandID      string     `json:"command_id"`
	IsAcknowledged bool       `json:"is_acknowledged"`
	AcknowledgedBy *string    `json:"acknowledged_by"`
	CreatedAt      time.Time  `json:"created_at"`
}

type Setting struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Description string `json:"description"`
}

// Request Bodies
type CreateCommandRequest struct {
	QR          string `json:"qr"`
	Action      string `json:"action"` // STORE or RETRIEVE
	TargetLevel int    `json:"target_level"`
	RequestedBy string `json:"requested_by"`
}

type ManualMoveRequest struct {
	TargetLevel int    `json:"target_level"`
	RequestedBy string `json:"requested_by"`
}

type JogRequest struct {
	Direction   string `json:"direction"` // UP or DOWN
	RequestedBy string `json:"requested_by"`
}

type ModeRequest struct {
	Mode        string `json:"mode"` // AUTO or MANUAL
	RequestedBy string `json:"requested_by"`
}

type StockAdjustRequest struct {
	UnitID      int64   `json:"unit_id"`
	TargetLevel *int    `json:"target_level"`
	NewStatus   string  `json:"new_status"` // STORED, OUT
	Reason      string  `json:"reason"`
	RequestedBy string  `json:"requested_by"`
}

type CreateItemRequest struct {
	SKU                string  `json:"sku"`
	Name               string  `json:"name"`
	Category           string  `json:"category"`
	ExpectedWeightG    float64 `json:"expected_weight_g"`
	WeightTolerancePct float64 `json:"weight_tolerance_pct"`
	MinStock           int     `json:"min_stock"`
}

type GenerateUnitsRequest struct {
	Count       int    `json:"count"`
	StartSerial int    `json:"start_serial"`
	Prefix      string `json:"prefix"`
}

// MQTT Payloads as defined in PRD Section 9.2
type MQTTCommandPayload struct {
	CommandID       string  `json:"command_id"`
	Action          string  `json:"action"` // STORE, RETRIEVE, MOVE, JOG, HOME, STOP, RESET, ENABLE, DISABLE, SET_MODE
	QR              string  `json:"qr,omitempty"`
	TargetLevel     int     `json:"target_level,omitempty"`
	ExpectedWeightG float64 `json:"expected_weight_g,omitempty"`
	MaxLoadG        float64 `json:"max_load_g,omitempty"`
	Source          string  `json:"source,omitempty"`
	Direction       string  `json:"direction,omitempty"`
	Mode            string  `json:"mode,omitempty"`
	RequestedBy     string  `json:"requested_by,omitempty"`
	Force           bool    `json:"force,omitempty"` // TARE: abaikan pengecekan "platform tidak kosong"
	Timestamp       string  `json:"timestamp"`
}

// ---------------------------------------------------------------------------
// Protokol MQTT firmware ESP32 (SMART-WH-LIFT-01)
//   telemetry : warehouse/lift-01/telemetry  (JSON bersarang, retained, tiap ~2 dtk)
//   command   : warehouse/lift-01/command    {"command_id","action":"CMD_*","payload":{...}}
//   ack       : warehouse/lift-01/ack        {"command_id","status","reason_code","message"}
//   status    : warehouse/lift-01/status     {"status":"ONLINE"|"OFFLINE"} (retained + LWT)
// ---------------------------------------------------------------------------

type FirmwareLiftState struct {
	CurrentFloor   int     `json:"current_floor"`
	PositionStatus string  `json:"position_status"` // FLOOR_1, FLOOR_2, MOVING_TO_FLOOR_1/2, MID_TRANSIT_STOPPED, JOG_UP, JOG_DOWN
	U2DistanceCm   float64 `json:"ultrasonic_2_distance_cm"`
	IsAligned      bool    `json:"is_aligned"`
	MotorEnabled   bool    `json:"motor_enabled"`
	StepsRemaining int64   `json:"stepper_steps_remaining"`
}

type FirmwareStock struct {
	CurrentStockCount   int     `json:"current_stock_count"`
	MaxCapacitySlots    int     `json:"max_capacity_slots"`
	RemainingEmptySlots int     `json:"remaining_empty_slots"`
	U3DistanceCm        float64 `json:"ultrasonic_3_distance_cm"`
	StorageStatus       string  `json:"storage_status"` // AVAILABLE | FULL
	WaitingItemOnU3     bool    `json:"waiting_item_on_u3"`
}

type FirmwareCargo struct {
	ItemOnLiftU1        bool    `json:"item_on_lift_u1"`
	ItemDetectedBy      string  `json:"item_detected_by"`
	WeightGrams         float64 `json:"weight_grams"`
	MaxWeightLimitGrams float64 `json:"max_weight_limit_grams"`
	IsOverweight        bool    `json:"is_overweight"`
	LoadcellOK          bool    `json:"loadcell_ok"`
	CalibrationFactor   float64 `json:"calibration_factor"`
}

type FirmwareTelemetry struct {
	DeviceID      string            `json:"device_id"`
	OperationMode string            `json:"operation_mode"` // AUTO | MANUAL
	LiftState     FirmwareLiftState `json:"lift_state"`
	Stock         FirmwareStock     `json:"stock_management"`
	Cargo         FirmwareCargo     `json:"cargo_sensor"`
	ActiveAlert   *string           `json:"active_alert"` // null bila tidak ada
}

// FirmwareCommand = pesan di topik .../command yang dipahami firmware.
type FirmwareCommand struct {
	CommandID string                 `json:"command_id"`
	Action    string                 `json:"action"`
	Payload   map[string]interface{} `json:"payload,omitempty"`
}

type FirmwareAck struct {
	CommandID  string `json:"command_id"`
	Status     string `json:"status"` // EXECUTED | REJECTED
	ReasonCode string `json:"reason_code"`
	Message    string `json:"message"`
}
