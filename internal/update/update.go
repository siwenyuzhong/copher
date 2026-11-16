// Package update checks the release manifest and replaces the running binary.
//
// The manifest is a static latest.json on the release host:
//
//	{
//	  "version": "2026.11.12",
//	  "notes": "…",
//	  "pub_date": "2026-11-12T10:00:00Z",
//	  "platforms": {
//	    "darwin-arm64": {"url": "https://…/copher-darwin-arm64", "sha256": "…"}
//	  }
//	}
//
// Platform keys are GOOS-GOARCH. The downloaded artifact is the bare copher
// binary, not an installer: Apply verifies its checksum and renames it over the
// executable this process is running, so the next launch is the new version.
// Entries ending in -desktop are installer links for the download page; lookups
// use the exact GOOS-GOARCH key, so those extra keys are never selected.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DefaultManifestURL is where releases are published, kept under /update so the
// site's homepage and the release files never share a path. COPHER_UPDATE_URL
// points a build at a different host (a staging mirror, a local file server in
// tests).
const DefaultManifestURL = "https://www.copher.me/update/latest.json"

// ManifestURL resolves the configured manifest address.
func ManifestURL() string {
	if u := strings.TrimSpace(os.Getenv("COPHER_UPDATE_URL")); u != "" {
		return u
	}
	return DefaultManifestURL
}

type Platform struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Version   string              `json:"version"`
	Notes     string              `json:"notes"`
	PubDate   string              `json:"pub_date"`
	Platforms map[string]Platform `json:"platforms"`
}

// PlatformKey is the manifest key for the machine this runs on.
func PlatformKey() string { return runtime.GOOS + "-" + runtime.GOARCH }

// Check is the answer to "is there a newer version": the manifest, whether it
// is newer than current, and the artifact for this platform when one exists.
type Check struct {
	Current  string    `json:"current"`
	Latest   string    `json:"latest"`
	Notes    string    `json:"notes,omitempty"`
	PubDate  string    `json:"pubDate,omitempty"`
	Newer    bool      `json:"newer"`
	Platform *Platform `json:"platform,omitempty"`
	URL      string    `json:"manifestUrl"`
}

// CompareVersions orders two dot-separated numeric versions segment by segment.
// The project's dates (2026.11.10) are compared as numbers, so 2026.11.9 sorts
// before 2026.11.10 — a string compare would get that wrong.
func CompareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var av, bv int
		if i < len(as) {
			av, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(bs[i])
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}

var client = &http.Client{Timeout: 30 * time.Second}

// Fetch reads and validates the manifest. A manifest without a version is a
// broken release, not an empty one.
func Fetch(ctx context.Context, url string) (*Manifest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "copher-update")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("读取更新清单失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("更新清单返回 HTTP %d（%s）", resp.StatusCode, url)
	}
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("更新清单不是合法 JSON: %w", err)
	}
	if strings.TrimSpace(m.Version) == "" {
		return nil, fmt.Errorf("更新清单缺少 version 字段")
	}
	return &m, nil
}

// Check fetches the manifest and answers whether it is newer than current.
func CheckManifest(ctx context.Context, current, url string) (*Check, error) {
	m, err := Fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	c := &Check{
		Current: current,
		Latest:  m.Version,
		Notes:   m.Notes,
		PubDate: m.PubDate,
		Newer:   CompareVersions(current, m.Version) < 0,
		URL:     url,
	}
	if p, ok := m.Platforms[PlatformKey()]; ok && p.URL != "" {
		c.Platform = &p
	}
	return c, nil
}

// Apply downloads the platform artifact, verifies its checksum, and renames it
// over the running executable. The rename is the whole trick: a running binary
// cannot be written to, but it can be replaced by a new file at the same path,
// and every later launch picks the new one up. The old inode stays alive for
// this process until it exits.
//
// target is the executable to replace; empty means this process's own.
func Apply(ctx context.Context, c *Check, target string, progress func(string)) error {
	return ApplyProgress(ctx, c, target, progress, nil)
}

// Progress tells the caller how far the download has come: Total is the
// artifact's size in bytes when the server sent a Content-Length (0 otherwise)
// and Done the count streamed so far.
type Progress struct {
	Total int64
	Done  int64
}

// ApplyProgress is Apply with a byte-counting listener: onProgress fires once
// per downloaded chunk while the file streams in, so a UI can draw a real bar
// rather than a spinner. progress keeps the coarse string milestones.
func ApplyProgress(ctx context.Context, c *Check, target string, progress func(string), onProgress func(Progress)) error {
	if c.Platform == nil || c.Platform.URL == "" {
		return fmt.Errorf("清单里没有 %s 平台的下载地址", PlatformKey())
	}
	if target == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("找不到当前可执行文件: %w", err)
		}
		target, err = filepath.EvalSymlinks(exe)
		if err != nil {
			return fmt.Errorf("解析可执行文件路径失败: %w", err)
		}
		// Tests point this at a scratch copy: the endpoint handler cannot pass
		// a target through the API, so the env var is the one seam a test has.
		if t := os.Getenv("COPHER_TEST_TARGET"); t != "" {
			target = t
		}
	}
	if progress != nil {
		progress("正在下载 " + c.Latest + " …")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Platform.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "copher-update")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载返回 HTTP %d（%s）", resp.StatusCode, c.Platform.URL)
	}

	total := resp.ContentLength

	// The temp file sits beside the target so the final rename is atomic — a
	// cross-device move would be a copy, and a half-copied executable is a
	// broken install.
	tmp, err := os.CreateTemp(filepath.Dir(target), ".copher-update-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败（目标目录不可写？）: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	report := func(n int64) {
		if onProgress != nil {
			onProgress(Progress{Total: total, Done: n})
		}
	}
	h := sha256.New()
	var written int64
	// The stream is copied through a counting buffer rather than io.Copy: the
	// reader drives the same hash the checksum verifies, so the bar moves with
	// exactly the bytes that end up in the verified file.
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				tmp.Close()
				return fmt.Errorf("写入临时文件失败: %w", werr)
			}
			h.Write(buf[:n])
			written += int64(n)
			report(written)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			tmp.Close()
			return fmt.Errorf("下载中断: %w", rerr)
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if want := strings.TrimSpace(c.Platform.SHA256); want != "" {
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, want) {
			return fmt.Errorf("校验失败：sha256 不匹配（得到 %s，清单要求 %s）", got, want)
		}
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	if progress != nil {
		progress("下载完成，正在替换…")
	}
	// Windows refuses to rename over a running executable; moving the old one
	// aside first is the same dance there and harmless everywhere else.
	if runtime.GOOS == "windows" {
		old := target + ".old"
		_ = os.Remove(old)
		if err := os.Rename(target, old); err != nil {
			return fmt.Errorf("移开旧版本失败: %w", err)
		}
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("替换可执行文件失败: %w", err)
	}
	return nil
}
