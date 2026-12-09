package bambu

import (
	"encoding/hex"
	"reflect"
	"testing"
)

func TestDeriveKeys(t *testing.T) {
	// Reference values from an independent HMAC-SHA256 HKDF implementation.
	keys, err := DeriveKeys([]byte{0x75, 0x88, 0x6b, 0x1d})
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(keys[0][:]); got != "6e5b0ec6ef7c" {
		t.Errorf("key 0 = %s", got)
	}
	if got := hex.EncodeToString(keys[15][:]); got != "d9805eec7045" {
		t.Errorf("key 15 = %s", got)
	}
}

func TestRoundTrip(t *testing.T) {
	in := Tag{
		TagUID: "75886b1d", TrayUID: "0123456789abcdef0123456789abcdef",
		MaterialID: "GFA00", VariantID: "A00-K0", Material: "PLA", Detail: "PLA Basic",
		ColorHex: "00ae42ff", Color2Hex: "ff0000ff", NominalG: 1000, DiameterMM: 1.75,
		DryTempC: 55, DryHours: 8, BedTempC: 60, HotendMaxC: 230, HotendMinC: 190,
		SpoolWidthMM: 66.25, ProducedAt: "2024-03-15 10:22", LengthM: 330,
	}
	dump, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Parse(dump)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, *out) {
		t.Errorf("round trip mismatch:\n in  %+v\n out %+v", in, *out)
	}
}

func TestParseRejects(t *testing.T) {
	if _, err := Parse(make([]byte, 10)); err == nil {
		t.Error("short dump accepted")
	}
	if _, err := Parse(make([]byte, 320)); err == nil {
		t.Error("blank dump accepted")
	}
}
