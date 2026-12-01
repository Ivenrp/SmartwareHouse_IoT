package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"smart-warehouse-backend/auth"
	"smart-warehouse-backend/config"
	"smart-warehouse-backend/db"
	"smart-warehouse-backend/handlers"
	"smart-warehouse-backend/mqtt"
	"smart-warehouse-backend/simulator"
	"strings"
	"syscall"
	"time"
)

func main() {
	log.Println("==================================================")
	log.Println(" SMART WAREHOUSE - GOLANG BACKEND API & MQTT CLIENT")
	log.Println("==================================================")

	cfg := config.LoadConfig()

	// Secret penanda tangan token login
	if cfg.JWTSecret == "" {
		secret, err := auth.NewSecret()
		if err != nil {
			log.Fatalf("[FATAL] Gagal membuat JWT secret: %v", err)
		}
		cfg.JWTSecret = secret
		log.Println("[Auth] JWT_SECRET belum di-set: dibuat acak. Sesi login akan hangus tiap backend restart.")
	}

	if cfg.JWTSecret != "" && len(cfg.JWTSecret) < 32 {
		log.Fatalf("[FATAL] JWT_SECRET terlalu pendek (%d karakter). Minimal 32, mis: openssl rand -base64 48", len(cfg.JWTSecret))
	}

	defaultPasswords := cfg.AdminPassword == "admin123" || cfg.StaffPassword == "staff123"
	if defaultPasswords {
		log.Println("[Auth] PERINGATAN: password awal masih default (admin123/staff123). Set ADMIN_PASSWORD & STAFF_PASSWORD sebelum run pertama di server, atau segera ganti lewat menu Akun.")
	}

	// 1. Connect to Database
	if _, err := db.InitDB(cfg); err != nil {
		log.Fatalf("[FATAL] Failed to initialize database: %v", err)
	}
	// Tabel akun (aman dijalankan berulang, tidak menyentuh tabel lain)
	if err := db.EnsureUsersTable(); err != nil {
		log.Fatalf("[FATAL] Gagal menyiapkan tabel users: %v", err)
	}
	// Di produksi (di belakang proxy), jangan pernah membuat akun awal dengan password default.
	// Hanya berlaku saat tabel users masih kosong, jadi restart biasa tidak terblokir.
	if defaultPasswords && os.Getenv("TRUST_PROXY") == "true" {
		if n, err := db.CountUsers(); err == nil && n == 0 {
			log.Fatal("[FATAL] TRUST_PROXY=true tetapi ADMIN_PASSWORD/STAFF_PASSWORD masih default. Set keduanya sebelum run pertama.")
		}
	}
	if err := db.SeedDefaultUsers(cfg.AdminPassword, cfg.StaffPassword); err != nil {
		log.Fatalf("[FATAL] Gagal membuat akun awal: %v", err)
	}

	go purgeTelemetryLoop()

	// 2. Start MQTT Service (HiveMQ Cloud client)
	mqttSvc := mqtt.NewMQTTService(cfg)
	mqttSvc.Start()

	// 3. Start Hardware Simulator if enabled
	if cfg.EnableSimulator {
		sim := simulator.NewLiftSimulator()
		sim.Start(mqttSvc)
	}

	// 4. Setup REST API Routes
	api := handlers.NewAPIHandler(cfg, mqttSvc)
	mux := http.NewServeMux()

	// Dua middleware:
	//   staff = admin + staff  (fitur QR: generate & scan)
	//   admin = hanya admin    (dashboard, kendali lift, stok, alarm, pengaturan, akun)
	staff := api.StaffAccess
	admin := api.AdminOnly

	// --- Auth (login publik)
	mux.HandleFunc("POST /api/v1/auth/login", api.Login)
	mux.HandleFunc("GET /api/v1/auth/me", staff(api.Me))
	mux.HandleFunc("POST /api/v1/auth/password", staff(api.ChangePassword))

	// --- Fitur QR: admin & staff
	mux.HandleFunc("GET /api/v1/lift/status", staff(api.GetLiftStatus))
	mux.HandleFunc("POST /api/v1/commands", staff(api.CreateCommand))
	mux.HandleFunc("POST /api/v1/lift/stop", staff(api.StopLift)) // keselamatan: siapa pun yang login boleh menghentikan lift
	mux.HandleFunc("GET /api/v1/commands/{id}", staff(api.GetCommand))
	mux.HandleFunc("GET /api/v1/items", staff(api.GetItems))
	mux.HandleFunc("POST /api/v1/items/{id}/units", staff(api.GenerateUnits))
	mux.HandleFunc("GET /api/v1/units/{qr}", staff(api.GetUnitByQR))

	// --- Dashboard & pengelolaan: hanya admin
	mux.HandleFunc("GET /api/v1/lift/telemetry", admin(api.GetLiftTelemetry))
	mux.HandleFunc("POST /api/v1/lift/reset", admin(api.ResetLift))
	mux.HandleFunc("POST /api/v1/lift/enable", admin(api.EnableLift))
	mux.HandleFunc("POST /api/v1/lift/disable", admin(api.DisableLift))
	mux.HandleFunc("POST /api/v1/lift/mode", admin(api.SetLiftMode))
	mux.HandleFunc("POST /api/v1/lift/move", admin(api.ManualMove))
	mux.HandleFunc("POST /api/v1/lift/jog", admin(api.JogLift))
	mux.HandleFunc("POST /api/v1/lift/home", admin(api.HomeLift))
	mux.HandleFunc("POST /api/v1/lift/tare", admin(api.TareLift))

	mux.HandleFunc("POST /api/v1/items", admin(api.CreateItem))
	mux.HandleFunc("PUT /api/v1/items/{id}", admin(api.UpdateItem))
	mux.HandleFunc("DELETE /api/v1/items/{id}", admin(api.DeleteItem))
	mux.HandleFunc("GET /api/v1/items/{id}/units", admin(api.ListItemUnits))
	mux.HandleFunc("DELETE /api/v1/units/{id}", admin(api.DeleteUnit))
	mux.HandleFunc("GET /api/v1/units/{qr}/history", admin(api.GetUnitHistory))

	mux.HandleFunc("GET /api/v1/stock/summary", admin(api.GetStockSummary))
	mux.HandleFunc("GET /api/v1/stock/levels", admin(api.GetStockLevels))
	mux.HandleFunc("POST /api/v1/stock/adjust", admin(api.AdjustStock))
	mux.HandleFunc("GET /api/v1/movements", admin(api.GetMovements))

	mux.HandleFunc("GET /api/v1/alarms", admin(api.GetAlarms))
	mux.HandleFunc("PATCH /api/v1/alarms/{id}/ack", admin(api.AckAlarm))
	mux.HandleFunc("GET /api/v1/settings", admin(api.GetSettings))
	mux.HandleFunc("PUT /api/v1/settings", admin(api.UpdateSettings))

	mux.HandleFunc("GET /api/v1/users", admin(api.ListUsers))
	mux.HandleFunc("POST /api/v1/users", admin(api.CreateUser))
	mux.HandleFunc("PATCH /api/v1/users/{id}/active", admin(api.SetUserActive))
	mux.HandleFunc("DELETE /api/v1/users/{id}", admin(api.DeleteUser))

	// Healthcheck endpoint
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"OK","service":"smart-warehouse-backend"}`))
	})

	// Halaman web (satu aplikasi: login -> scan/generate QR -> dashboard admin)
	mux.Handle("GET /", http.FileServer(http.Dir(cfg.WebDir)))

	serverAddr := ":" + cfg.Port
	srv := &http.Server{
		Addr:              serverAddr,
		Handler:           secure(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Matikan server dengan rapi saat menerima SIGINT/SIGTERM (Docker, systemd, PaaS)
	// ListenAndServe langsung kembali begitu Shutdown dipanggil, jadi main HARUS menunggu
	// Shutdown selesai (done); kalau tidak, proses keluar dan request yang berjalan terputus.
	done := make(chan struct{})
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		<-stop
		log.Println("[Server] Menutup server...")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Printf("[Server] Shutdown tidak bersih: %v", err)
		}
		close(done)
	}()

	log.Printf("[Server] Starting REST API server on http://127.0.0.1%s", serverAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("[FATAL] Server error: %v", err)
	}
	<-done
	log.Println("[Server] Berhenti.")
}

// purgeTelemetryLoop membuang telemetri lama sekali sehari (tabel telemetry tumbuh tanpa batas).
func purgeTelemetryLoop() {
	const keepDays = 30
	for {
		if n, err := db.PurgeTelemetry(keepDays); err != nil {
			log.Printf("[DB] purge telemetri gagal: %v", err)
		} else if n > 0 {
			log.Printf("[DB] telemetri > %d hari dihapus: %d baris", keepDays, n)
		}
		time.Sleep(24 * time.Hour)
	}
}

// secure menambah header keamanan dasar, melarang cache untuk API, dan membatasi ukuran body (1 MB).
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		// 'unsafe-inline' dibutuhkan karena index.html memakai <script>/<style> inline; selebihnya
		// dikunci ke origin sendiri sehingga skrip/koneksi ke domain lain diblokir.
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		if os.Getenv("TRUST_PROXY") == "true" && r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		next.ServeHTTP(w, r)
	})
}
