package store

import (
	"encoding/base64"
	"math"
	"testing"
	"time"
)

// TestCursor_RoundTrip — N34：游标为不透明串，前端原样回传；
// 编码 → 解码须无损（时间按 RFC3339Nano、id 原样）。
func TestCursor_RoundTrip(t *testing.T) {
	cases := []struct {
		name string
		at   time.Time
		id   string
	}{
		{"millis_utc", time.UnixMilli(1764115200123).UTC(), "674a1b2c3d4e5f60718293a4"},
		{"zero_time_null_last_message_at", time.Time{}, "conv-uuid"},
		{"epoch", time.Unix(0, 0).UTC(), "000000000000000000000000"},
		{"nanos_preserved", time.Unix(1764115200, 123456789).UTC(), "id-1"},
		{"empty_id", time.UnixMilli(1764115200000).UTC(), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := EncodeCursor(c.at, c.id)
			if s == "" {
				t.Fatal("EncodeCursor returned empty string")
			}
			gotAt, gotID, err := DecodeCursor(s)
			if err != nil {
				t.Fatalf("DecodeCursor(%q): %v", s, err)
			}
			if !gotAt.Equal(c.at) {
				t.Errorf("time = %v, want %v", gotAt, c.at)
			}
			if gotID != c.id {
				t.Errorf("id = %q, want %q", gotID, c.id)
			}
		})
	}
}

// TestCursor_Opaque — N34：游标不得是可直接拼接的明文（base64url，无填充、URL 安全）。
func TestCursor_Opaque(t *testing.T) {
	at := time.UnixMilli(1764115200123).UTC()
	s := EncodeCursor(at, "674a1b2c3d4e5f60718293a4")
	if _, err := base64.RawURLEncoding.DecodeString(s); err != nil {
		t.Errorf("cursor is not base64url (no padding): %q (%v)", s, err)
	}
	for _, bad := range []byte{'=', '+', '/', '\n', ' '} {
		for i := 0; i < len(s); i++ {
			if s[i] == bad {
				t.Errorf("cursor contains non URL-safe byte %q: %q", bad, s)
			}
		}
	}
}

// TestCursor_Invalid — N34 / §9.5：非法 cursor → 400，解码必须报错而非静默返回零值。
func TestCursor_Invalid(t *testing.T) {
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	cases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"not_base64", "!!!not-base64!!!"},
		{"base64_of_garbage", b64("hello world")},
		{"base64_of_json_array", b64(`[1,2]`)},
		{"missing_t", b64(`{"id":"x"}`)},
		{"missing_id", b64(`{"t":"2026-11-26T00:00:00Z"}`)},
		{"bad_time_format", b64(`{"t":"26-11-2026","id":"x"}`)},
		{"empty_time", b64(`{"t":"","id":"x"}`)},
		{"t_not_string", b64(`{"t":1764115200,"id":"x"}`)},
		{"id_not_string", b64(`{"t":"2026-11-26T00:00:00Z","id":7}`)},
		{"padded_base64", base64.URLEncoding.EncodeToString([]byte(`{"t":"2026-11-26T00:00:00Z","id":"x"}`))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, _, err := DecodeCursor(c.in); err == nil {
				t.Errorf("DecodeCursor(%q) = nil error, want error", c.in)
			}
		})
	}
}

// TestSeqCursor_RoundTrip — N34：会话历史游标即上一页末条 seq（十进制串）。
func TestSeqCursor_RoundTrip(t *testing.T) {
	cases := []uint64{0, 1, 7, 200, 1 << 32, math.MaxUint64}
	for _, want := range cases {
		s := EncodeSeqCursor(want)
		got, err := DecodeSeqCursor(s)
		if err != nil {
			t.Fatalf("DecodeSeqCursor(%q): %v", s, err)
		}
		if got != want {
			t.Errorf("seq = %d, want %d", got, want)
		}
	}
}

// TestSeqCursor_Invalid — uint64 边界：极大值合法、超界与非法形态一律 error（→ 400）。
func TestSeqCursor_Invalid(t *testing.T) {
	cases := []string{
		"", "-1", "18446744073709551616", "99999999999999999999999999",
		"abc", "1.5", "1e3", "007", "+5", " 5", "5 ", "0x10",
	}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			if _, err := DecodeSeqCursor(in); err == nil {
				t.Errorf("DecodeSeqCursor(%q) = nil error, want error", in)
			}
		})
	}
}

// TestSeqCursor_MaxUint64Accepted — 18446744073709551615 须可解码（位点越界由 service 判，
// 不是游标解码的职责）；18446744073709551616 须在解码层即拒。
func TestSeqCursor_MaxUint64Accepted(t *testing.T) {
	got, err := DecodeSeqCursor("18446744073709551615")
	if err != nil || got != math.MaxUint64 {
		t.Errorf("max uint64 = %d, %v; want %d, nil", got, err, uint64(math.MaxUint64))
	}
	if _, err := DecodeSeqCursor("18446744073709551616"); err == nil {
		t.Error("overflow uint64 accepted, want error")
	}
}
