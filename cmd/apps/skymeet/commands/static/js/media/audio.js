// Audio for SkyMeet: the microphone through the browser's echo canceller,
// Opus with WebCodecs, and playback of every speaker through a jitter buffer
// into the AudioContext. M0 measured that Chromium cancels the echo of audio
// played this way, and far less of audio played through a media element.
import { KIND, FLAG, level } from './wire.js';
import { RATE, FRAME } from './worklets.js';

export function audioSupported() {
  return typeof AudioEncoder === 'function' && typeof AudioDecoder === 'function' && typeof AudioWorkletNode === 'function';
}

export class AudioEngine {
  // onPublish(header, Uint8Array) sends an encoded frame; onLevel(level) reports the microphone.
  constructor({ onPublish, onLevel }) {
    this.onPublish = onPublish;
    this.onLevel = onLevel || (() => {});
    this.muted = false;
    this.decoders = new Map();
    this.levels = [];
    this.started = 0;
    this.encodeAt = new Map(); // timestamp -> performance.now(), for encodeMs
    this.encodeMs = 0;
    this.heard = {}; // sender -> frames received
  }

  // prepare makes the AudioContext. Call it inside a click, before any await:
  // browsers start sound only from a user's action.
  prepare() {
    if (!this.ctx) this.ctx = new AudioContext({ sampleRate: RATE, latencyHint: 'interactive' });
    if (this.ctx.state !== 'running') this.ctx.resume().catch(() => {});
  }

  // start does not wait for sound: without a click the browser keeps the
  // context suspended, and resume() then never settles. The page asks for a click.
  async start({ micId, speakerId } = {}) {
    this.prepare();
    await this.ctx.audioWorklet.addModule(new URL('worklets.js', import.meta.url));
    this.playout = new AudioWorkletNode(this.ctx, 'skymeet-playout', { numberOfInputs: 0, numberOfOutputs: 1, outputChannelCount: [2] });
    this.playout.connect(this.ctx.destination);
    this.playout.port.onmessage = (e) => { if (e.data.stats) this.lastStats = e.data.stats; };
    this.statsTimer = setInterval(() => { if (this.playout) this.playout.port.postMessage({ stats: true }); }, 1000);
    if (speakerId) await this.setSpeaker(speakerId);
    await this.setMic(micId);
    this.started = performance.now();
  }

  async setMic(micId) {
    if (this.stream) this.stream.getTracks().forEach((t) => t.stop());
    if (this.source) this.source.disconnect();
    const audio = { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 };
    if (micId) audio.deviceId = { exact: micId };
    this.stream = await navigator.mediaDevices.getUserMedia({ audio });
    this.source = this.ctx.createMediaStreamSource(this.stream);
    if (!this.capture) {
      this.capture = new AudioWorkletNode(this.ctx, 'skymeet-capture', { numberOfInputs: 1, numberOfOutputs: 1, outputChannelCount: [1] });
      const sink = this.ctx.createGain();
      sink.gain.value = 0;
      this.capture.connect(sink);
      sink.connect(this.ctx.destination);
      this.capture.port.onmessage = (e) => this.captured(e.data.pcm, e.data.rms);
      this.encoderStart();
    }
    this.source.connect(this.capture);
    return this.stream.getAudioTracks()[0].getSettings();
  }

  encoderStart() {
    this.encoder = new AudioEncoder({
      output: (chunk) => {
        const bytes = new Uint8Array(chunk.byteLength);
        chunk.copyTo(bytes);
        const lv = this.levels.shift() || 0;
        const at = this.encodeAt.get(chunk.timestamp);
        if (at !== undefined) { this.encodeAt.delete(chunk.timestamp); this.encodeMs += (performance.now() - at - this.encodeMs) / 8; }
        this.onPublish({ kind: KIND.mic, flags: FLAG.voice, level: lv, time: Math.round(chunk.timestamp / 1000) }, bytes);
      },
      error: (e) => console.warn('SkyMeet audio encoder:', e),
    });
    this.encoder.configure({ codec: 'opus', sampleRate: RATE, numberOfChannels: 1, bitrate: 24000, opus: { frameDuration: 20000, useinbandfec: true } });
  }

  captured(pcm, rms) {
    const lv = level(rms);
    this.onLevel(lv);
    if (this.muted || !this.encoder || this.encoder.state !== 'configured') return;
    if (this.encoder.encodeQueueSize > 4) return; // behind: drop rather than build delay
    this.levels.push(lv);
    const data = new AudioData({ format: 'f32', sampleRate: RATE, numberOfFrames: FRAME, numberOfChannels: 1, timestamp: Math.round((performance.now() - this.started) * 1000), data: pcm });
    if (this.encodeAt.size > 50) this.encodeAt.clear();
    this.encodeAt.set(data.timestamp, performance.now());
    this.encoder.encode(data);
    data.close();
  }

  setMuted(m) { this.muted = m; this.levels = []; }

  async setSpeaker(id) {
    if (this.ctx && typeof this.ctx.setSinkId === 'function') await this.ctx.setSinkId(id || '');
  }

  // receive plays one Opus frame from sender.
  receive(sender, header, payload) {
    this.heard[sender] = (this.heard[sender] || 0) + 1;
    let d = this.decoders.get(sender);
    if (!d) {
      d = new AudioDecoder({
        output: (data) => {
          const pcm = new Float32Array(data.numberOfFrames);
          data.copyTo(pcm, { planeIndex: 0, format: 'f32-planar' });
          data.close();
          this.playout.port.postMessage({ id: sender, pcm }, [pcm.buffer]);
        },
        error: (e) => { console.warn('SkyMeet audio decoder:', e); this.decoders.delete(sender); },
      });
      d.configure({ codec: 'opus', sampleRate: RATE, numberOfChannels: 1 });
      this.decoders.set(sender, d);
    }
    if (d.state === 'configured') d.decode(new EncodedAudioChunk({ type: 'key', timestamp: header.time * 1000, data: payload }));
  }

  forget(sender) {
    const d = this.decoders.get(sender);
    if (d) { try { d.close(); } catch (e) { /* closed */ } this.decoders.delete(sender); }
    if (this.playout) this.playout.port.postMessage({ forget: sender });
  }

  stats() { if (this.playout) this.playout.port.postMessage({ stats: true }); return this.lastStats || {}; }

  async stop() {
    clearInterval(this.statsTimer);
    if (this.capture) this.capture.port.postMessage('stop');
    if (this.stream) this.stream.getTracks().forEach((t) => t.stop());
    for (const d of this.decoders.values()) { try { d.close(); } catch (e) { /* closed */ } }
    this.decoders.clear();
    if (this.encoder) { try { this.encoder.close(); } catch (e) { /* closed */ } }
    if (this.ctx) await this.ctx.close();
    this.ctx = this.capture = this.playout = this.encoder = this.stream = null;
  }
}

// MicMeter shows the microphone level before joining, without encoding anything.
export async function micMeter(micId, onLevel) {
  const audio = { echoCancellation: true, noiseSuppression: true, autoGainControl: true };
  if (micId) audio.deviceId = { exact: micId };
  const stream = await navigator.mediaDevices.getUserMedia({ audio });
  const ctx = new AudioContext();
  const src = ctx.createMediaStreamSource(stream);
  const an = ctx.createAnalyser();
  an.fftSize = 1024;
  src.connect(an);
  const buf = new Float32Array(an.fftSize);
  let raf = 0;
  const tick = () => {
    an.getFloatTimeDomainData(buf);
    let s = 0;
    for (let i = 0; i < buf.length; i++) s += buf[i] * buf[i];
    onLevel(level(Math.sqrt(s / buf.length)));
    raf = requestAnimationFrame(tick);
  };
  tick();
  return () => { cancelAnimationFrame(raf); stream.getTracks().forEach((t) => t.stop()); ctx.close(); };
}
