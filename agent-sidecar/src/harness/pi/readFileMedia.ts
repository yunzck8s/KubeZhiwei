import { execFile } from 'node:child_process';
import type { FileHandle } from 'node:fs/promises';
import { detectImageMimeFromMagic, isIncompleteImage, readJpegHeader, type SupportedVisionMime } from './imageIntegrity.ts';

export { detectImageMimeFromMagic, type SupportedVisionMime };

export const TARGET_IMAGE_RAW_BYTES = 768 * 1024;
export const MAX_IMAGE_RAW_BYTES = Math.floor(1.5 * 1024 * 1024);
export const MAX_PROMPT_IMAGES_RAW_BYTES = Math.floor(1.8 * 1024 * 1024);
export const MAX_IMAGE_DISK_BYTES = 20 * 1024 * 1024;
export const MAX_IMAGE_PIXELS = 40_000_000;
export const IMAGE_MAX_DIMENSION = 1568;
export const INLINE_IMAGE_NOTE = ' — [图片内容已随本轮消息附带，可直接查看]';
export const MEDIA_PEEK_BYTES = 8192;

/** Read at most byteLimit bytes from one handle, reusing any prefix already probed. */
export async function readFilePrefix(handle: FileHandle, byteLimit: number, prefix?: Buffer): Promise<Buffer> {
  if (prefix && prefix.length >= byteLimit) return prefix.subarray(0, byteLimit);
  const buf = Buffer.allocUnsafe(byteLimit);
  let offset = prefix?.copy(buf) ?? 0;
  while (offset < byteLimit) {
    const { bytesRead } = await handle.read(buf, offset, byteLimit - offset, offset);
    if (!bytesRead) break;
    offset += bytesRead;
  }
  return buf.subarray(0, offset);
}

export type ImageCompressorFn = (
  buf: Buffer,
  mime: SupportedVisionMime,
  opts: { maxDimension: number; targetBytes: number },
) => Promise<{ buf: Buffer; mime: SupportedVisionMime } | null>;

export interface ImageDimensions {
  width: number;
  height: number;
}

export type PreparedVisionImageResult =
  | {
      kind: 'image';
      mimeType: SupportedVisionMime;
      data: string;
      caption: string;
      rawBytes: number;
      width?: number;
      height?: number;
      compressed: boolean;
    }
  | {
      kind: 'intercepted';
      reason: 'vision_unsupported' | 'too_large' | 'invalid_image';
      text: string;
    };

export function formatBytesHuman(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`;
}

/** Bounds-checked dimension parser for PNG, GIF, JPEG (SOF0/1/2), and WebP (VP8/VP8L/VP8X). */
export function parseImageDimensions(buf: Buffer, mime: SupportedVisionMime): ImageDimensions | null {
  if (mime === 'image/png') {
    if (buf.length < 24) return null;
    if (buf.toString('ascii', 12, 16) !== 'IHDR') return null;
    const width = buf.readUInt32BE(16);
    const height = buf.readUInt32BE(20);
    return width > 0 && height > 0 ? { width, height } : null;
  }
  if (mime === 'image/gif') {
    if (buf.length < 10) return null;
    const width = buf.readUInt16LE(6);
    const height = buf.readUInt16LE(8);
    return width > 0 && height > 0 ? { width, height } : null;
  }
  if (mime === 'image/jpeg') return readJpegHeader(buf).dimensions;
  if (mime === 'image/webp') {
    if (buf.length < 30) return null;
    const chunk = buf.toString('ascii', 12, 16);
    if (chunk === 'VP8X' && buf.length >= 30) {
      const width = 1 + (buf[24] | (buf[25] << 8) | (buf[26] << 16));
      const height = 1 + (buf[27] | (buf[28] << 8) | (buf[29] << 16));
      return width > 0 && height > 0 ? { width, height } : null;
    }
    if (chunk === 'VP8 ' && buf.length >= 30 && buf[23] === 0x9d && buf[24] === 0x01 && buf[25] === 0x2a) {
      const width = buf.readUInt16LE(26) & 0x3fff;
      const height = buf.readUInt16LE(28) & 0x3fff;
      return width > 0 && height > 0 ? { width, height } : null;
    }
    if (chunk === 'VP8L' && buf.length >= 25 && buf[20] === 0x2f) {
      const b0 = buf[21], b1 = buf[22], b2 = buf[23], b3 = buf[24];
      const width = 1 + (((b1 & 0x3f) << 8) | b0);
      const height = 1 + (((b3 & 0x0f) << 10) | (b2 << 2) | ((b1 & 0xc0) >> 6));
      return width > 0 && height > 0 ? { width, height } : null;
    }
  }
  return null;
}

function fileExtLower(filePath: string): string {
  const idx = filePath.lastIndexOf('.');
  return idx >= 0 ? filePath.slice(idx).toLowerCase() : '';
}

function detectKnownBinaryMagic(sample: Buffer, filePath: string): string | null {
  const ext = fileExtLower(filePath);
  if (sample.length >= 5 && sample.toString('ascii', 0, 5) === '%PDF-') return 'PDF 文档 (application/pdf)';
  if (sample.length >= 4 && sample[0] === 0x50 && sample[1] === 0x4b && sample[2] === 0x03 && sample[3] === 0x04) {
    if (ext === '.docx') return 'Word 文档 (.docx)';
    if (ext === '.xlsx') return 'Excel 表格 (.xlsx)';
    if (ext === '.pptx') return 'PowerPoint 演示文稿 (.pptx)';
    if (ext === '.jar') return 'Java 归档 (.jar)';
    return 'ZIP 压缩包 (application/zip)';
  }
  if (sample.length >= 2 && sample[0] === 0x1f && sample[1] === 0x8b) return 'Gzip 压缩文件 (application/gzip)';
  if (sample.length >= 3 && sample.toString('ascii', 0, 3) === 'BZh') return 'Bzip2 压缩文件 (application/x-bzip2)';
  if (sample.length >= 6 &&
      sample[0] === 0xfd && sample[1] === 0x37 && sample[2] === 0x7a &&
      sample[3] === 0x58 && sample[4] === 0x5a && sample[5] === 0x00) {
    return 'XZ 压缩文件 (application/x-xz)';
  }
  if (sample.length >= 4 && sample[0] === 0x7f && sample.toString('ascii', 1, 4) === 'ELF') {
    return 'ELF 二进制可执行文件';
  }
  if (sample.length >= 16 && sample.toString('ascii', 0, 16) === 'SQLite format 3\0') {
    return 'SQLite 数据库文件';
  }
  if (sample.length >= 4 && sample[0] === 0x00 && sample.toString('ascii', 1, 4) === 'asm') {
    return 'WebAssembly 二进制 (.wasm)';
  }
  if (sample.length >= 2 && sample[0] === 0x42 && sample[1] === 0x4d && ext === '.bmp') {
    return 'BMP 位图 (image/bmp)';
  }
  if (sample.length >= 4 &&
      ((sample[0] === 0x49 && sample[1] === 0x49 && sample[2] === 0x2a && sample[3] === 0x00) ||
       (sample[0] === 0x4d && sample[1] === 0x4d && sample[2] === 0x00 && sample[3] === 0x2a))) {
    return 'TIFF 图片 (image/tiff)';
  }
  if (sample.length >= 12 && sample.toString('ascii', 4, 8) === 'ftyp') {
    const brand = sample.toString('ascii', 8, 12).toLowerCase();
    if (brand === 'avif' || brand === 'avis') return 'AVIF 图片 (image/avif)';
    if (brand === 'heic' || brand === 'heix' || brand === 'mif1') return 'HEIC/HEIF 图片 (image/heic)';
  }
  if (sample.length >= 4 && sample[0] === 0x00 && sample[1] === 0x00 && sample[2] === 0x01 && sample[3] === 0x00) {
    return 'ICO 图标 (image/x-icon)';
  }
  return null;
}

/**
 * Detect non-vision binary files from header magic bytes, NUL bytes, or excessive control bytes.
 * Preserves valid UTF-8 and GBK Chinese text files without NUL/control bytes.
 */
export function detectBinaryFile(sample: Buffer, filePath: string): { isBinary: boolean; detectedType: string } {
  const known = detectKnownBinaryMagic(sample, filePath);
  if (known) return { isBinary: true, detectedType: known };

  const scanLen = Math.min(sample.length, MEDIA_PEEK_BYTES);
  if (scanLen === 0) return { isBinary: false, detectedType: '' };
  let controlCount = 0;
  for (let i = 0; i < scanLen; i++) {
    const b = sample[i];
    if (b === 0x00) return { isBinary: true, detectedType: '二进制数据（含 NUL 字节）' };
    // Exclude tab (0x09), LF (0x0A), CR (0x0D), BS (0x08), FF (0x0C), and ANSI ESC (0x1B).
    if ((b < 0x09 && b !== 0x08) || (b >= 0x0e && b <= 0x1f && b !== 0x1b)) {
      controlCount++;
    }
  }
  if (controlCount / scanLen > 0.3) {
    return { isBinary: true, detectedType: '二进制数据（控制字符占比过高）' };
  }
  return { isBinary: false, detectedType: '' };
}

const PILLOW_COMPRESS_SCRIPT = `
import io, sys, warnings
from PIL import Image, ImageOps

Image.MAX_IMAGE_PIXELS = 40_000_000
warnings.simplefilter('error', Image.DecompressionBombWarning)
max_dim = max(64, int(sys.argv[1]))
target = max(16384, int(sys.argv[2]))
raw = sys.stdin.buffer.read()

img = Image.open(io.BytesIO(raw))
if img.width * img.height > 40_000_000:
    sys.exit(2)
img = ImageOps.exif_transpose(img)
img.thumbnail((max_dim, max_dim), Image.Resampling.LANCZOS)

fmt = (img.format or '').upper()
has_alpha = img.mode in ('RGBA', 'LA') or (img.mode == 'P' and 'transparency' in img.info)

if fmt == 'PNG' and has_alpha:
    buf = io.BytesIO()
    img.save(buf, format='PNG', optimize=True)
    if buf.tell() <= target:
        sys.stdout.buffer.write(buf.getvalue())
        sys.exit(0)

if img.mode in ('RGBA', 'LA', 'P'):
    rgba = img.convert('RGBA')
    bg = Image.new('RGB', rgba.size, (255, 255, 255))
    bg.paste(rgba, mask=rgba.split()[-1])
    rgb = bg
else:
    rgb = img.convert('RGB')

for q in (85, 72, 58, 45):
    buf = io.BytesIO()
    rgb.save(buf, format='JPEG', quality=q, optimize=True)
    if buf.tell() <= target or q == 45:
        sys.stdout.buffer.write(buf.getvalue())
        sys.exit(0)
`;

/**
 * Optional Pillow image compressor executed via stdin/stdout without shell or temp files.
 * Returns null cleanly when python3 or Pillow is unavailable or compression fails.
 */
export const compressImageWithPillow: ImageCompressorFn = async (buf, _mime, opts) => {
  return await new Promise((resolve) => {
    const child = execFile(
      'python3',
      ['-c', PILLOW_COMPRESS_SCRIPT, String(opts.maxDimension), String(opts.targetBytes)],
      {
        timeout: 5000,
        maxBuffer: MAX_IMAGE_RAW_BYTES + 128 * 1024,
        encoding: 'buffer',
      },
      (err, stdout) => {
        if (err || !Buffer.isBuffer(stdout) || stdout.length === 0) {
          resolve(null);
          return;
        }
        const outMime = detectImageMimeFromMagic(stdout);
        if (!outMime) {
          resolve(null);
          return;
        }
        resolve({ buf: stdout, mime: outMime });
      },
    );
    child.stdin?.on('error', () => {});
    child.stdin?.end(buf);
  });
};

export function formatVisionInterceptMessage(
  displayPath: string,
  mime: string,
  sizeBytes: number,
  dims?: ImageDimensions | null,
): string {
  const dimText = dims ? `，${dims.width}×${dims.height}` : '';
  return `[图片拦截] ${displayPath} 是图片文件（${mime}${dimText}，${formatBytesHuman(sizeBytes)}）。本轮仅处理文字，无法查看图片内容。请检查文件后重新上传，或提供文字描述。`;
}

export function formatOversizedImageInterceptMessage(displayPath: string, sizeBytes: number): string {
  return `[图片拦截] ${displayPath} 体积过大（${formatBytesHuman(sizeBytes)}），超过单张图片识图上限（${formatBytesHuman(MAX_IMAGE_RAW_BYTES)}），已停止按文本读取。请压缩或裁剪图片后重试，或直接提供关键报错文字。`;
}

export function formatInvalidImageMessage(displayPath: string): string {
  return `[图片拦截] ${displayPath} 文件不完整或已损坏，无法读取图片内容。请确认原图能正常打开后重新上传。`;
}

export function formatBinaryInterceptMessage(displayPath: string, detectedType: string, sizeBytes: number): string {
  return `[二进制文件拦截] ${displayPath} 是非文本二进制文件（${detectedType}，${formatBytesHuman(sizeBytes)}），Read 工具不能按 UTF-8 文本读取以免产生乱码或存储异常。如需解析 PDF/Office 文档内容，请使用 Bash 调用 python3（pypdf/pdfplumber/python-docx/openpyxl/python-pptx）提取文本。`;
}

export async function prepareImageBufferForVision(
  buf: Buffer,
  mime: SupportedVisionMime,
  displayPath: string,
  opts?: {
    visionAvailable?: boolean;
    compressImageFn?: ImageCompressorFn;
    targetBytes?: number;
    maxBytes?: number;
    maxDimension?: number;
  },
): Promise<PreparedVisionImageResult> {
  const dims = parseImageDimensions(buf, mime);
  if (opts?.visionAvailable === false) {
    return {
      kind: 'intercepted',
      reason: 'vision_unsupported',
      text: formatVisionInterceptMessage(displayPath, mime, buf.length, dims),
    };
  }
  if (dims && dims.width * dims.height > MAX_IMAGE_PIXELS) {
    return {
      kind: 'intercepted',
      reason: 'too_large',
      text: `[图片拦截] ${displayPath} 像素尺寸过大（${dims.width}×${dims.height}），超过安全识图上限（${MAX_IMAGE_PIXELS.toLocaleString('en-US')} 像素），已停止解析。请缩小尺寸后重试。`,
    };
  }

  const targetBytes = opts?.targetBytes ?? TARGET_IMAGE_RAW_BYTES;
  const maxBytes = opts?.maxBytes ?? MAX_IMAGE_RAW_BYTES;
  const maxDimension = opts?.maxDimension ?? IMAGE_MAX_DIMENSION;
  if (isIncompleteImage(buf, mime)) {
    return buf.length > maxBytes
      ? { kind: 'intercepted', reason: 'too_large', text: formatOversizedImageInterceptMessage(displayPath, buf.length) }
      : { kind: 'intercepted', reason: 'invalid_image', text: formatInvalidImageMessage(displayPath) };
  }
  let finalBuf = buf;
  let finalMime = mime;
  let compressed = false;

  const shouldCompress =
    buf.length > targetBytes ||
    Boolean(dims && (dims.width > maxDimension || dims.height > maxDimension));
  if (shouldCompress) {
    const compressor = opts?.compressImageFn === undefined ? compressImageWithPillow : opts.compressImageFn;
    try {
      const comp = await compressor(buf, mime, { maxDimension, targetBytes });
      if (comp && comp.buf.length > 0 && comp.buf.length < finalBuf.length && !isIncompleteImage(comp.buf, comp.mime)) {
        finalBuf = comp.buf;
        finalMime = comp.mime;
        compressed = true;
      }
    } catch {
      // Degrade gracefully when optional compressor fails.
    }
  }

  if (finalBuf.length > maxBytes) {
    return {
      kind: 'intercepted',
      reason: 'too_large',
      text: formatOversizedImageInterceptMessage(displayPath, buf.length),
    };
  }

  const finalDims = parseImageDimensions(finalBuf, finalMime) ?? dims;
  const dimLabel = finalDims ? `，${finalDims.width}×${finalDims.height}` : '';
  const sizeLabel = compressed
    ? `${formatBytesHuman(buf.length)} -> ${formatBytesHuman(finalBuf.length)}`
    : formatBytesHuman(finalBuf.length);
  return {
    kind: 'image',
    mimeType: finalMime,
    data: finalBuf.toString('base64'),
    caption: `[已读取图片文件] ${displayPath}（${finalMime}${dimLabel}，${sizeLabel}）`,
    rawBytes: finalBuf.length,
    ...(finalDims ? { width: finalDims.width, height: finalDims.height } : {}),
    compressed,
  };
}
