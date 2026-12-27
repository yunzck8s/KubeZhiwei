import { crc32 } from 'node:zlib';

export type SupportedVisionMime = 'image/png' | 'image/jpeg' | 'image/gif' | 'image/webp';

/** Detect vision-supported raster image MIME strictly from file magic bytes (never extension). */
export function detectImageMimeFromMagic(buf: Buffer): SupportedVisionMime | null {
  if (buf.length >= 8 &&
      buf[0] === 0x89 && buf[1] === 0x50 && buf[2] === 0x4e && buf[3] === 0x47 &&
      buf[4] === 0x0d && buf[5] === 0x0a && buf[6] === 0x1a && buf[7] === 0x0a) {
    return 'image/png';
  }
  if (buf.length >= 3 && buf[0] === 0xff && buf[1] === 0xd8 && buf[2] === 0xff) {
    return 'image/jpeg';
  }
  if (buf.length >= 6 &&
      buf[0] === 0x47 && buf[1] === 0x49 && buf[2] === 0x46 && buf[3] === 0x38 &&
      (buf[4] === 0x37 || buf[4] === 0x39) && buf[5] === 0x61) {
    return 'image/gif';
  }
  if (buf.length >= 12 &&
      buf.toString('ascii', 0, 4) === 'RIFF' &&
      buf.toString('ascii', 8, 12) === 'WEBP') {
    return 'image/webp';
  }
  return null;
}

function incompletePng(buf: Buffer): boolean {
  let hasData = false;
  for (let pos = 8; pos + 12 <= buf.length;) {
    const size = buf.readUInt32BE(pos);
    const end = pos + 8 + size;
    if (end + 4 > buf.length) return true;
    const type = buf.toString('latin1', pos + 4, pos + 8);
    if (pos === 8 && (type !== 'IHDR' || size !== 13 || !buf.readUInt32BE(16) || !buf.readUInt32BE(20))) return true;
    // Only critical chunks affect decoding. A damaged ancillary chunk can be ignored.
    if (!(buf[pos + 4] & 0x20) && crc32(buf.subarray(pos + 4, end)) !== buf.readUInt32BE(end)) return true;
    if (type === 'IDAT' && size > 0) hasData = true;
    if (type === 'IEND') return !hasData || size !== 0;
    pos = end + 4;
  }
  return true;
}

function incompleteGif(buf: Buffer): boolean {
  // A semicolon inside a palette or a data sub-block is not the GIF trailer.
  const paletteBytes = (packed: number) => packed & 0x80 ? 3 * (2 << (packed & 7)) : 0;
  let hasFrame = false;
  let pos = 13 + paletteBytes(buf[10]);
  while (pos < buf.length) {
    const tag = buf[pos++];
    if (tag === 0x3b) return !hasFrame;
    if (tag === 0x2c) {
      if (pos + 9 > buf.length) return true;
      pos += 9 + paletteBytes(buf[pos + 8]) + 1; // descriptor, local palette, LZW code size
      hasFrame = true;
    } else if (tag === 0x21) {
      pos++; // extension label
    } else {
      return true;
    }
    while (pos < buf.length && buf[pos] !== 0) pos += 1 + buf[pos];
    pos++;
  }
  return true;
}

function incompleteWebp(buf: Buffer): boolean {
  const end = 8 + buf.readUInt32LE(4);
  if (end > buf.length) return true;
  for (let pos = 12; pos + 8 <= end;) {
    const type = buf.toString('latin1', pos, pos + 4);
    const size = buf.readUInt32LE(pos + 4);
    if (pos + 8 + size > end) return true;
    if (type === 'VP8 ' || type === 'VP8L' || type === 'ANMF') return size === 0;
    pos += 8 + size + (size & 1);
  }
  return true;
}

const jpegEnd = Buffer.from([0xff, 0xd9]);

/** Skip length-delimited metadata, which may contain an entire embedded JPEG thumbnail. */
export function readJpegHeader(buf: Buffer) {
  let dimensions: { width: number; height: number } | null = null;
  let pos = 2;
  while (pos + 4 <= buf.length && buf[pos] === 0xff) {
    while (pos < buf.length && buf[pos] === 0xff) pos++;
    if (pos + 3 > buf.length) break;
    const marker = buf[pos++];
    if (marker === 0xd9) break;
    if (marker === 0x01 || (marker >= 0xd0 && marker <= 0xd8)) continue;
    const size = buf.readUInt16BE(pos);
    if (size < 2 || pos + size > buf.length) break;
    if (marker === 0xda) return { dimensions, scanStart: pos + size };
    if (marker >= 0xc0 && marker <= 0xc2 && size >= 7) {
      const width = buf.readUInt16BE(pos + 5);
      const height = buf.readUInt16BE(pos + 3);
      if (width && height) dimensions = { width, height };
    }
    pos += size;
  }
  return { dimensions, scanStart: null };
}

/** Check framing without inflating image data. The decoder remains responsible for pixel validity. */
export function isIncompleteImage(buf: Buffer, mime: string): boolean {
  const detected = detectImageMimeFromMagic(buf);
  if (mime !== detected) return ['image/png', 'image/jpeg', 'image/gif', 'image/webp'].includes(mime);
  switch (detected) {
    case 'image/png': return incompletePng(buf);
    case 'image/gif': return incompleteGif(buf);
    case 'image/webp': return incompleteWebp(buf);
    case 'image/jpeg': {
      const { scanStart } = readJpegHeader(buf);
      return scanStart === null || buf.indexOf(jpegEnd, scanStart) < 0;
    }
  }
}
