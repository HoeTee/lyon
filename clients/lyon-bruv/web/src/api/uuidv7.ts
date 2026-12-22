let lastMs = 0;
let seqCounter = 0;

/**
 * Generates an RFC 9562 UUIDv7 string (monotonic within the same millisecond).
 * Required for idempotent `request_id` on all Lyon /v1 write endpoints.
 */
export function uuidv7(): string {
  const bytes = new Uint8Array(16);
  if (typeof globalThis.crypto !== 'undefined' && globalThis.crypto.getRandomValues) {
    globalThis.crypto.getRandomValues(bytes);
  } else {
    for (let i = 0; i < 16; i++) {
      bytes[i] = Math.floor(Math.random() * 256);
    }
  }

  let now = Date.now();
  if (now <= lastMs) {
    seqCounter = (seqCounter + 1) & 0x0fff;
    if (seqCounter === 0) {
      now = lastMs + 1;
    } else {
      now = lastMs;
    }
  } else {
    seqCounter = ((bytes[6]! & 0x0f) << 8) | bytes[7]!;
  }
  lastMs = now;

  // 48-bit big-endian Unix timestamp in milliseconds
  bytes[0] = Math.floor(now / 0x10000000000) & 0xff;
  bytes[1] = Math.floor(now / 0x100000000) & 0xff;
  bytes[2] = (now >>> 24) & 0xff;
  bytes[3] = (now >>> 16) & 0xff;
  bytes[4] = (now >>> 8) & 0xff;
  bytes[5] = now & 0xff;

  // Version 7 (0111) + 12-bit monotonic sub-ms sequence
  bytes[6] = 0x70 | ((seqCounter >>> 8) & 0x0f);
  bytes[7] = seqCounter & 0xff;

  // Variant RFC 4122 (10xx)
  bytes[8] = (bytes[8]! & 0x3f) | 0x80;

  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
