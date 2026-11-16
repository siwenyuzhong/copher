// Package id generates short, roughly time-ordered identifiers.
package id

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

// New returns an identifier like "ses_m3k9x0a1b2c3d4e5".
func New(prefix string) string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])

	// Base36 timestamp keeps ids sortable while staying compact.
	n := time.Now().UnixMilli()
	var b strings.Builder
	for n > 0 {
		b.WriteByte(alphabet[n%36])
		n /= 36
	}
	ts := reverse(b.String())
	return prefix + "_" + ts + hex.EncodeToString(raw[:])
}

// Short returns an identifier without the timestamp, for request ids.
func Short(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return prefix + "_" + hex.EncodeToString(raw[:])
}

// ParseCursor decodes a "<unixnano>|<id>" pagination cursor.
func ParseCursor(s string) (int64, string, bool) {
	i := strings.IndexByte(s, '|')
	if i <= 0 {
		return 0, "", false
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0, "", false
	}
	return n, s[i+1:], true
}

// Cursor encodes a pagination cursor.
func Cursor(nano int64, id string) string {
	return strconv.FormatInt(nano, 10) + "|" + id
}

func reverse(s string) string {
	b := []byte(s)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}
