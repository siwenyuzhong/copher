import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const desktopRoot = dirname(dirname(fileURLToPath(import.meta.url)));
const androidRoot = join(desktopRoot, "src-tauri", "gen", "android");
if (!existsSync(join(androidRoot, "build.gradle.kts"))) {
  console.error("Android project not found. Run `npx tauri android init` first.");
  process.exit(1);
}

const config = JSON.parse(readFileSync(join(desktopRoot, "src-tauri", "tauri.android.conf.json"), "utf8"));
const identifier = config.identifier;
const packageDir = join(androidRoot, "app", "src", "main", "java", ...identifier.split("."));
const valuesDir = join(androidRoot, "app", "src", "main", "res", "values");
const nightValuesDir = join(androidRoot, "app", "src", "main", "res", "values-night");

const mainActivity = `package ${identifier}

import android.graphics.Color
import android.os.Build
import android.os.Bundle
import android.view.WindowManager
import android.webkit.JavascriptInterface
import android.webkit.WebView
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsControllerCompat

class MainActivity : TauriActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        WindowCompat.setDecorFitsSystemWindows(window, true)
        applySystemBars("dark")
    }

    override fun onWebViewCreate(webView: WebView) {
        webView.addJavascriptInterface(SystemBarsBridge(), "CopherSystemBars")
    }

    inner class SystemBarsBridge {
        @JavascriptInterface
        fun setTheme(theme: String) {
            runOnUiThread { applySystemBars(theme) }
        }
    }

    private fun applySystemBars(theme: String) {
        val light = theme == "light" || theme == "beige" || theme == "pink"
        val color = Color.parseColor(
            when (theme) {
                "light" -> "#FFFFFF"
                "beige" -> "#F1EEE4"
                "pink" -> "#FFF7FB"
                "monokai" -> "#272822"
                else -> "#12151A"
            }
        )
        window.addFlags(WindowManager.LayoutParams.FLAG_DRAWS_SYSTEM_BAR_BACKGROUNDS)
        window.statusBarColor = color
        // Android 7 的导航栏只支持浅色图标，浅色主题必须保留深色底。
        val navigationColor = if (light && Build.VERSION.SDK_INT < Build.VERSION_CODES.O) Color.parseColor("#12151A") else color
        window.navigationBarColor = navigationColor
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            window.isStatusBarContrastEnforced = false
            window.isNavigationBarContrastEnforced = false
        }
        WindowCompat.setDecorFitsSystemWindows(window, true)
        WindowInsetsControllerCompat(window, window.decorView).apply {
            isAppearanceLightStatusBars = light
            isAppearanceLightNavigationBars = light
        }
    }
}
`;

const themes = `<?xml version="1.0" encoding="utf-8"?>
<resources>
    <style name="Theme.${identifier.split(".").slice(-2).join("_")}" parent="Theme.Material3.DayNight.NoActionBar">
        <item name="android:windowBackground">#0B0D11</item>
        <item name="android:colorBackground">#0B0D11</item>
        <item name="android:statusBarColor">#0B0D11</item>
        <item name="android:navigationBarColor">#0B0D11</item>
        <item name="android:windowLightStatusBar">false</item>
        <item name="android:windowLightNavigationBar">false</item>
        <item name="enableEdgeToEdge">false</item>
    </style>
</resources>
`;

function writeIfChanged(path, content) {
  mkdirSync(dirname(path), { recursive: true });
  if (existsSync(path) && readFileSync(path, "utf8") === content) return;
  writeFileSync(path, content);
  console.log(`Updated ${path}`);
}

writeIfChanged(join(packageDir, "MainActivity.kt"), mainActivity);
writeIfChanged(join(valuesDir, "themes.xml"), themes);
writeIfChanged(join(nightValuesDir, "themes.xml"), themes);
