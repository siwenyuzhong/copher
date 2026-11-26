//go:build windows

package ocr

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// windowsHelper drives the system Windows.Media.Ocr engine, which ships with
// Windows 10 and later and reads text out of pixels with no install and no
// network. It is a Windows Runtime component, so it is reached through
// PowerShell rather than by importing a Windows SDK at build time.
//
// Three things make the difference between "reads the screenshot" and "cannot
// recognise it at all", and the first two used to be missing:
//
//   - The engine is chosen by what the picture holds, not by the profile language.
//     TryCreateFromUserProfileLanguages returns the English engine on an English
//     Windows, and an English engine handed a Chinese screenshot returns nothing —
//     the "cannot recognise at all" report. Every installed language is tried
//     until one produces text.
//   - Small pictures are scaled up first. Windows OCR works on pixels, and 12 pt
//     text on a 1x grab arrives at the recogniser as a few grey columns.
//   - Lines keep their structure: the engine reports a line at a time, and the
//     line's words are joined the way the platform lays them out.
const windowsHelper = `Add-Type -AssemblyName System.Runtime.WindowsRuntime
$asTaskGeneric = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object { $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation` + "`" + `1' })[0]
Function Await($WinRtTask, $ResultType) {
  $asTask = $asTaskGeneric.MakeGenericMethod($ResultType)
  $netTask = $asTask.Invoke($null, @($WinRtTask))
  $netTask.Wait(-1) | Out-Null
  $netTask.Result
}
[Windows.Storage.StorageFile,Windows.Storage,ContentType=WindowsRuntime] | Out-Null
[Windows.Media.Ocr.OcrEngine,Windows.Foundation,ContentType=WindowsRuntime] | Out-Null
[Windows.Graphics.Imaging.BitmapDecoder,Windows.Foundation,ContentType=WindowsRuntime] | Out-Null
[Windows.Globalization.Language,Windows.Globalization,ContentType=WindowsRuntime] | Out-Null
Add-Type -AssemblyName System.Drawing

$path = $args[0]

# Scale up small pictures, in place of the source, before the decoder sees them.
# 1000 px is the same threshold the macOS reader uses.
try {
  $src = [System.Drawing.Image]::FromFile($path)
  if ($src.Width -lt 1000) {
    $scale = 3
    $big = New-Object System.Drawing.Bitmap ($src.Width * $scale), ($src.Height * $scale)
    $g = [System.Drawing.Graphics]::FromImage($big)
    $g.InterpolationMode = [System.Drawing.Drawing2D.InterpolationMode]::HighQualityBicubic
    $g.DrawImage($src, 0, 0, $big.Width, $big.Height)
    $g.Dispose()
    $scaled = [System.IO.Path]::Combine([System.IO.Path]::GetTempPath(), "copher-ocr-" + [System.Guid]::NewGuid().ToString("N") + ".png")
    $big.Save($scaled, [System.Drawing.Imaging.ImageFormat]::Png)
    $big.Dispose()
    $src.Dispose()
    $path = $scaled
  } else {
    $src.Dispose()
  }
} catch {
  # A picture we cannot rescale is still one we can try to read.
}

$file = Await ([Windows.Storage.StorageFile]::GetFileFromPathAsync($path)) ([Windows.Storage.StorageFile])
$stream = Await ($file.OpenAsync([Windows.Storage.FileAccessMode]::Read)) ([Windows.Storage.Streams.IRandomAccessStream])
$decoder = Await ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($stream)) ([Windows.Graphics.Imaging.BitmapDecoder])
$bitmap = Await ($decoder.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap])

# Try the languages a Chinese desktop actually holds, then whatever the profile
# offers. AvailableRecognizerLanguages is the only honest list; creating an engine
# for a language the OS has not installed returns $null rather than throwing.
$order = @('zh-Hans-CN', 'zh-Hans', 'en-US')
foreach ($tag in [Windows.Media.Ocr.OcrEngine]::AvailableRecognizerLanguages) {
  $order += $tag.LanguageTag
}
$tried = @{}
$best = $null
$bestText = ""
foreach ($tag in $order) {
  if ($tried.ContainsKey($tag)) { continue }
  $tried[$tag] = $true
  try {
    $engine = [Windows.Media.Ocr.OcrEngine]::TryCreateFromLanguage((New-Object Windows.Globalization.Language $tag))
  } catch {
    $engine = $null
  }
  if ($null -eq $engine) { continue }
  $result = Await ($engine.RecognizeAsync($bitmap)) ([Windows.Media.Ocr.OcrResult])
  $text = (($result.Lines | ForEach-Object { $_.Text }) -join "` + "`n" + `")
  if ($text.Length -gt $bestText.Length) { $bestText = $text }
  # A recogniser that found text in its own language is the right one; keep the
  # longest first answer and stop, so a Chinese screenshot is not re-read by an
  # English engine that will return half the characters.
  if ($bestText.Trim().Length -gt 0) { $best = $text; break }
}
if ($null -eq $best) {
  # Nothing recognised anything: hand back the longest attempt, even if empty,
  # because an empty reading from a working engine means "a photograph".
  $best = $bestText
}
Write-Output $best
`

// recognizeWindows reads the picture with the system Windows OCR engine. It is
// the Windows counterpart to macOS Vision: an OS-shipped reader that needs no
// third-party install.
func recognizeWindows(ctx context.Context, path string) (text, engine string, err error) {
	exe, lerr := exec.LookPath("powershell")
	if lerr != nil {
		exe, lerr = exec.LookPath("powershell.exe")
	}
	if lerr != nil {
		return "", "", fmt.Errorf("powershell is not available: %w", lerr)
	}
	out, rerr := exec.CommandContext(ctx, exe, "-NoProfile", "-NonInteractive",
		"-ExecutionPolicy", "Bypass", "-Command", windowsHelper, path).Output()
	if rerr != nil {
		return "", "", fmt.Errorf("windows OCR failed: %w", rerr)
	}
	return strings.TrimSpace(string(out)), "Windows OCR", nil
}
