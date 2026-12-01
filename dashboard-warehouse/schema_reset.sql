-- BERBAHAYA: menghapus SEMUA tabel dan data gudang. Hanya untuk development.
-- Setelah ini jalankan schema.sql. Tabel users tidak ikut dihapus.
USE smart_warehouse;
SET FOREIGN_KEY_CHECKS = 0;
DROP TABLE IF EXISTS stock_movements;
DROP TABLE IF EXISTS commands;
DROP TABLE IF EXISTS item_units;
DROP TABLE IF EXISTS items;
DROP TABLE IF EXISTS shelf_levels;
DROP TABLE IF EXISTS telemetry;
DROP TABLE IF EXISTS alarms;
DROP TABLE IF EXISTS settings;
SET FOREIGN_KEY_CHECKS = 1;
