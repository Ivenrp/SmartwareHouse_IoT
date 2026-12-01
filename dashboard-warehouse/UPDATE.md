# Pembaruan: urutan penerapan

1. **Backup dulu**: `mysqldump -u USER -p smart_warehouse > backup.sql`
2. **Database lama yang sudah berisi data**: jalankan `migrations/001_restrict_fk.sql` sekali
   (tidak menghapus data). Jangan jalankan `schema.sql` lama lagi: file itu berisi `DROP TABLE`.
   `schema.sql` yang baru aman diulang; `schema_reset.sql` khusus development.
3. Timpa file-file di zip ini ke folder project (jangan timpa `go.mod`, `vendor/`, `db/db.go`, `mqtt/`, ...).
4. `go build` lalu jalankan. Saat start pertama backend menambah kolom `users.token_version`
   dan membuang telemetri > 30 hari setiap hari.
5. `go test ./auth ./handlers`. Tes DB opsional: lihat komentar di `db/integration_test.go`.

Perilaku yang berubah (beri tahu pengguna):
- Password minimal 10 karakter; ganti password membuat perangkat lain harus login ulang.
- Hash password lama (120.000 iterasi) otomatis di-upgrade saat login berikutnya.
- `ENABLE_SIMULATOR` kini default `false`; `JWT_SECRET` (jika diisi) minimal 32 karakter.
- Dengan `TRUST_PROXY=true`, backend menolak start pertama bila password awal masih admin123/staff123.
- Tombol E-STOP (`POST /lift/stop`) kini boleh untuk staff juga (belum ada tombolnya di halaman staff).
- QR: serial hanya `A-Z a-z 0-9 . _ -` (maks 32). STORE selalu ke Lantai 2.
- ID perintah berformat `cmd-<tanggal>-<8 hex>` / `cmd-stop-<8 hex>`; pastikan buffer `command_id` di firmware >= 24 karakter.

## Perbaikan terbaru (lift tidak bergerak / port bentrok)
- `.env`: `PORT=8090` (8080 dipakai Laragon, sehingga yang terbuka malah daftar folder Laragon).
- `schema.sql`: berat barang contoh SKU-001 dari 250 g jadi 450 g. Firmware baru menaikkan lift bila beban >= 400 g (`ITEM_ON_GRAMS`).
  Database yang sudah terlanjur dibuat tidak ikut berubah (ada `ON DUPLICATE KEY UPDATE name` saja). Jalankan:
  `UPDATE items SET expected_weight_g = 450 WHERE sku = 'SKU-001';`
- `server.exe` lama dibuang. Build ulang: `go build -o server.exe .`
- Sebelum deploy publik: ganti `JWT_SECRET`, `ADMIN_PASSWORD`, `STAFF_PASSWORD`, dan pakai broker MQTT pribadi dengan user/password.

## Sinkron Lantai 1 = 19,6 cm (firmware `U2_FLOOR_1_ARRIVE_CM = 19.6`)
- `web/index.html`: `U2_FLOOR1` 24.0 -> 19.6 (animasi posisi platform di tengah jalan).
- `simulator/lift_simulator.go`: `u2Floor1Arrive` 24.0 -> 19.6, `u2Floor1` 25.5 -> 19.8.
- `config/dotenv.go` + `LoadConfig()`: pemuat `.env` (tanpa ini PORT/MQTT di `.env` diabaikan).
- `server.exe` lama dibuang; build ulang `go build -o server.exe .`
