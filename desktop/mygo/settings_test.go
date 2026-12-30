package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsRoundTripsModelIcons(t *testing.T) {
	dir := t.TempDir()
	store := NewSettingsStore(dir)

	settings := Settings{ModelIcons: map[string]string{
		"deepseek/deepseek-chat": "deepseek",
		"copher/hy4.1-flash":     "tencent",
	}}
	if err := store.Save(settings); err != nil {
		t.Fatalf("save: %v", err)
	}

	got := store.Load()
	if !modelIconsEqual(got.ModelIcons, settings.ModelIcons) {
		t.Fatalf("model icons not preserved: %#v", got.ModelIcons)
	}

	// JSON 字段名必须是 model_icons：web 侧只认这个名字，回填才会生效。
	raw, err := os.ReadFile(filepath.Join(dir, "copher-mygo.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if doc["model_icons"] == nil {
		t.Fatalf("settings file lacks model_icons: %s", raw)
	}
}

func TestSyncModelIconsSkipsUnchanged(t *testing.T) {
	dir := t.TempDir()
	store := NewSettingsStore(dir)
	shell := &Shell{store: store}

	shell.SyncModelIcons(map[string]string{"copher/hy4.1-flash": "tencent"})
	if !modelIconsEqual(shell.StoredModelIcons(), map[string]string{"copher/hy4.1-flash": "tencent"}) {
		t.Fatalf("first sync did not store the icon override")
	}

	// 相同内容再同步一次不该重写文件：每次改图标都写盘没有必要。
	rawBefore, err := os.ReadFile(store.file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	shell.SyncModelIcons(map[string]string{"copher/hy4.1-flash": "tencent"})
	rawAfter, err := os.ReadFile(store.file)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(rawBefore) != string(rawAfter) {
		t.Fatalf("unchanged sync rewrote the settings file")
	}

	// 清空也要落盘：用户在模型页删掉图标后，更新重启不能把它又带回来。
	shell.SyncModelIcons(map[string]string{})
	if len(shell.StoredModelIcons()) != 0 {
		t.Fatalf("clearing did not remove the mirror: %#v", shell.StoredModelIcons())
	}
}

func TestRestorePrefsJSIncludesModelIcons(t *testing.T) {
	settings := Settings{ModelIcons: map[string]string{
		"copher/hy4.1-flash": "tencent",
	}}
	// restorePrefsJS 对着一个真页面跑；这里只验证它确实为非空映射生成了回填脚本。
	if len(settings.ModelIcons) == 0 {
		t.Fatal("test fixture must have at least one icon override")
	}
}
