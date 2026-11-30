// Tile grid sizes, playbook section 5.3 S6: up to 9 tiles on a page.
export const PAGE_MAX = 9;

// gridFor returns {cols, rows} for n tiles on one page.
export function gridFor(n) {
  if (n <= 1) return { cols: 1, rows: 1 };
  if (n === 2) return { cols: 2, rows: 1 };
  if (n <= 4) return { cols: 2, rows: 2 };
  if (n <= 6) return { cols: 3, rows: 2 };
  return { cols: 3, rows: 3 };
}

// pageOf returns the tiles on page p (from 0) and how many pages there are.
export function pageOf(tiles, p) {
  const pages = Math.max(1, Math.ceil(tiles.length / PAGE_MAX));
  const page = Math.min(Math.max(0, p), pages - 1);
  return { tiles: tiles.slice(page * PAGE_MAX, page * PAGE_MAX + PAGE_MAX), page, pages };
}

// SpeakerLights turns frame levels into a speaking ring that fades in fast
// and holds 600 ms after speech stops, so it does not flicker.
export class SpeakerLights {
  constructor(threshold = 72, hold = 600) {
    this.threshold = threshold;
    this.hold = hold;
    this.ema = new Map();
    this.lastLoud = new Map();
  }

  update(id, lv, now) {
    const prev = this.ema.has(id) ? this.ema.get(id) : lv;
    const e = prev + 0.3 * (lv - prev);
    this.ema.set(id, e);
    if (e >= this.threshold) this.lastLoud.set(id, now);
  }

  speaking(id, now) {
    const t = this.lastLoud.get(id);
    return t !== undefined && now - t < this.hold;
  }

  forget(id) { this.ema.delete(id); this.lastLoud.delete(id); }
}
