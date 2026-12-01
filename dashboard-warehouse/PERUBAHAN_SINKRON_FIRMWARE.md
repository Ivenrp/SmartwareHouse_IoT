# Sinkronisasi dashboard <-> firmware ESP32 (SMART-WH-LIFT-01)

## Penyebab error build (errors.txt)
`handlers/` sudah versi baru, tetapi `models/`, `db/db.go`, `mqtt/` dan `simulator/` masih versi
lama dengan protokol berbeda dari firmware. Sekarang semuanya mengikuti firmware.

## Protokol MQTT
| Hal | Sebelumnya (backend) | Sekarang (sama dengan .ino) |
|---|---|---|
| Topik | `warehouse/lift01/...` (di-hardcode) | `MQTT_TOPIC_PREFIX` = `warehouse/lift-01` + `/telemetry` `/command` `/ack` `/status` |
| Telemetri | JSON datar | JSON bersarang (`lift_state`, `stock_management`, `cargo_sensor`, `active_alert`) |
| Perintah | `STORE`, `MOVE`, `JOG`, ... | `CMD_MOVE_FLOOR_1/2`, `CMD_JOG`, `CMD_SET_MODE`, `CMD_TARE_LOADCELL`, `CMD_RESET_ALARM`, `CMD_EMERGENCY_STOP` |
| Hasil | topik `event` (tidak ada di firmware) | topik `ack` + pengamatan telemetri |
| Online | heartbeat 10 dtk | telemetri segar + status LWT; telemetri *retained* lama tidak dianggap bukti hidup |

## Cara transaksi QR diterjemahkan (firmware tidak punya perintah STORE/RETRIEVE)
- **STORE**: tidak ada pesan ke firmware. Operator meletakkan barang di platform Lantai 1, firmware
  menaikkan lift sendiri. Selesai saat `current_stock_count` (U3) bertambah setelah lift sempat naik.
  Gagal bila alignment timeout / E-stop / lift kembali tetapi stok tidak bertambah dalam 30 dtk / 10 menit habis.
- **RETRIEVE**: mode MANUAL -> `CMD_MOVE_FLOOR_2` (force_override) -> barang dari rak diletakkan di platform
  -> `CMD_MOVE_FLOOR_1` -> selesai saat barang diambil di Lantai 1 -> mode dikembalikan ke AUTO.
  (MANUAL dipakai sementara supaya firmware tidak menaikkan lagi barang yang baru diturunkan.)
- Hanya satu transaksi berjalan; E-STOP membatalkannya.

## Pemetaan status
`flow_state`: IDLE, VALIDASI (ada barang di Lantai 1), MOVING, UNLOADING (Lantai 2 mode AUTO), WAITING
(overweight / rak penuh), ERROR (e-stop / alignment timeout), POS_UNKNOWN.
`estop` selalu false (tidak ada tombol fisik); e-stop tampil sebagai `lift_status=FAULT` + `active_alert`.
`enabled` selalu true (pin ENABLE A4988 tidak dipasang).

## File yang berubah
- `models/models.go`  : field diagnostik di `Telemetry`, `Force`, struct payload firmware (payload lama dihapus)
- `mqtt/client.go`    : ditulis ulang (penerjemah protokol, pelacak transaksi, alarm dari `active_alert`)
- `simulator/lift_simulator.go` : ditulis ulang sebagai emulator firmware (`ENABLE_SIMULATOR=true`)
- `db/extra.go` (baru): `CreateUnitFromQR`, `GetCommandsByUnit`, `GetMovementsByUnit`
- `handlers/api.go`   : `last_ack` di status, guard transaksi berjalan, ENABLE/DISABLE -> 501,
                        ganti mode boleh saat Lantai 2 menunggu, jog/home ditolak saat bergerak, cek U3 penuh
- `web/index.html`    : menampilkan penolakan dari firmware di panel Kendali
- `.env`              : `MQTT_BROKER=tcp://broker.hivemq.com:1883`, `ENABLE_SIMULATOR=false`

## Perhatikan
1. Build ulang: `go build` (server.exe lama sudah usang dan tidak disertakan).
2. Firmware hanya mendeteksi barang **>= 400 g** (`ITEM_ON_GRAMS`). Barang contoh di schema.sql (250 g)
   tidak akan pernah memicu lift. Ubah `ITEM_ON_GRAMS`/`ITEM_OFF_GRAMS` atau gunakan barang lebih berat.
3. `broker.hivemq.com` adalah broker publik tanpa autentikasi: siapa pun yang tahu topiknya bisa mengirim
   `CMD_JOG` / `CMD_EMERGENCY_STOP`. Pakai broker pribadi/HiveMQ Cloud dengan user & password untuk produksi.
4. Pengaturan `max_load_g` di dashboard tidak dikirim ke firmware (batasnya konstanta `MAX_WEIGHT_GRAMS`).
