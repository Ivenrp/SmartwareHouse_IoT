-- Migrasi 001: untuk database YANG SUDAH BERISI DATA (dibuat dari schema.sql versi lama).
-- Tidak menghapus data. Jalankan sekali:  mysql -u USER -p smart_warehouse < migrations/001_restrict_fk.sql
-- Aman dijalankan ulang untuk FK (DROP lalu ADD); idx_tele_time akan error "Duplicate key name"
-- jika sudah ada, abaikan saja.
--
-- Tujuan: unit/barang yang punya riwayat tidak boleh hilang diam-diam.
--   item_units.item_id  : CASCADE   -> RESTRICT (hapus barang tidak ikut menghapus unit)
--   commands.unit_id    : SET NULL  -> RESTRICT (riwayat tidak menjadi yatim)
--   stock_movements     : SET NULL  -> RESTRICT
-- Konsekuensi: unit yang pernah punya perintah/riwayat tidak bisa dihapus lagi (disengaja).

USE smart_warehouse;

ALTER TABLE item_units DROP FOREIGN KEY fk_unit_item;
ALTER TABLE item_units ADD CONSTRAINT fk_unit_item
  FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE RESTRICT;

ALTER TABLE commands DROP FOREIGN KEY fk_cmd_unit;
ALTER TABLE commands ADD CONSTRAINT fk_cmd_unit
  FOREIGN KEY (unit_id) REFERENCES item_units(id) ON DELETE RESTRICT;

ALTER TABLE stock_movements DROP FOREIGN KEY fk_move_unit;
ALTER TABLE stock_movements ADD CONSTRAINT fk_move_unit
  FOREIGN KEY (unit_id) REFERENCES item_units(id) ON DELETE RESTRICT;

-- Mempercepat pembersihan telemetri harian
ALTER TABLE telemetry ADD INDEX idx_tele_time (recorded_at);

-- Catatan: kolom users.token_version dibuat otomatis oleh backend saat start (EnsureUsersTable).
