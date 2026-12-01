package config

import (
	"os"
	"strconv"
)

type Config struct {
	Port            string
	APIToken        string // legacy, tidak dipakai lagi oleh middleware (diganti login admin/staff)
	DBUser          string
	DBPassword      string
	DBHost          string
	DBPort          string
	DBName          string
	MQTTBroker      string
	MQTTClientID    string
	MQTTUsername    string
	MQTTPassword    string
	MQTTTopicPrefix string
	EnableSimulator bool

	// Autentikasi (admin / staff)
	JWTSecret     string // kosong = dibuat acak tiap start (semua sesi login hangus saat restart)
	TokenTTLHours int    // masa berlaku token login
	AdminPassword string // password akun "admin" saat tabel users masih kosong
	StaffPassword string // password akun "staff" saat tabel users masih kosong
	WebDir        string // folder file web (index.html)
}

func LoadConfig() *Config {
	loadDotEnv(".env") // .env dibaca dari folder tempat server dijalankan
	return &Config{
		Port:            getEnv("PORT", "8080"),
		APIToken:        getEnv("API_TOKEN", ""),
		DBUser:          getEnv("DB_USER", "root"),
		DBPassword:      getEnv("DB_PASSWORD", ""),
		DBHost:          getEnv("DB_HOST", "127.0.0.1"),
		DBPort:          getEnv("DB_PORT", "3306"),
		DBName:          getEnv("DB_NAME", "smart_warehouse"),
		MQTTBroker:      getEnv("MQTT_BROKER", ""), // e.g. "ssl://xxxx.hivemq.cloud:8883" or "tcp://localhost:1883"
		MQTTClientID:    getEnv("MQTT_CLIENT_ID", "warehouse-backend"),
		MQTTUsername:    getEnv("MQTT_USERNAME", ""),
		MQTTPassword:    getEnv("MQTT_PASSWORD", ""),
		MQTTTopicPrefix: getEnv("MQTT_TOPIC_PREFIX", "warehouse/lift-01"), // harus sama dengan topik di firmware ESP32
		EnableSimulator: getEnvAsBool("ENABLE_SIMULATOR", false),          // default aman: produksi tidak boleh memalsukan telemetri

		JWTSecret:     getEnv("JWT_SECRET", ""),
		TokenTTLHours: getEnvAsInt("TOKEN_TTL_HOURS", 12),
		AdminPassword: getEnv("ADMIN_PASSWORD", "admin123"),
		StaffPassword: getEnv("STAFF_PASSWORD", "staff123"),
		WebDir:        getEnv("WEB_DIR", "web"),
	}
}

func getEnv(key, defaultVal string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultVal
}

func getEnvAsBool(key string, defaultVal bool) bool {
	if val := os.Getenv(key); val != "" {
		b, err := strconv.ParseBool(val)
		if err == nil {
			return b
		}
	}
	return defaultVal
}

func getEnvAsInt(key string, defaultVal int) int {
	if val := os.Getenv(key); val != "" {
		n, err := strconv.Atoi(val)
		if err == nil && n > 0 {
			return n
		}
	}
	return defaultVal
}
