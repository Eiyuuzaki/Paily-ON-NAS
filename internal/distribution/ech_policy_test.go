package distribution

import (
	"encoding/base64"
	"encoding/binary"
	"testing"
)

// buildECHConfigList assembles a structurally valid single-config list.
func buildECHConfigList(publicName string) []byte {
	var contents []byte
	contents = append(contents, 0x01)       // config_id
	contents = append(contents, 0x00, 0x20) // kem_id X25519
	key := []byte{0x01, 0x02, 0x03, 0x04}
	contents = append(contents, 0x00, byte(len(key)))
	contents = append(contents, key...)
	suites := []byte{0x00, 0x01, 0x00, 0x01} // HKDF-SHA256 / AES-128-GCM
	contents = append(contents, 0x00, byte(len(suites)))
	contents = append(contents, suites...)
	contents = append(contents, 0x00) // maximum_name_length
	contents = append(contents, byte(len(publicName)))
	contents = append(contents, publicName...)
	contents = append(contents, 0x00, 0x00) // extensions

	var cfg []byte
	cfg = append(cfg, 0xfe, 0x0d)
	cfg = append(cfg, byte(len(contents)>>8), byte(len(contents)))
	cfg = append(cfg, contents...)

	list := []byte{byte(len(cfg) >> 8), byte(len(cfg))}
	return append(list, cfg...)
}

func TestValidECHConfigFullParse(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(buildECHConfigList("example.com"))
	if !validECHConfig(valid) {
		t.Fatal("structurally valid ECHConfigList rejected")
	}

	// Outer length matches but the inner structure is garbage: the old
	// prefix-only check accepted this.
	garbage := []byte{0x00, 0x06, 0xfe, 0x0d, 0x00, 0x02, 0xff, 0xff}
	if validECHConfig(base64.StdEncoding.EncodeToString(garbage)) {
		t.Fatal("garbage contents accepted")
	}

	// Truncated inside the public key.
	trunc := buildECHConfigList("example.com")
	trunc = trunc[:len(trunc)-3]
	binary.BigEndian.PutUint16(trunc[:2], uint16(len(trunc)-2))
	binary.BigEndian.PutUint16(trunc[4:6], uint16(len(trunc)-6))
	if validECHConfig(base64.StdEncoding.EncodeToString(trunc)) {
		t.Fatal("truncated config accepted")
	}

	// Wrong version.
	badVer := buildECHConfigList("example.com")
	badVer[2], badVer[3] = 0xfe, 0x0c
	if validECHConfig(base64.StdEncoding.EncodeToString(badVer)) {
		t.Fatal("unknown ECH version accepted")
	}

	// Empty list.
	if validECHConfig(base64.StdEncoding.EncodeToString([]byte{0x00, 0x00})) {
		t.Fatal("empty ECHConfigList accepted")
	}
}
