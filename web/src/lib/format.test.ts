import { describe, expect, it } from "vitest";
import { fmtBytes, fmtCost, fmtTokens, compactionPct, extOf } from "./format";

describe("fmtTokens", () => {
  it("keeps small counts exact and abbreviates large ones", () => {
    expect(fmtTokens(0)).toBe("0");
    expect(fmtTokens(999)).toBe("999");
    expect(fmtTokens(12_000)).toBe("12k");
    expect(fmtTokens(1_500_000)).toBe("1.5M");
  });
});

describe("fmtCost", () => {
  it("keeps sub-cent costs legible", () => {
    expect(fmtCost(0)).toBe("$0");
    expect(fmtCost(0.0042)).toBe("$0.0042");
    expect(fmtCost(1.234)).toBe("$1.23");
    expect(fmtCost(120)).toBe("$120");
  });
});

describe("fmtBytes", () => {
  it("switches units at the usual boundaries", () => {
    expect(fmtBytes(12)).toBe("12 B");
    expect(fmtBytes(1536)).toBe("1.5 KB");
    expect(fmtBytes(2 * 1024 * 1024)).toBe("2.0 MB");
  });
});

describe("compactionPct", () => {
  it("is null before anything arrives and approaches the cap", () => {
    expect(compactionPct(undefined)).toBeNull();
    expect(compactionPct(0)).toBeNull();
    expect(compactionPct(900)).toBe(63);
    expect(compactionPct(100_000)).toBe(96);
  });
});

describe("extOf", () => {
  it("lowercases the suffix and refuses a bare dot", () => {
    expect(extOf("A/B/README.MD")).toBe("md");
    expect(extOf("archive.tar.gz")).toBe("gz");
    expect(extOf("noext")).toBe("");
    expect(extOf("trailing.")).toBe("");
  });
});
