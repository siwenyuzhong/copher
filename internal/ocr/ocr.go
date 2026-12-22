// Package ocr reads the text out of a picture on this machine, without a model
// and without a network: the last resort when neither the session's model nor
// any configured one can see, and the picture still has words to give up.
package ocr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// visionHelper is the macOS reader: the system Vision framework, which recognises
// Chinese and English text out of pixels. It is compiled once and cached, because
// paying swiftc on every picture would make the free tier slower than the model.
// The helper prints one record per recognised text block:
//
//	minX minY maxX maxY<TAB>confidence<TAB>text
//
// with coordinates in image pixels and origin at the top-left. Grouping the words
// back into lines is left to layout(), because Vision has already done the hard
// part — it reports each block's box, and only the box says whether "at line 102"
// continues the line above it or starts a new one. Vision also splits a row into
// several observations of its own accord, so joining them by coordinates is the
// only way to get a line of code back as one line of text.
const visionHelper = `import Foundation
import Vision
import AppKit

let args = CommandLine.arguments
guard args.count > 1 else { exit(2) }
let url = URL(fileURLWithPath: args[1])
guard let img = NSImage(contentsOf: url),
      let loaded = img.cgImage(forProposedRect: nil, context: nil, hints: nil) else {
    FileHandle.standardError.write(Data("cannot load image\n".utf8)); exit(3)
}

// Small pictures defeat recognition: at 12 pt on a 1x screenshot the strokes are
// about a pixel wide, and Vision reads them as noise. Upscaling costs a resize and
// buys the difference between "colum" and "column". The cap keeps a full-screen
// 5K grab from turning into a 200 MB bitmap.
let scale: CGFloat = loaded.width < 1000 ? 3.0 : 1.0
let cg: CGImage
if scale > 1, let ctx = CGContext(data: nil, width: Int(CGFloat(loaded.width) * scale),
                                 height: Int(CGFloat(loaded.height) * scale),
                                 bitsPerComponent: 8, bytesPerRow: 0,
                                 space: CGColorSpace(name: CGColorSpace.sRGB)!,
                                 bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) {
    ctx.interpolationQuality = .high
    ctx.draw(loaded, in: CGRect(x: 0, y: 0, width: CGFloat(loaded.width) * scale, height: CGFloat(loaded.height) * scale))
    cg = ctx.makeImage() ?? loaded
} else {
    cg = loaded
}

// Vision gives one best string per block, so a single language list has to fit
// both scripts at once — and no list does. English first reads "Model ID"
// correctly but turns a Chinese block into "AENE"; Chinese first keeps the
// Chinese and reads "Model ID" as "Mode1 ID". So the picture is read twice, once
// per ordering, and each block keeps whichever reading scored high enough in its
// own language: the Go side pairs the two passes by box. That is one extra pass
// over pixels already in memory, which is cheaper than the third of a screenshot
// that either single pass gets wrong.
func recognize(_ cg: CGImage, _ langs: [String]) -> [(CGRect, Float, String)] {
    let req = VNRecognizeTextRequest()
    req.recognitionLevel = .accurate
    req.recognitionLanguages = langs
    req.usesLanguageCorrection = true
    req.usesCPUOnly = false
    let handler = VNImageRequestHandler(cgImage: cg, options: [:])
    do { try handler.perform([req]) } catch { return [] }
    return (req.results ?? []).compactMap { obs in
        guard let cand = obs.topCandidates(1).first else { return nil }
        return (obs.boundingBox, cand.confidence, cand.string)
    }
}

let h = CGFloat(cg.height), w = CGFloat(cg.width)
func emit(_ tag: String, _ obs: [(CGRect, Float, String)]) {
    for (b, conf, text) in obs {
        // Vision's origin is bottom-left and normalised; print top-left pixels.
        let minX = b.minX * w, maxX = b.maxX * w
        let minY = (1.0 - b.maxY) * h, maxY = (1.0 - b.minY) * h
        print(String(format: "%@ %.1f %.1f %.1f %.1f\t%.3f\t%@", tag, minX, minY, maxX, maxY, conf, text))
    }
}
emit("E", recognize(cg, ["en-US", "zh-Hans"]))
emit("Z", recognize(cg, ["zh-Hans", "en-US"]))
`

// Recognize returns the text a local engine read out of the picture, and which
// engine read it. An empty string with no error means the engine ran and found
// no text — a photograph of a sunset has words nowhere in it.
func Recognize(ctx context.Context, path string) (text, engine string, err error) {
	if runtime.GOOS == "darwin" {
		if helper, herr := visionBinary(); herr == nil {
			out, rerr := exec.CommandContext(ctx, helper, path).Output()
			if rerr == nil {
				// An empty answer is not a reading. Vision exits zero when it
				// cannot recognize anything, and returning that as success hid
				// the tesseract fallback behind a silent "" — a test fixture the
				// system framework missed then looked like a broken OCR engine
				// rather than a picture this pass could not read.
				if text := readVision(string(out)); strings.TrimSpace(text) != "" {
					return text, "macOS Vision", nil
				}
			}
		}
	}
	if text, engine, err := recognizeWindows(ctx, path); err == nil {
		return text, engine, nil
	}
	if _, lerr := exec.LookPath("tesseract"); lerr == nil {
		for _, lang := range []string{"eng+chi_sim", "eng", "chi_sim"} {
			out, rerr := exec.CommandContext(ctx, "tesseract", path, "stdout", "-l", lang).Output()
			if rerr == nil {
				if text := strings.TrimSpace(string(out)); text != "" {
					return text, "tesseract", nil
				}
			}
		}
	}
	return "", "", fmt.Errorf("no local OCR engine is available (macOS Vision needs swiftc, Windows uses the system Windows.Media.Ocr engine via PowerShell, elsewhere tesseract must be on PATH)")
}

// visionBinary compiles the helper once per source version into the user cache
// directory and returns its path. The build happens beside its destination so
// the rename that publishes it cannot cross devices, and two races compile the
// same bytes twice rather than leaving a half-written reader behind.
func visionBinary() (string, error) {
	if _, err := exec.LookPath("swiftc"); err != nil {
		return "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "copher")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(visionHelper))
	dest := filepath.Join(dir, "ocr-vision-"+hex.EncodeToString(sum[:6]))
	if _, err := os.Stat(dest); err == nil {
		return dest, nil
	}
	src, err := os.CreateTemp(dir, ".ocr-src-*.swift")
	if err != nil {
		return "", err
	}
	defer os.Remove(src.Name())
	if _, err := src.WriteString(visionHelper); err != nil {
		src.Close()
		return "", err
	}
	src.Close()
	bin, err := os.CreateTemp(dir, ".ocr-bin-*")
	if err != nil {
		return "", err
	}
	bin.Close()
	defer os.Remove(bin.Name())
	if out, err := exec.Command("swiftc", "-O", src.Name(), "-o", bin.Name()).CombinedOutput(); err != nil {
		return "", fmt.Errorf("swiftc could not build the OCR helper: %v: %s", err, out)
	}
	if err := os.Chmod(bin.Name(), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(bin.Name(), dest); err != nil {
		return "", err
	}
	return dest, nil
}
