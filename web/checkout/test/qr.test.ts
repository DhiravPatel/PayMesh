import { describe, it, expect } from "vitest";
// Independent reference implementation (node-qrcode) and decoder (jsQR), test-only.
import QRCode from "qrcode";
import jsQR from "jsqr";
import {
  encodeQr,
  formatBits,
  versionBits,
  byteCapacity,
  alignmentPatternPositions,
  qrToSvg,
  type QrCode,
} from "../src/qr";

const UPI =
  "upi://pay?pa=merchant@okbank&pn=PayMesh%20Demo%20Store&am=2500.00&cu=INR&tr=pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4&tn=Order%20order_12345";

function referenceMatrix(text: string, version: number, mask: number): Uint8Array {
  const ref = QRCode.create([{ data: text, mode: "byte" }], {
    errorCorrectionLevel: "M",
    version,
    maskPattern: mask,
  } as QRCode.QRCodeOptions);
  const size = ref.modules.size;
  const out = new Uint8Array(size * size);
  for (let i = 0; i < size * size; i++) out[i] = ref.modules.data[i] ? 1 : 0;
  return out;
}

function decode(qr: QrCode): string | null {
  const scale = 4;
  const quiet = 4;
  const dim = (qr.size + quiet * 2) * scale;
  const rgba = new Uint8ClampedArray(dim * dim * 4).fill(255);
  for (let y = 0; y < qr.size; y++) {
    for (let x = 0; x < qr.size; x++) {
      if (!qr.modules[y * qr.size + x]) continue;
      for (let dy = 0; dy < scale; dy++) {
        for (let dx = 0; dx < scale; dx++) {
          const px = ((y + quiet) * scale + dy) * dim + (x + quiet) * scale + dx;
          rgba[px * 4] = rgba[px * 4 + 1] = rgba[px * 4 + 2] = 0;
        }
      }
    }
  }
  const res = jsQR(rgba, dim, dim, { inversionAttempts: "dontInvert" });
  return res ? res.data : null;
}

function payloadOfLength(n: number): string {
  const base = UPI + "&x=";
  let s = base;
  while (s.length < n) s += String.fromCharCode(97 + (s.length % 26));
  return s.slice(0, n);
}

describe("QR encoder: structure", () => {
  it("level M byte capacities for versions 1-10 match ISO 18004 table 7", () => {
    expect([1, 2, 3, 4, 5, 6, 7, 8, 9, 10].map(byteCapacity)).toEqual([
      14, 26, 42, 62, 84, 106, 122, 152, 180, 213,
    ]);
  });

  it("format information words for level M match ISO 18004 annex C", () => {
    // Level M (00), masks 0..7, after XOR with 101010000010010.
    expect([0, 1, 2, 3, 4, 5, 6, 7].map(formatBits)).toEqual([
      0x5412, 0x5125, 0x5e7c, 0x5b4b, 0x45f9, 0x40ce, 0x4f97, 0x4aa0,
    ]);
  });

  it("version information words match ISO 18004 annex D", () => {
    expect(versionBits(7)).toBe(0x07c94);
    expect(versionBits(8)).toBe(0x085bc);
    expect(versionBits(10)).toBe(0x0a4d3);
  });

  it("alignment pattern centres match ISO 18004 annex E", () => {
    expect(alignmentPatternPositions(1)).toEqual([]);
    expect(alignmentPatternPositions(2)).toEqual([6, 18]);
    expect(alignmentPatternPositions(7)).toEqual([6, 22, 38]);
    expect(alignmentPatternPositions(10)).toEqual([6, 28, 50]);
    expect(alignmentPatternPositions(32)).toEqual([6, 34, 60, 86, 112, 138]);
  });

  it("draws finder patterns, timing patterns and the dark module", () => {
    const qr = encodeQr(UPI);
    const at = (x: number, y: number) => qr.modules[y * qr.size + x];
    const finder = [
      [1, 1, 1, 1, 1, 1, 1],
      [1, 0, 0, 0, 0, 0, 1],
      [1, 0, 1, 1, 1, 0, 1],
      [1, 0, 1, 1, 1, 0, 1],
      [1, 0, 1, 1, 1, 0, 1],
      [1, 0, 0, 0, 0, 0, 1],
      [1, 1, 1, 1, 1, 1, 1],
    ];
    for (const [ox, oy] of [
      [0, 0],
      [qr.size - 7, 0],
      [0, qr.size - 7],
    ]) {
      for (let y = 0; y < 7; y++) for (let x = 0; x < 7; x++) expect(at(ox + x, oy + y)).toBe(finder[y][x]);
    }
    for (let i = 8; i < qr.size - 8; i++) {
      expect(at(i, 6)).toBe(i % 2 === 0 ? 1 : 0);
      expect(at(6, i)).toBe(i % 2 === 0 ? 1 : 0);
    }
    expect(at(8, qr.size - 8)).toBe(1);
  });

  it("writes both copies of the format information consistently", () => {
    const qr = encodeQr(UPI);
    const at = (x: number, y: number) => qr.modules[y * qr.size + x];
    let copy1 = 0;
    let copy2 = 0;
    const c1: Array<[number, number]> = [
      [8, 0], [8, 1], [8, 2], [8, 3], [8, 4], [8, 5], [8, 7], [8, 8],
      [7, 8], [5, 8], [4, 8], [3, 8], [2, 8], [1, 8], [0, 8],
    ];
    c1.forEach(([x, y], i) => (copy1 |= at(x, y) << i));
    for (let i = 0; i < 8; i++) copy2 |= at(qr.size - 1 - i, 8) << i;
    for (let i = 8; i < 15; i++) copy2 |= at(8, qr.size - 15 + i) << i;
    expect(copy1).toBe(formatBits(qr.mask));
    expect(copy2).toBe(formatBits(qr.mask));
  });

  it("selects the smallest version that fits and rejects oversize payloads", () => {
    expect(encodeQr("a".repeat(14)).version).toBe(1);
    expect(encodeQr("a".repeat(15)).version).toBe(2);
    expect(encodeQr("a".repeat(213)).version).toBe(10);
    expect(() => encodeQr("a".repeat(214), { maxVersion: 10 })).toThrow(RangeError);
  });
});

describe("QR encoder: module matrix matches reference implementation", () => {
  const cases: Array<[number, number]> = [
    [1, 10], [2, 20], [3, 40], [4, 60], [5, 80], [6, 100], [7, 120],
    [8, 150], [9, 175], [10, 210], [12, 250], [15, 400], [20, 650], [27, 1000], [40, 2300],
  ];
  for (const [version, len] of cases) {
    it(`version ${version} (${len} bytes), all 8 masks`, () => {
      const text = payloadOfLength(len);
      for (let mask = 0; mask < 8; mask++) {
        const mine = encodeQr(text, { mask, minVersion: version });
        expect(mine.version).toBe(version);
        expect(Array.from(mine.modules)).toEqual(Array.from(referenceMatrix(text, version, mask)));
      }
    });
  }

  it("encodes non-ASCII text as UTF-8 bytes", () => {
    const text = "upi://pay?pa=shop@upi&pn=दुकान&am=10.00&cu=INR";
    const mine = encodeQr(text, { mask: 3 });
    expect(Array.from(mine.modules)).toEqual(Array.from(referenceMatrix(text, mine.version, 3)));
  });
});

describe("QR encoder: round trip through an independent decoder", () => {
  for (const len of [14, 26, 42, 62, 84, 106, 122, 152, 180, 213]) {
    it(`decodes an automatically masked ${len}-byte payload`, () => {
      const text = payloadOfLength(len);
      const qr = encodeQr(text);
      expect(decode(qr)).toBe(text);
    });
  }

  it("decodes a realistic UPI payload", () => {
    expect(decode(encodeQr(UPI))).toBe(UPI);
  });
});

describe("qrToSvg", () => {
  it("renders an accessible SVG with a single path and quiet zone", () => {
    const qr = encodeQr("upi://pay?pa=a@b");
    const svg = qrToSvg(qr, document, "UPI QR code");
    expect(svg.getAttribute("role")).toBe("img");
    expect(svg.getAttribute("aria-label")).toBe("UPI QR code");
    expect(svg.getAttribute("viewBox")).toBe(`0 0 ${qr.size + 8} ${qr.size + 8}`);
    expect(svg.querySelectorAll("path")).toHaveLength(1);
    expect(svg.querySelector("path")!.getAttribute("d")).toMatch(/^M4 4h7v1h-7z/);
  });
});
