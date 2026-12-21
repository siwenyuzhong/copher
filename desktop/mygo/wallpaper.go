package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
)

// ChooseWallpaper opens the native image picker and returns the chosen picture
// as a data URL — the exact shape the Tauri shell's choose_wallpaper command
// hands the page (desktop/src-tauri/src/lib.rs). The page is a
// http://127.0.0.1 origin and cannot read local files, so the bytes travel
// inline and live in the page's localStorage after that.
//
// Cancelling is not an error: an empty string tells the caller to settle
// quietly, the same way the Tauri command's "cancelled" error is swallowed by
// chooseWallpaper() in web/src/lib/desktop.ts.
func (Shell) ChooseWallpaper() (string, error) {
	picked, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       "选择壁纸",
		ButtonLabel: "选择",
		Filters: []mygo.FileFilter{
			{Name: "Images", Extensions: []string{"png", "jpg", "jpeg", "webp", "gif", "bmp"}},
		},
	})
	if err != nil {
		return "", err
	}
	if len(picked) == 0 {
		return "", nil
	}
	return wallpaperDataURL(picked[0])
}

// wallpaperDataURL reads an image file and encodes it as a data: URL. The MIME
// type follows the extension because os.ReadFile knows no such thing and the
// webview will not sniff a data URL for us.
func wallpaperDataURL(path string) (string, error) {
	bytes, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	mime := "image/png"
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	case ".webp":
		mime = "image/webp"
	case ".gif":
		mime = "image/gif"
	case ".bmp":
		mime = "image/bmp"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(bytes), nil
}
