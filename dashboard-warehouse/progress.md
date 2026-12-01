# Progress — Perbaikan Logika RETRIEVE & Validasi Berat

Status: **selesai & tervalidasi (build + test lulus)**. File ini dibuat sebelum sesi mendekati
batas, supaya perubahan dan alasannya tidak hilang.

## 1. Retrieve: turun otomatis menunggu konfirmasi Ultrasonik 3 (stok -1)

**Sebelum**: di `mqtt/client.go`, fase `WAIT_ITEM` (setelah lift naik ke Lantai 2 untuk transaksi
RETRIEVE) hanya menunggu load cell mendeteksi ada barang di platform (`ItemOnPlatform`) stabil 2
detik, lalu langsung mengirim `CMD_MOVE_FLOOR_1` (turun). Sensor Ultrasonik 3 / jumlah stok rak
(`DeviceStockCount`) sama sekali tidak dicek pada fase ini.

**Sesudah** (`mqtt/client.go`, fungsi `evaluateLocked`, case `"RETRIEVE"` / `"WAIT_ITEM"`):
Lift hanya diperintah turun bila **kedua** syarat terpenuhi:
1. Posisi lift = `FLOOR_2`
2. **Ultrasonik 3 (U3) mengonfirmasi stok rak berkurang 1** dibanding baseline saat transaksi
   dimulai: `DeviceStockCount <= BaselineStock - 1`

(Syarat deteksi barang di platform lewat load cell / `ItemOnPlatform` sudah dihapus dari fase
ini.)

Semua itu juga harus stabil selama `itemStableFor` (2 detik) sebelum perintah turun dikirim —
sama seperti pola debounce yang sudah dipakai di tempat lain pada file ini.

Ini sesuai dengan firmware yang sudah ada: `CurrentStockCount` di firmware/simulator baru berubah
beberapa detik setelah rak terbaca stabil (lihat `simulator/lift_simulator.go`, `updateStock()`:
butuh rak stabil 5 detik dulu). Jadi perubahan ini membuat dashboard benar-benar menunggu bukti
dari U3, bukan cuma dari load cell.

**File yang diubah**: `mqtt/client.go` (fase `WAIT_ITEM` dalam `evaluateLocked`).

## 2. Validasi berat load cell pakai kisaran, bukan toleransi simetris

**Sebelum**: `weightMismatch()` di `mqtt/client.go` memvalidasi berat terukur dengan toleransi
**simetris** di kedua arah: `|berat - acuan| <= acuan * tolerance_pct`. Validasi ini pun **hanya**
dipanggil untuk transaksi STORE, tidak pernah untuk RETRIEVE.

**Sesudah**: kisaran valid sekarang **asimetris**: minimum = berat acuan apa adanya (barang tidak
mungkin lebih ringan dari beratnya sendiri), maksimum = acuan + **500 gram** (toleransi tetap,
konstanta `weightToleranceG` di `mqtt/client.go`, sama untuk semua barang). Contoh: acuan 300 g →
kisaran valid 300-800 g. Kolom `items.weight_tolerance_pct` dan field toleransi di form barang
tidak lagi dipakai untuk validasi ini.

Validasi ini sekarang juga dijalankan untuk **RETRIEVE** (sebelumnya tidak ada sama sekali), pakai
berat yang sempat terbaca saat barang ada di platform Lantai 2 (`p.Weight`, diisi di langkah
`WAIT_ITEM` yang sama dengan perbaikan #1). Kalau berat di luar kisaran, transaksi RETRIEVE
ditandai `FAILED`, dicatat alarm `WEIGHT_MISMATCH`, dan status unit diset `FAILED` (perlu dicek
admin) — polanya disamakan dengan STORE yang sudah ada.

**File yang diubah**:
- `mqtt/client.go`, fungsi `weightMismatch()` — formula diganti jadi rentang `[acuan, acuan + 500 g]`.
- `mqtt/client.go`, fungsi `completeCommand()`, case `"RETRIEVE"` — tambah pemanggilan
  `weightMismatch()` sebelum mencatat unit sebagai `OUT`.

## Verifikasi yang sudah dilakukan
- `go build ./...` — berhasil (lingkungan offline, jadi dependensi di-download manual dari mirror
  GitHub langsung untuk sekali uji; **go.mod asli (go 1.27.0, tanpa `replace`) sudah dikembalikan**
  — tidak ada perubahan dependensi yang tersisa di repo).
- `go vet ./...` — tidak ada temuan.
- `go test ./...` — semua paket lulus (`auth`, `db`, `handlers`).
- Ditelusuri manual terhadap `simulator/lift_simulator.go` untuk memastikan urutan
  rack → stock (U3) di simulator cocok dengan syarat baru di `evaluateLocked` (lihat §1).

## Asumsi / hal yang perlu dikonfirmasi ke Anda
1. Toleransi sekarang buffer **tetap 500 gram** di atas berat acuan (bukan persentase). Kalau yang
   dimaksud sebenarnya batas atas mutlak 500 g (bukan acuan + 500 g), beri tahu saya.
2. Saat berat RETRIEVE tidak valid, lift **tidak dibatalkan di tengah jalan** (karena load cell
   sudah terlanjur membaca berat sebelum lift sempat turun) — baru ditandai gagal setelah seluruh
   siklus (naik → ambil → turun → diambil operator) selesai, mengikuti pola STORE yang sudah ada
   di kode sebelumnya. Kalau Anda ingin lift **berhenti di Lantai 2** begitu berat tidak valid
   (tidak usah turun dulu), itu perubahan arsitektur yang lebih besar (perlu akses data barang di
   dalam `evaluateLocked`, saat ini fungsi itu murni dari telemetri) — beri tahu kalau itu yang
   diinginkan.
3. Belum menguji terhadap broker MQTT / ESP32 asli (hanya build, vet, test, dan telusur kode vs
   simulator) — sebaiknya dicoba dulu dengan `ENABLE_SIMULATOR=true` sebelum ke perangkat asli.

## Belum dikerjakan / tidak diminta
- Tidak ada perubahan pada `web/index.html` atau firmware `.ino` (di luar paket ini).
- Kolom/field `weight_tolerance_pct` masih ada di database dan form barang, tetapi sudah tidak
  memengaruhi validasi berat.
