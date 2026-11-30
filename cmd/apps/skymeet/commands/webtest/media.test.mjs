// node cmd/apps/skymeet/commands/webtest/media.test.mjs
// Tests the UI's pure media logic: the bridge wire format and the jitter buffer.
import assert from 'node:assert/strict';
import { headerRead, headerWrite, publishMessage, pingMessage, messageRead, level, RawFramer, rawFrame, MSG, KIND, HEADER_SIZE } from '../static/js/media/wire.js';
import { JitterBuffer, RATE, FRAME } from '../static/js/media/worklets.js';

// The header matches Go's layout byte for byte (pkg/skymeet/frame).
{
  const goHeader = Uint8Array.from([1, 1, 12, 0, 0, 7, 0, 3, 0, 0, 0, 42, 0, 0, 3, 72, 0, 1, 90, 0, 0, 0, 0, 29]);
  const h = headerRead(new DataView(goHeader.buffer), 0);
  assert.deepEqual(
    { kind: h.kind, flags: h.flags, sender: h.sender, epoch: h.epoch, number: h.number, time: h.time, fragments: h.fragments, level: h.level, payloadLen: h.payloadLen },
    { kind: 1, flags: 12, sender: 7, epoch: 3, number: 42, time: 840, fragments: 1, level: 90, payloadLen: 29 });
  const back = new Uint8Array(HEADER_SIZE);
  headerWrite(new DataView(back.buffer), 0, h);
  assert.deepEqual(back, goHeader);
}

// A publish message round trips.
{
  const m = publishMessage({ kind: KIND.mic, level: 99, time: 123456 }, Uint8Array.from([5, 6, 7]));
  const r = messageRead(m);
  assert.equal(r.type, MSG.publish);
  assert.equal(r.header.level, 99);
  assert.equal(r.header.time, 123456);
  assert.equal(r.header.payloadLen, 3);
  assert.deepEqual([...r.payload], [5, 6, 7]);
  assert.equal(messageRead(pingMessage(1234.5)).clock, 1234.5);
  assert.equal(messageRead(new Uint8Array([2, 1])), null);
}

// level matches Go's meetbot.Level.
assert.equal(level(0), 0);
assert.equal(level(1), 127);
assert.equal(level(0.1), 107);
assert.equal(level(2), 127);

// The raw framer splits messages that arrive in odd pieces.
{
  const msgs = [Uint8Array.from([1, 2, 3]), new Uint8Array(0), Uint8Array.from(Array.from({ length: 300 }, (_, i) => i & 255))];
  const stream = msgs.map(rawFrame).reduce((a, b) => { const n = new Uint8Array(a.length + b.length); n.set(a); n.set(b, a.length); return n; });
  const f = new RawFramer();
  const got = [];
  for (let i = 0; i < stream.length; i += 7) got.push(...f.push(stream.subarray(i, i + 7)));
  assert.equal(got.length, 3);
  assert.deepEqual([...got[2]], [...msgs[2]]);
}

// The jitter buffer waits for its target, plays, refills after running dry, and skips when too far behind.
{
  const jb = new JitterBuffer(FRAME * 4, FRAME * 20);
  const out = new Float32Array(128);
  const frame = (v) => new Float32Array(FRAME).fill(v);
  jb.push(frame(0.5));
  assert.equal(jb.pullInto(out, 128), false, 'plays before the target is buffered');
  for (let i = 0; i < 3; i++) jb.push(frame(0.5));
  assert.equal(jb.pullInto(out, 128), true);
  assert.equal(out[0], 0.5);
  while (jb.buffered >= 128) jb.pullInto(new Float32Array(128), 128);
  assert.equal(jb.pullInto(new Float32Array(128), 128), false);
  assert.equal(jb.underruns, 1);
  assert.equal(jb.primed, false);
  for (let i = 0; i < 30; i++) jb.push(frame(0.1));
  assert.ok(jb.buffered <= FRAME * 20, 'delay grew past the maximum: ' + jb.buffered);
  assert.ok(jb.skipped > 0);

  // A burst that leaves the buffer above target is drained within two seconds,
  // and the cut through a continuous tone makes no jump (it would click).
  {
    const jb = new JitterBuffer(FRAME * 4, FRAME * 20);
    let k = 0;
    const tone = () => { const f = new Float32Array(FRAME); for (let i = 0; i < FRAME; i++) f[i] = 0.5 * Math.sin(2 * Math.PI * 440 * k++ / RATE); return f; };
    for (let i = 0; i < 8; i++) jb.push(tone()); // 160 ms at once
    let last = null, step = 0;
    for (let t = 0; t < 100; t++) { // 2 s of steady 20 ms frames, played in 128 sample quanta like a worklet
      jb.push(tone());
      for (let q = 0; q < FRAME; q += 128) {
        const out = new Float32Array(Math.min(128, FRAME - q));
        jb.pullInto(out, out.length);
        for (const v of out) { if (last !== null) step = Math.max(step, Math.abs(v - last)); last = v; }
      }
    }
    assert.ok(jb.skipped > 0, 'the burst was not drained');
    assert.ok(jb.buffered <= FRAME * 4 + RATE * 0.04, 'a burst stayed as delay: ' + jb.buffered / RATE * 1000 + ' ms');
    assert.equal(jb.underruns, 0, 'draining ran the buffer dry');
    assert.ok(step < 0.06, 'the cut jumps by ' + step.toFixed(3) + ', a click (a 440 Hz tone at 0.5 steps by 0.029)');
  }

  // Two speakers mix.
  const a = new JitterBuffer(FRAME, FRAME * 10), b = new JitterBuffer(FRAME, FRAME * 10);
  a.push(frame(0.25)); b.push(frame(0.5));
  const mix = new Float32Array(128);
  a.pullInto(mix, 128); b.pullInto(mix, 128);
  assert.equal(mix[10], 0.75);
  assert.equal(RATE, 48000);
}

console.log('skymeet media ok');
