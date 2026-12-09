// Package bambu decodes the MIFARE Classic 1K tags found on Bambu Lab
// filament spools. The layout follows the community documentation at
// https://github.com/Bambu-Research-Group/RFID-Tag-Guide.
package bambu

import (
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	BlockSize = 16
	// MinBlocks is how many blocks (sectors 0-4, minus the last two) a dump
	// must contain for Parse to find every field it reads.
	MinBlocks = 18
)

var masterKey = []byte{0x9a, 0x75, 0x9c, 0xf2, 0xc4, 0xf7, 0xca, 0xff, 0x22, 0x2c, 0xb9, 0x76, 0x9b, 0x41, 0xbc, 0x96}

// Tag is the decoded content of a spool tag.
type Tag struct {
	TagUID       string  // hex, 4 bytes
	TrayUID      string  // hex, 16 bytes; identical on both tags of one spool
	MaterialID   string  // e.g. GFA00
	VariantID    string  // e.g. A00-K0
	Material     string  // e.g. PLA
	Detail       string  // e.g. PLA Basic
	ColorHex     string  // RRGGBBAA
	Color2Hex    string  // RRGGBBAA, empty unless the filament has two colours
	NominalG     int     // filament weight when new, grams
	DiameterMM   float64 //
	DryTempC     int
	DryHours     int
	BedTempC     int
	HotendMaxC   int
	HotendMinC   int
	SpoolWidthMM float64
	ProducedAt   string // "2024-03-15 10:22"
	LengthM      int
}

// DeriveKeys returns the sixteen sector A-keys for a tag UID.
func DeriveKeys(uid []byte) ([16][6]byte, error) {
	var keys [16][6]byte
	okm, err := hkdf.Key(sha256.New, uid, masterKey, "RFID-A\x00", 16*6)
	if err != nil {
		return keys, err
	}
	for i := range keys {
		copy(keys[i][:], okm[i*6:])
	}
	return keys, nil
}

func str(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	s := strings.TrimSpace(string(b))
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return ""
		}
	}
	return s
}

// Parse decodes a raw dump: the tag's blocks concatenated from block 0.
func Parse(dump []byte) (*Tag, error) {
	if len(dump) < MinBlocks*BlockSize {
		return nil, fmt.Errorf("dump too short: got %d bytes, need at least %d", len(dump), MinBlocks*BlockSize)
	}
	blk := func(n int) []byte { return dump[n*BlockSize : (n+1)*BlockSize] }
	u16 := func(b []byte) int { return int(binary.LittleEndian.Uint16(b)) }

	t := &Tag{
		TagUID:     hex.EncodeToString(blk(0)[:4]),
		VariantID:  str(blk(1)[:8]),
		MaterialID: str(blk(1)[8:]),
		Material:   str(blk(2)),
		Detail:     str(blk(4)),
		ColorHex:   hex.EncodeToString(blk(5)[:4]),
		NominalG:   u16(blk(5)[4:]),
		DryTempC:   u16(blk(6)[0:]),
		DryHours:   u16(blk(6)[2:]),
		BedTempC:   u16(blk(6)[6:]),
		HotendMaxC: u16(blk(6)[8:]),
		HotendMinC: u16(blk(6)[10:]),
		TrayUID:    hex.EncodeToString(blk(9)),
		LengthM:    u16(blk(14)[4:]),
	}
	if d := float64(math.Float32frombits(binary.LittleEndian.Uint32(blk(5)[8:]))); d > 0.5 && d < 5 {
		t.DiameterMM = math.Round(d*100) / 100
	}
	t.SpoolWidthMM = float64(u16(blk(10)[4:])) / 100
	if p := strings.Split(str(blk(12)), "_"); len(p) == 5 {
		t.ProducedAt = fmt.Sprintf("%s-%s-%s %s:%s", p[0], p[1], p[2], p[3], p[4])
	}
	if b := blk(16); u16(b) == 2 && u16(b[2:]) >= 2 {
		t.Color2Hex = hex.EncodeToString([]byte{b[7], b[6], b[5], b[4]}) // stored as ABGR
	}
	if t.Detail == "" {
		t.Detail = t.Material
	}
	if t.Material == "" || t.TrayUID == strings.Repeat("0", 32) {
		return nil, errors.New("not a Bambu Lab filament tag, or the read was incomplete")
	}
	return t, nil
}

// Encode builds a dump that Parse reads back as t. It exists for the
// simulator and tests; it does not produce a tag a printer would accept.
func Encode(t Tag) ([]byte, error) {
	d := make([]byte, 20*BlockSize)
	blk := func(n int) []byte { return d[n*BlockSize : (n+1)*BlockSize] }
	put := func(dst []byte, h string, n int) error {
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != n {
			return fmt.Errorf("%q is not %d hex bytes", h, n)
		}
		copy(dst, b)
		return nil
	}
	if err := put(blk(0), t.TagUID, 4); err != nil {
		return nil, err
	}
	if err := put(blk(5), t.ColorHex, 4); err != nil {
		return nil, err
	}
	if err := put(blk(9), t.TrayUID, 16); err != nil {
		return nil, err
	}
	copy(blk(1)[:8], t.VariantID)
	copy(blk(1)[8:], t.MaterialID)
	copy(blk(2), t.Material)
	copy(blk(4), t.Detail)
	le := binary.LittleEndian
	le.PutUint16(blk(5)[4:], uint16(t.NominalG))
	le.PutUint32(blk(5)[8:], math.Float32bits(float32(t.DiameterMM)))
	le.PutUint16(blk(6)[0:], uint16(t.DryTempC))
	le.PutUint16(blk(6)[2:], uint16(t.DryHours))
	le.PutUint16(blk(6)[6:], uint16(t.BedTempC))
	le.PutUint16(blk(6)[8:], uint16(t.HotendMaxC))
	le.PutUint16(blk(6)[10:], uint16(t.HotendMinC))
	le.PutUint16(blk(10)[4:], uint16(math.Round(t.SpoolWidthMM*100)))
	if len(t.ProducedAt) == 16 {
		copy(blk(12), strings.NewReplacer("-", "_", " ", "_", ":", "_").Replace(t.ProducedAt))
	}
	le.PutUint16(blk(14)[4:], uint16(t.LengthM))
	if t.Color2Hex != "" {
		c := make([]byte, 4)
		if err := put(c, t.Color2Hex, 4); err != nil {
			return nil, err
		}
		le.PutUint16(blk(16), 2)
		le.PutUint16(blk(16)[2:], 2)
		copy(blk(16)[4:], []byte{c[3], c[2], c[1], c[0]})
	}
	return d, nil
}
