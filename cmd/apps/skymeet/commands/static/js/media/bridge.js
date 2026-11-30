// The media bridge to this visor's SkyMeet core. A page on the app's own
// address uses a WebSocket. A page inside the desk reaches the in-tab visor
// over the desk's vnet stream with the raw upgrade, as no WebSocket goes there.
import { RawFramer, rawFrame } from './wire.js';

// deskPort is the vnet port when this page is served by the desk, else 0.
export function deskPort() {
  const m = location.pathname.match(/\/vnet\/(\d+)\//);
  if (!m) return 0;
  try { return parent !== window && parent.vnet ? Number(m[1]) : 0; } catch (e) { return 0; }
}

// bridgeOpen connects and calls onMessage(Uint8Array) for each message.
// It resolves to {send(Uint8Array), close()} and calls onClose once.
export function bridgeOpen(onMessage, onClose) {
  const port = deskPort();
  return port ? vnetBridge(port, onMessage, onClose) : webSocketBridge(onMessage, onClose);
}

function webSocketBridge(onMessage, onClose) {
  return new Promise((resolve, reject) => {
    const url = new URL('meet/media', location.href);
    url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(url);
    ws.binaryType = 'arraybuffer';
    let open = false;
    ws.onopen = () => {
      open = true;
      resolve({ send: (m) => { if (ws.readyState === 1) ws.send(m); }, close: () => ws.close() });
    };
    ws.onmessage = (e) => onMessage(new Uint8Array(e.data));
    ws.onerror = () => { if (!open) reject(new Error('the media bridge did not open')); };
    ws.onclose = () => { if (open) onClose(); };
  });
}

function vnetBridge(port, onMessage, onClose) {
  return new Promise((resolve, reject) => {
    const v = parent.vnet;
    const id = v.dial(port, 'skymeet-media');
    if (id < 0) return reject(new Error('the desk has no SkyMeet on vnet port ' + port));
    const req = 'GET /meet/media HTTP/1.1\r\nHost: vnet\r\nUpgrade: skymeet-media\r\nConnection: Upgrade\r\n\r\n';
    v.send(id, 'a', new TextEncoder().encode(req));
    const framer = new RawFramer();
    let head = new Uint8Array(0), upgraded = false, closed = false;
    const finish = () => { if (!closed) { closed = true; try { v.close(id, 'a'); } catch (e) { /* gone */ } if (upgraded) onClose(); } };
    const api = { send: (m) => { if (!closed && !v.send(id, 'a', rawFrame(m))) finish(); }, close: finish };
    function take(b) {
      if (!upgraded) {
        const n = new Uint8Array(head.length + b.length); n.set(head); n.set(b, head.length); head = n;
        const s = new TextDecoder().decode(head), end = s.indexOf('\r\n\r\n');
        if (end < 0) return;
        if (!/^HTTP\/1\.1 101/.test(s)) { finish(); return reject(new Error('the media bridge refused: ' + s.split('\r\n')[0])); }
        upgraded = true;
        resolve(api);
        b = head.slice(new TextEncoder().encode(s.slice(0, end + 4)).length);
      }
      for (const m of framer.push(b)) onMessage(m);
    }
    (function pump() {
      if (closed) return;
      let b;
      while ((b = v.recv(id, 'a'))) take(b);
      if (v.eof(id, 'a')) { if (!upgraded) reject(new Error('the media bridge closed')); finish(); return; }
      v.onReadable(id, 'a', pump);
    })();
  });
}
