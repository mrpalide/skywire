// Audio worklets for SkyMeet: "capture" cuts the microphone into 20 ms frames,
// "playout" plays every speaker through a jitter buffer and mixes them.
// JitterBuffer is exported for the node tests; the processors exist only in a worklet.

export const RATE = 48000;
export const FRAME = 960; // 20 ms at 48 kHz
const FADE = 120; // 2.5 ms crossfade over every cut, so the jump makes no click

// JitterBuffer holds one speaker's decoded samples. It starts at target, refills
// when dry, skips past max, and drops what a burst left unused (see pullInto).
export class JitterBuffer {
  constructor(target = RATE * 0.08, max = RATE * 0.4, size = RATE, slack = RATE * 0.04) {
    this.target = target;
    this.max = max;
    this.slack = slack;
    this.low = Infinity; // fewest samples waiting this second, after a pull
    this.pulled = 0;
    this.fadeFrom = 0; // where the stream would have gone on without the cut
    this.fadeLeft = 0;
    this.ring = new Float32Array(size);
    this.read = 0;
    this.write = 0;
    this.primed = false;
    this.underruns = 0;
    this.skipped = 0;
  }

  get buffered() { return this.write - this.read; }

  push(pcm) {
    if (pcm.length > this.ring.length) pcm = pcm.subarray(pcm.length - this.ring.length);
    for (let i = 0; i < pcm.length; i++) this.ring[(this.write + i) % this.ring.length] = pcm[i];
    this.write += pcm.length;
    if (this.buffered > this.ring.length) this.read = this.write - this.ring.length;
    if (this.buffered > this.max) this.cut(this.buffered - this.target);
    if (!this.primed && this.buffered >= this.target) this.primed = true;
  }

  // pullInto adds n samples to out, mixing, and reports whether it played.
  pullInto(out, n) {
    if (!this.primed) return false;
    if (this.buffered < n) {
      this.primed = false;
      this.underruns++;
      return false;
    }
    const len = this.ring.length;
    for (let i = 0; i < n; i++) {
      let v = this.ring[(this.read + i) % len];
      if (this.fadeLeft > 0) {
        const w = this.fadeLeft / FADE; // the old stream's share, falling to 0
        v = v * (1 - w) + this.ring[(this.fadeFrom + i) % len] * w;
        this.fadeLeft--;
      }
      out[i] += v;
    }
    this.read += n;
    this.fadeFrom += n;
    // Samples that waited all second beyond target and slack only add delay.
    this.low = Math.min(this.low, this.buffered);
    this.pulled += n;
    if (this.pulled >= RATE) {
      if (this.low > this.target + this.slack) this.cut(this.low - this.target);
      this.low = Infinity;
      this.pulled = 0;
    }
    return true;
  }

  // cut skips drop samples, fading from where the stream was over FADE samples.
  cut(drop) {
    this.fadeFrom = this.read;
    this.fadeLeft = FADE;
    this.read += drop;
    this.skipped += drop;
  }
}

if (typeof AudioWorkletProcessor !== 'undefined') {
  class Capture extends AudioWorkletProcessor {
    constructor() {
      super();
      this.buf = new Float32Array(FRAME);
      this.n = 0;
      this.on = true;
      this.port.onmessage = (e) => { if (e.data === 'stop') this.on = false; };
    }

    process(inputs) {
      if (!this.on) return false;
      const ch = inputs[0] && inputs[0][0];
      if (!ch) return true;
      for (let i = 0; i < ch.length; i++) {
        this.buf[this.n++] = ch[i];
        if (this.n === FRAME) {
          let sum = 0;
          for (let k = 0; k < FRAME; k++) sum += this.buf[k] * this.buf[k];
          const out = this.buf;
          this.port.postMessage({ pcm: out, rms: Math.sqrt(sum / FRAME) }, [out.buffer]);
          this.buf = new Float32Array(FRAME);
          this.n = 0;
        }
      }
      return true;
    }
  }

  class Playout extends AudioWorkletProcessor {
    constructor() {
      super();
      this.speakers = new Map();
      this.port.onmessage = (e) => {
        const m = e.data;
        if (m.pcm) {
          let jb = this.speakers.get(m.id);
          if (!jb) { jb = new JitterBuffer(); this.speakers.set(m.id, jb); }
          jb.push(m.pcm);
        } else if (m.forget !== undefined) {
          this.speakers.delete(m.forget);
        } else if (m.stats) {
          const s = {};
          for (const [id, jb] of this.speakers) s[id] = { bufferedMs: Math.round(jb.buffered / RATE * 1000), underruns: jb.underruns, skippedMs: Math.round(jb.skipped / RATE * 1000) };
          this.port.postMessage({ stats: s });
        }
      };
    }

    process(_inputs, outputs) {
      const out = outputs[0] && outputs[0][0];
      if (!out) return true;
      out.fill(0);
      for (const jb of this.speakers.values()) jb.pullInto(out, out.length);
      for (let i = 0; i < out.length; i++) {
        if (out[i] > 1) out[i] = 1; else if (out[i] < -1) out[i] = -1;
      }
      for (let c = 1; c < outputs[0].length; c++) outputs[0][c].set(out);
      return true;
    }
  }

  registerProcessor('skymeet-capture', Capture);
  registerProcessor('skymeet-playout', Playout);
}
