package handlers

import (
	"net/http/httptest"
	"os"
	"testing"
)

func TestValidSKUSerialUsername(t *testing.T) {
	for _, s := range []string{"SKU-001", "a.b_c-1"} {
		if !validSKU(s) {
			t.Errorf("SKU %q harus valid", s)
		}
	}
	for _, s := range []string{"", "A|B", "A B", "a/b", string(make([]byte, 65))} {
		if validSKU(s) {
			t.Errorf("SKU %q harus ditolak", s)
		}
	}
	if validSerial("") || validSerial("x|y") || validSerial("123456789012345678901234567890123") {
		t.Error("serial tidak valid harus ditolak")
	}
	if !validSerial("000001") {
		t.Error("serial numerik harus valid")
	}
	if validUsername("Ab") || validUsername("ada spasi") || !validUsername("budi.s") {
		t.Error("validasi username salah")
	}
}

func TestClientIPUsesLastForwardedEntry(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.5:1234"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9") // entri pertama dipalsukan klien

	os.Setenv("TRUST_PROXY", "true")
	defer os.Unsetenv("TRUST_PROXY")
	if got := clientIP(r); got != "203.0.113.9" {
		t.Fatalf("harus memakai entri terakhir (dari proxy), dapat %s", got)
	}
	os.Setenv("TRUST_PROXY", "false")
	if got := clientIP(r); got != "10.0.0.5" {
		t.Fatalf("tanpa TRUST_PROXY harus RemoteAddr, dapat %s", got)
	}
}

func TestNewIDUniqueAndShort(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 5000; i++ {
		id := newCmdID()
		if len(id) > 24 || seen[id] {
			t.Fatalf("id %q terlalu panjang atau bentrok", id)
		}
		seen[id] = true
	}
}
