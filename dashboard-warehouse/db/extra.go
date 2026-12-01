package db

import (
	"smart-warehouse-backend/models"
	"strings"
)

// CreateUnitFromQR mendaftarkan unit baru (status REGISTERED) dengan QR persis seperti yang
// dipindai. Bila QR yang sama sudah didaftarkan scan lain sepersekian detik sebelumnya
// (duplicate key), unit yang sudah ada dikembalikan; ClaimUnit di handler yang menjaga
// supaya hanya satu perintah yang menang.
func CreateUnitFromQR(itemID int64, qr, serial string) (*models.ItemUnit, error) {
	_, err := DB.Exec(`INSERT INTO item_units (item_id, serial, qr_code, status, created_at, updated_at)
		VALUES (?, ?, ?, 'REGISTERED', NOW(), NOW())`, itemID, serial, qr)
	if err != nil && !strings.Contains(err.Error(), "1062") && !strings.Contains(err.Error(), "Duplicate entry") {
		return nil, err
	}
	return GetUnitByQR(qr)
}

// GetCommandsByUnit mengembalikan semua percobaan transaksi satu unit (terbaru dulu, maks 200),
// termasuk yang gagal dan siapa yang meminta.
func GetCommandsByUnit(unitID int64) ([]models.Command, error) {
	rows, err := DB.Query(`
		SELECT c.id, c.command_id, c.unit_id, COALESCE(u.qr_code, ''), c.action, c.source,
		       c.target_level, c.status, c.fault_reason, COALESCE(c.requested_by, ''), c.created_at, c.completed_at
		FROM commands c
		LEFT JOIN item_units u ON u.id = c.unit_id
		WHERE c.unit_id = ?
		ORDER BY c.id DESC
		LIMIT 200`, unitID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []models.Command{}
	for rows.Next() {
		var c models.Command
		if err := rows.Scan(&c.ID, &c.CommandID, &c.UnitID, &c.QRCode, &c.Action, &c.Source,
			&c.TargetLevel, &c.Status, &c.FaultReason, &c.RequestedBy, &c.CreatedAt, &c.CompletedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetMovementsByUnit mengembalikan buku besar IN/OUT/ADJUST satu unit (terbaru dulu, maks 200).
func GetMovementsByUnit(unitID int64) ([]models.StockMovement, error) {
	rows, err := DB.Query(`
		SELECT m.id, m.unit_id, COALESCE(i.sku, ''), COALESCE(u.serial, ''), m.command_id,
		       m.type, m.level, m.weight_g, m.status, COALESCE(m.note, ''), m.created_at
		FROM stock_movements m
		LEFT JOIN item_units u ON u.id = m.unit_id
		LEFT JOIN items i ON i.id = u.item_id
		WHERE m.unit_id = ?
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT 200`, unitID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []models.StockMovement{}
	for rows.Next() {
		var m models.StockMovement
		if err := rows.Scan(&m.ID, &m.UnitID, &m.SKU, &m.Serial, &m.CommandID,
			&m.Type, &m.Level, &m.WeightG, &m.Status, &m.Note, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
