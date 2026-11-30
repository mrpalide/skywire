// node cmd/apps/skymeet/commands/webtest/layout.test.mjs
import assert from 'node:assert/strict';
import { gridFor, pageOf, SpeakerLights, PAGE_MAX } from '../static/js/layout.js';

assert.deepEqual(gridFor(1), { cols: 1, rows: 1 });
assert.deepEqual(gridFor(2), { cols: 2, rows: 1 });
assert.deepEqual(gridFor(4), { cols: 2, rows: 2 });
assert.deepEqual(gridFor(5), { cols: 3, rows: 2 });
assert.deepEqual(gridFor(9), { cols: 3, rows: 3 });
assert.deepEqual(gridFor(20), { cols: 3, rows: 3 });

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
