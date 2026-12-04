// node cmd/apps/skymeet/commands/webtest/layout.test.mjs
import assert from 'node:assert/strict';
import { gridFor, pageOf, SpeakerLights, PAGE_MAX, tileSize } from '../static/js/layout.js';

assert.deepEqual(gridFor(1), { cols: 1, rows: 1 });
assert.deepEqual(gridFor(2), { cols: 2, rows: 1 });
assert.deepEqual(gridFor(4), { cols: 2, rows: 2 });
assert.deepEqual(gridFor(5), { cols: 3, rows: 2 });
assert.deepEqual(gridFor(9), { cols: 3, rows: 3 });
assert.deepEqual(gridFor(20), { cols: 3, rows: 3 });

// The window in the G2 owner run: a wide, short stage. Two rows must fit its
// height, so the tiles shrink below what the width allows.
const wide = tileSize(2, 2, 1248, 506, 8);
assert.ok(wide.h * 2 + 8 <= 506, 'two rows fit the height');
assert.ok(wide.w * 2 + 8 <= 1248, 'two columns fit the width');
assert.equal(wide.w, Math.floor(((506 - 8) / 2) * 16 / 9));
const tall = tileSize(2, 2, 800, 2000, 8);
assert.equal(tall.w, 396, 'a tall stage is limited by its width');
assert.equal(tall.h, Math.floor(396 * 9 / 16));
assert.deepEqual(tileSize(3, 3, 0, 0, 8), { w: 0, h: 0 }, 'a hidden stage gives no size');

const tiles = Array.from({ length: 20 }, (_, i) => i);
assert.equal(pageOf(tiles, 0).pages, 3);
assert.deepEqual(pageOf(tiles, 2).tiles, [18, 19]);
assert.equal(pageOf(tiles, 9).page, 2, 'a page past the end shows the last');
assert.equal(pageOf([], 0).pages, 1);
assert.equal(PAGE_MAX, 9);

const s = new SpeakerLights(72, 600);
s.update(1, 100, 0);
s.update(1, 100, 20);
assert.equal(s.speaking(1, 20), true);
assert.equal(s.speaking(1, 500), true, 'held');
assert.equal(s.speaking(1, 700), false, 'released after the hold');
s.update(2, 40, 0);
assert.equal(s.speaking(2, 10), false, 'quiet is not speaking');

console.log('skymeet layout ok');
