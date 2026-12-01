-- ============================================================================
-- Smart Warehouse Lift - Skema Database MySQL / MariaDB
-- Dipakai oleh backend Golang (lihat db/db.go untuk query yang menggunakannya)
-- ============================================================================

CREATE DATABASE IF NOT EXISTS smart_warehouse CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
USE smart_warehouse;

-- AMAN dijalankan berulang: file ini TIDAK menghapus tabel atau data apa pun.
-- Untuk mengosongkan database saat development, pakai schema_reset.sql (terpisah, berbahaya).
-- Database lama yang dibuat dari schema versi sebelumnya: jalankan migrations/001_restrict_fk.sql.

-- ---------------------------------------------------------------------------
-- 1. Master barang
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS items (
  id                      BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  sku                     VARCHAR(64)  NOT NULL UNIQUE,
  name                    VARCHAR(191) NOT NULL,
  category                VARCHAR(100) NULL,
  expected_weight_g       DOUBLE       NOT NULL DEFAULT 0,
  weight_tolerance_pct    DOUBLE       NOT NULL DEFAULT 10,
  min_stock               INT          NOT NULL DEFAULT 0,
  created_at              DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at              DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB;

-- ---------------------------------------------------------------------------
-- 2. Unit fisik barang (satu baris = satu label QR yang ditempel)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS item_units (
  id          BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  item_id     BIGINT UNSIGNED NOT NULL,
  serial      VARCHAR(32)  NOT NULL,
  qr_code     VARCHAR(191) NOT NULL UNIQUE,
  status      ENUM('REGISTERED','PENDING_IN','STORED','PENDING_OUT','OUT','FAILED')
              NOT NULL DEFAULT 'REGISTERED',
  level       INT          NULL,
  weight_in_g DOUBLE       NULL,
  stored_at   DATETIME     NULL,
  created_at  DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at  DATETIME     NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  UNIQUE KEY uq_item_serial (item_id, serial),
  CONSTRAINT fk_unit_item FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE RESTRICT,
  INDEX idx_unit_status (status),
  INDEX idx_unit_level (level)
) ENGINE=InnoDB;

-- ---------------------------------------------------------------------------
-- 3. Kapasitas rak per lantai (dipakai untuk cek "rak penuh")
--    NB: firmware ESP32 hanya punya 1 rak fisik (Lantai 2, 4 slot), tapi
--    tabel ini dibuat generik untuk 2 level agar kompatibel dengan API.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS shelf_levels (
  level           INT PRIMARY KEY,
  capacity        INT    NOT NULL DEFAULT 0,
  ref_distance_cm DOUBLE NOT NULL DEFAULT 0,
  is_input_area   BOOLEAN NOT NULL DEFAULT FALSE
) ENGINE=InnoDB;

INSERT INTO shelf_levels (level, capacity, ref_distance_cm, is_input_area) VALUES
  (1, 0, 37.2, TRUE),   -- Lantai 1 = area input, bukan tempat simpan permanen
  (2, 4, 20.0, FALSE)   -- Lantai 2 = 4 slot rak (sesuai MAX_CAPACITY_SLOTS firmware)
ON DUPLICATE KEY UPDATE level = level;   -- tidak menimpa kapasitas yang sudah diubah

-- ---------------------------------------------------------------------------
-- 4. Perintah (commands) yang dikirim ke lift, lewat QR atau manual
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS commands (
  id            BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  command_id    VARCHAR(64) NOT NULL UNIQUE,
  unit_id       BIGINT UNSIGNED NULL,
  action        VARCHAR(32) NOT NULL,
  source        VARCHAR(16) NOT NULL DEFAULT 'MANUAL',
  target_level  INT NULL,
  status        VARCHAR(16) NOT NULL DEFAULT 'PENDING',
  fault_reason  VARCHAR(255) NULL,
  requested_by  VARCHAR(100) NULL,
  created_at    DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  completed_at  DATETIME NULL,
  CONSTRAINT fk_cmd_unit FOREIGN KEY (unit_id) REFERENCES item_units(id) ON DELETE RESTRICT,
  INDEX idx_cmd_status (status),
  INDEX idx_cmd_unit (unit_id)
) ENGINE=InnoDB;

-- ---------------------------------------------------------------------------
-- 5. Buku besar pergerakan stok (IN/OUT/ADJUST)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS stock_movements (
  id          BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  unit_id     BIGINT UNSIGNED NULL,
  command_id  VARCHAR(64) NOT NULL,
  type        VARCHAR(16) NOT NULL,   -- IN, OUT, ADJUST
  level       INT NULL,
  weight_g    DOUBLE NULL,
  status      VARCHAR(16) NOT NULL DEFAULT 'SUCCESS',
  note        VARCHAR(255) NULL,
  created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT fk_move_unit FOREIGN KEY (unit_id) REFERENCES item_units(id) ON DELETE RESTRICT,
  INDEX idx_move_unit (unit_id),
  INDEX idx_move_created (created_at)
) ENGINE=InnoDB;

-- ---------------------------------------------------------------------------
-- 6. Riwayat telemetri (snapshot setiap kali ESP32 mengirim data)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS telemetry (
  id              BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  device_id       VARCHAR(64) NOT NULL,
  current_level   INT NOT NULL DEFAULT 1,
  distance_cm     DOUBLE NOT NULL DEFAULT 0,
  weight_g        DOUBLE NOT NULL DEFAULT 0,
  estop           BOOLEAN NOT NULL DEFAULT FALSE,
  flow_state      VARCHAR(16) NOT NULL DEFAULT 'IDLE',
  lift_status     VARCHAR(16) NOT NULL DEFAULT 'STOPPED',
  travel_time_sec DOUBLE NOT NULL DEFAULT 0,
  enabled         BOOLEAN NOT NULL DEFAULT TRUE,
  mode            VARCHAR(16) NOT NULL DEFAULT 'AUTO',
  command_id      VARCHAR(64) NULL,
  recorded_at     DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  INDEX idx_tele_device_time (device_id, recorded_at),
  INDEX idx_tele_time (recorded_at)
) ENGINE=InnoDB;

-- ---------------------------------------------------------------------------
-- 7. Alarm / notifikasi
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS alarms (
  id               BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  type             VARCHAR(32) NOT NULL,
  message          VARCHAR(255) NOT NULL,
  command_id       VARCHAR(64) NULL,
  is_acknowledged  BOOLEAN NOT NULL DEFAULT FALSE,
  acknowledged_by  VARCHAR(100) NULL,
  created_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  INDEX idx_alarm_ack (is_acknowledged)
) ENGINE=InnoDB;

-- ---------------------------------------------------------------------------
-- 8. Pengaturan sistem (key/value)
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS settings (
  `key`        VARCHAR(64) PRIMARY KEY,
  `value`      VARCHAR(255) NOT NULL,
  description  VARCHAR(255) NULL,
  updated_at   DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB;

INSERT INTO settings (`key`, `value`, description) VALUES
  ('max_load_g', '3000', 'Batas berat maksimal platform lift (gram), samakan dengan MAX_WEIGHT_GRAMS firmware')
ON DUPLICATE KEY UPDATE `key` = `key`;   -- tidak menimpa nilai yang sudah diubah di menu Pengaturan

-- ---------------------------------------------------------------------------
-- Contoh data (boleh dihapus) - satu SKU; unit/QR dibuat dari menu Generate QR
-- ---------------------------------------------------------------------------
INSERT INTO items (sku, name, category, expected_weight_g, weight_tolerance_pct, min_stock)
VALUES ('SKU-001', 'Dus Komponen Elektronik', 'Elektronik', 450, 15, 2)
ON DUPLICATE KEY UPDATE name = VALUES(name);
