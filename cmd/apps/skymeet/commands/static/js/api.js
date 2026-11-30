// The local API, appendix B of the playbook. Paths are relative so the page
// works at the app's own address and inside the desk at /vnet/<port>/.

async function call(method, path, body) {
  const init = { method, headers: {} };
  if (method === 'POST') {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body || {});
  }
  const res = await fetch(path, init);
  let data = null;
  try { data = await res.json(); } catch (e) { /* empty */ }
  if (!res.ok) throw new Error((data && data.error) || res.statusText || ('HTTP ' + res.status));
  return data;
}

export const api = {
  state: () => call('GET', 'meet/state'),
  rooms: () => call('GET', 'meet/rooms'),
  create: (o) => call('POST', 'meet/rooms', o),
  join: (o) => call('POST', 'meet/join', o),
  leave: () => call('POST', 'meet/leave'),
  end: (room) => call('POST', 'meet/rooms/' + encodeURIComponent(room) + '/end'),
  admit: (id) => call('POST', 'meet/participants/' + id + '/admit'),
  deny: (id) => call('POST', 'meet/participants/' + id + '/deny'),
  remove: (id, ban) => call('POST', 'meet/participants/' + id + '/remove', { ban: !!ban }),
  mute: (muted) => call('POST', 'meet/self', { muted }),
};

// events calls onState with each state and onKnock with each knock. Where the
// event stream cannot be held, as through some proxies, it polls instead.
export function events(onState, onKnock) {
  let es = null, timer = null, stopped = false;
  const poll = async () => {
    if (stopped) return;
    try { onState(await api.state()); } catch (e) { /* the app may be restarting */ }
    timer = setTimeout(poll, 2000);
  };
  try {
    es = new EventSource('meet/events');
    es.addEventListener('state', (e) => onState(JSON.parse(e.data)));
    es.addEventListener('knock', (e) => onKnock(JSON.parse(e.data)));
    es.onerror = () => {
      if (es.readyState === EventSource.CLOSED && !timer) poll();
    };
  } catch (e) {
    poll();
  }
  return () => { stopped = true; if (es) es.close(); clearTimeout(timer); };
}
