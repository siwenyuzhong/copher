import { describe, expect, it } from "vitest";
import { kindOf, usesRawBytes } from "./filekind";

describe("kindOf", () => {
  it("classifies by extension", () => {
    expect(kindOf("a.md")).toBe("markdown");
    expect(kindOf("a.HTML")).toBe("html");
    expect(kindOf("a.png")).toBe("image");
    expect(kindOf("a.pdf")).toBe("pdf");
    expect(kindOf("a.docx")).toBe("docx");
    expect(kindOf("a.xlsx")).toBe("sheet");
    expect(kindOf("a.pptx")).toBe("ppt");
    expect(kindOf("a.txt")).toBe("text");
    expect(kindOf("a.bin")).toBe("other");
  });

  it("uses the mime only when there is no extension", () => {
    expect(kindOf("sha256blob", "image/png")).toBe("image");
    expect(kindOf("sha256blob", "application/pdf")).toBe("pdf");
    expect(kindOf("a.bin", "image/png")).toBe("other");
  });

  it("marks the kinds that need raw bytes", () => {
    expect(usesRawBytes("image")).toBe(true);
    expect(usesRawBytes("pdf")).toBe(true);
    expect(usesRawBytes("markdown")).toBe(false);
  });
});
