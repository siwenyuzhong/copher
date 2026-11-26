// Package fonts lists the font families installed on this machine so the
// settings panel can offer them by name. The desktop shell runs in WKWebView,
// which has no Local Font Access API, so the sidecar reads the font files
// itself and hands the names to the UI.
//
// Only the sfnt header, table directory and name table are read — never the
// glyph tables. That matters on macOS: the downloadable font assets there are
// hundreds of megabytes in total, and parsing whole files would make the first
// request wait on gigabytes of I/O.
package fonts

import (
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
)

const (
	tagTTF   = 0x00010000
	tagOTTO  = 0x4F54544F // 'OTTO'
	tagTrue  = 0x74727565 // 'true'
	tagTyp1  = 0x74797031 // 'typ1'
	tagTTCF  = 0x74746366 // 'ttcf'
	tagName  = 0x6E616D65 // 'name'
	nameFam  = 1
	nameType = 16 // typographic family
)

var (
	once     sync.Once
	families []string
)

// Families returns the installed family names, sorted and de-duplicated
// case-insensitively. The disk walk runs once per process; a font installed
// later shows up after the next restart, which is how the rest of the app
// treats installed tooling too.
func Families() []string {
	once.Do(func() { families = scan() })
	return families
}

func scan() []string {
	seen := make(map[string]string) // lower-cased -> original spelling
	for _, dir := range fontDirs() {
		_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(path)) {
			case ".ttf", ".otf", ".ttc", ".otc":
			default:
				return nil
			}
			if err := readFileFamilies(path, seen); err != nil {
				return nil
			}
			return nil
		})
	}
	out := make([]string, 0, len(seen))
	for _, name := range seen {
		out = append(out, name)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out
}

func readFileFamilies(path string, seen map[string]string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()

	var hdr [12]byte
	if n, _ := f.ReadAt(hdr[:], 0); n < len(hdr) {
		return io.ErrUnexpectedEOF
	}
	offsets := []int64{0}
	if binary.BigEndian.Uint32(hdr[0:]) == tagTTCF {
		n := int(binary.BigEndian.Uint32(hdr[8:]))
		if n <= 0 || n > 512 {
			return errors.New("bad collection")
		}
		raw := make([]byte, n*4)
		if got, _ := f.ReadAt(raw, 12); got < len(raw) {
			return io.ErrUnexpectedEOF
		}
		offsets = offsets[:0]
		for i := 0; i < n; i++ {
			offsets = append(offsets, int64(binary.BigEndian.Uint32(raw[i*4:])))
		}
	}
	for _, off := range offsets {
		name := faceFamily(f, off, size)
		// Leading-dot families are Apple's private faces (PUA fallbacks, UI
		// internals): they render but are not meant to be chosen.
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; !ok {
			seen[key] = name
		}
	}
	return nil
}

// faceFamily returns the best family name of one face: the typographic family
// when present (it keeps weights together), otherwise the legacy family field.
func faceFamily(r io.ReaderAt, off, size int64) string {
	if off < 0 || off+12 > size {
		return ""
	}
	var hdr [12]byte
	if n, _ := r.ReadAt(hdr[:], off); n < len(hdr) {
		return ""
	}
	switch binary.BigEndian.Uint32(hdr[0:]) {
	case tagTTF, tagOTTO, tagTrue, tagTyp1:
	default:
		return ""
	}
	numTables := int(binary.BigEndian.Uint16(hdr[4:]))
	if numTables <= 0 || numTables > 1024 {
		return ""
	}
	dir := make([]byte, numTables*16)
	if n, _ := r.ReadAt(dir, off+12); n < len(dir) {
		return ""
	}
	var nameOff, nameLen int64
	for i := 0; i < numTables; i++ {
		e := dir[i*16:]
		if binary.BigEndian.Uint32(e[0:]) == tagName {
			nameOff = int64(binary.BigEndian.Uint32(e[8:]))
			nameLen = int64(binary.BigEndian.Uint32(e[12:]))
			break
		}
	}
	// The name table is a few KB; anything past a couple of MB is either a
	// broken file or not what the directory claimed.
	if nameOff <= 0 || nameLen <= 6 || nameLen > 1<<21 || nameOff+nameLen > size {
		return ""
	}
	tbl := make([]byte, nameLen)
	if n, _ := r.ReadAt(tbl, nameOff); n < len(tbl) {
		return ""
	}
	return nameFromTable(tbl)
}

func nameFromTable(t []byte) string {
	count := int(binary.BigEndian.Uint16(t[2:]))
	strOff := int(binary.BigEndian.Uint16(t[4:]))
	if count <= 0 || count > 4096 {
		return ""
	}
	var typo, fam string
	typoRank, famRank := -1, -1
	for i := 0; i < count; i++ {
		p := 6 + i*12
		if p+12 > len(t) {
			break
		}
		plat := binary.BigEndian.Uint16(t[p:])
		enc := binary.BigEndian.Uint16(t[p+2:])
		lang := binary.BigEndian.Uint16(t[p+4:])
		id := binary.BigEndian.Uint16(t[p+6:])
		ln := int(binary.BigEndian.Uint16(t[p+8:]))
		strStart := strOff + int(binary.BigEndian.Uint16(t[p+10:]))
		if id != nameType && id != nameFam || ln <= 0 || strStart < 0 || strStart+ln > len(t) {
			continue
		}
		rank := recordRank(plat, enc, lang)
		if rank < 0 {
			continue
		}
		s := strings.TrimSpace(strings.Trim(decodeName(t[strStart:strStart+ln], plat), "\x00"))
		if s == "" {
			continue
		}
		if id == nameType && rank > typoRank {
			typo, typoRank = s, rank
		} else if id == nameFam && rank > famRank {
			fam, famRank = s, rank
		}
	}
	if typo != "" {
		return typo
	}
	return fam
}

// recordRank prefers Windows Unicode records in US English, then any other
// Windows record, then Unicode-platform records, then the legacy Mac table.
func recordRank(plat, enc, lang uint16) int {
	switch plat {
	case 3:
		rank := 50
		if enc == 1 || enc == 10 {
			rank = 90
		}
		if lang == 0x0409 && rank > 50 {
			rank += 20
		}
		return rank
	case 0:
		return 80
	case 1:
		return 30
	}
	return -1
}

func decodeName(b []byte, plat uint16) string {
	if plat == 1 {
		// Old Mac tables are MacRoman; ASCII covers every family name in
		// practice and high bytes decode to something printable.
		out := make([]rune, 0, len(b))
		for _, c := range b {
			out = append(out, rune(c))
		}
		return string(out)
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = binary.BigEndian.Uint16(b[i*2:])
	}
	return string(utf16.Decode(units))
}

func fontDirs() []string {
	home, _ := os.UserHomeDir()
	var dirs []string
	switch runtime.GOOS {
	case "darwin":
		// Supplemental fonts live under /System/Library/Fonts, so the parent
		// walk already covers them. PingFang and friends ship as downloadable
		// assets in AssetsV2; without these two globs the list would be missing
		// the default Chinese UI family.
		dirs = append(dirs, "/System/Library/Fonts", "/Library/Fonts")
		if assets, _ := filepath.Glob("/System/Library/AssetsV2/com_apple_MobileAsset_Font*"); len(assets) > 0 {
			dirs = append(dirs, assets...)
		}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, "Library", "Fonts"))
		}
	case "windows":
		win := os.Getenv("WINDIR")
		if win == "" {
			win = `C:\Windows`
		}
		dirs = append(dirs, filepath.Join(win, "Fonts"))
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			dirs = append(dirs, filepath.Join(local, "Microsoft", "Windows", "Fonts"))
		}
	default:
		dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts")
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".local", "share", "fonts"), filepath.Join(home, ".fonts"))
		}
	}
	return dirs
}
