// The media bridge's wire format, the same as cmd/apps/skymeet/commands/bridge.go
// and pkg/skymeet/frame: one type byte, a 24 byte header, then the payload.

export const HEADER_SIZE = 24;
export const KIND = { mic: 1, camera: 2, screen: 3, screenAudio: 4 };
export const FLAG = { key: 1, droppable: 2, voice: 4, lastFragment: 8 };
export const MSG = { publish: 1, frame: 2, ping: 7 };
export const LEVEL_MAX = 127;

// headerWrite writes h into view at offset.
export function headerWrite(view, offset, h) {
  view.setUint8(offset, 1);
  view.setUint8(offset + 1, h.kind || 0);
  view.setUint8(offset + 2, h.flags || 0);
  view.setUint8(offset + 3, h.layer || 0);
  view.setUint16(offset + 4, h.sender || 0);
  view.setUint8(offset + 6, h.track || 0);
  view.setUint8(offset + 7, h.epoch || 0);
  view.setUint32(offset + 8, h.number || 0);
  view.setUint32(offset + 12, (h.time || 0) >>> 0);
  view.setUint8(offset + 16, h.fragment || 0);
  view.setUint8(offset + 17, h.fragments || 0);
  view.setUint8(offset + 18, Math.min(LEVEL_MAX, h.level || 0));
  view.setUint8(offset + 19, 0);
  view.setUint32(offset + 20, h.payloadLen || 0);
}

// headerRead reads a header at offset.
export function headerRead(view, offset) {
  return {
    version: view.getUint8(offset),
    kind: view.getUint8(offset + 1),
    flags: view.getUint8(offset + 2),
    layer: view.getUint8(offset + 3),
    sender: view.getUint16(offset + 4),
    track: view.getUint8(offset + 6),
    epoch: view.getUint8(offset + 7),
    number: view.getUint32(offset + 8),
    time: view.getUint32(offset + 12),
    fragment: view.getUint8(offset + 16),
    fragments: view.getUint8(offset + 17),
    level: view.getUint8(offset + 18),
    payloadLen: view.getUint32(offset + 20),
  };
}

// publishMessage builds a message asking the core to publish payload.
export function publishMessage(h, payload) {
  const out = new Uint8Array(1 + HEADER_SIZE + payload.byteLength);
  const view = new DataView(out.buffer);
  view.setUint8(0, MSG.publish);
  headerWrite(view, 1, { ...h, payloadLen: payload.byteLength });
  out.set(payload, 1 + HEADER_SIZE);
  return out;
}

// pingMessage carries the sender's clock, which comes back unchanged.
export function pingMessage(clock) {
  const out = new Uint8Array(9);
  const view = new DataView(out.buffer);
  view.setUint8(0, MSG.ping);
  view.setFloat64(1, clock);
  return out;
}

// messageRead returns {type, header, payload} or {type, clock}, or null.
export function messageRead(bytes) {
  const u8 = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
  if (u8.length < 1) return null;
  const view = new DataView(u8.buffer, u8.byteOffset, u8.byteLength);
  const type = u8[0];
  if (type === MSG.ping && u8.length >= 9) return { type, clock: view.getFloat64(1) };
  if ((type === MSG.frame || type === MSG.publish) && u8.length >= 1 + HEADER_SIZE) {
    return { type, header: headerRead(view, 1), payload: u8.subarray(1 + HEADER_SIZE) };
  }
  return null;
}

// level maps an RMS of 0 to 1 of full scale to 0 to 127, higher louder:
// 127 plus the level in dBFS, as pkg/skymeet/meetbot.Level does.
export function level(rms) {
  if (!(rms > 0)) return 0;
  const v = Math.round(LEVEL_MAX + 20 * Math.log10(rms));
  return Math.max(0, Math.min(LEVEL_MAX, v));
}

// RawFramer splits a byte stream of 4 byte length prefixed messages.
export class RawFramer {
  constructor() { this.buf = new Uint8Array(0); }
  push(chunk) {
    const n = new Uint8Array(this.buf.length + chunk.length);
    n.set(this.buf); n.set(chunk, this.buf.length);
    this.buf = n;
    const out = [];
    while (this.buf.length >= 4) {
      const len = new DataView(this.buf.buffer, this.buf.byteOffset).getUint32(0);
      if (this.buf.length < 4 + len) break;
      out.push(this.buf.slice(4, 4 + len));
      this.buf = this.buf.slice(4 + len);
    }
    return out;
  }
}

// rawFrame prefixes a message with its length.
export function rawFrame(m) {
  const out = new Uint8Array(4 + m.length);
  new DataView(out.buffer).setUint32(0, m.length);
  out.set(m, 4);
  return out;
}
