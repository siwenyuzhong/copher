package fonts

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

// nameTable builds the bytes of an sfnt 'name' table from records.
type nameRecord struct {
	plat, enc, lang, id uint16
	text                string
}

func nameTable(recs ...nameRecord) []byte {
	strOff := 6 + 12*len(recs)
	var strings []byte
	out := make([]byte, strOff)
	binary.BigEndian.PutUint16(out[2:], uint16(len(recs)))
	binary.BigEndian.PutUint16(out[4:], uint16(strOff))
	for i, r := range recs {
		var b []byte
		if r.plat == 1 {
			for _, c := range []byte(r.text) {
				b = append(b, c)
			}
		} else {
			for _, u := range utf16.Encode([]rune(r.text)) {
				b = binary.BigEndian.AppendUint16(b, u)
			}
		}
		p := 6 + i*12
		binary.BigEndian.PutUint16(out[p:], r.plat)
		binary.BigEndian.PutUint16(out[p+2:], r.enc)
		binary.BigEndian.PutUint16(out[p+4:], r.lang)
		binary.BigEndian.PutUint16(out[p+6:], r.id)
		binary.BigEndian.PutUint16(out[p+8:], uint16(len(b)))
		binary.BigEndian.PutUint16(out[p+10:], uint16(len(strings)))
		strings = append(strings, b...)
	}
	return append(out, strings...)
}

func TestNameFromTablePrefersTypographicFamily(t *testing.T) {
	got := nameFromTable(nameTable(
		nameRecord{3, 1, 0x0409, nameFam, "Helvetica Neue"},
		nameRecord{3, 1, 0x0409, nameType, "Helvetica Neue UI"},
	))
	if got != "Helvetica Neue UI" {
		t.Fatalf("got %q, want typographic family", got)
	}
}

func TestNameFromTableFallsBackToFamily(t *testing.T) {
	got := nameFromTable(nameTable(
		nameRecord{3, 1, 0x0804, nameFam, "湛蓝黑体"},
		nameRecord{1, 0, 0, nameFam, "Zhanlan Heiti"},
	))
	// No en-US record: the Windows CJK record still beats the Mac one.
	if got != "湛蓝黑体" {
		t.Fatalf("got %q, want the Windows record", got)
	}
}

func TestNameFromTablePrefersEnglishWindowsRecord(t *testing.T) {
	got := nameFromTable(nameTable(
		nameRecord{1, 0, 0, nameFam, "Mac Name"},
		nameRecord{3, 1, 0x0804, nameFam, "本地名字"},
		nameRecord{3, 1, 0x0409, nameFam, "English Name"},
	))
	if got != "English Name" {
		t.Fatalf("got %q, want the en-US Windows record", got)
	}
}
