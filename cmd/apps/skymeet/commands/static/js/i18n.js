// Words for the UI. English is the source; M4 adds es, de, pt and zh.
// People's own words, names and links, are never looked up.

const en = {
  'app.name': 'SkyMeet',
  'home.tagline': 'Meetings on your own visor, joined by link. Encrypted end to end.',
  'home.new': 'New meeting',
  'home.link': 'Enter a meeting link',
  'home.join': 'Join',
  'home.offline': 'SkyMeet is not reachable. Check that the app runs on this visor.',
  'pre.new': 'Start a meeting',
  'pre.join': 'Join a meeting',
  'pre.name': 'Your name',
  'pre.mic': 'Microphone',
  'pre.speaker': 'Speaker',
  'pre.default': 'Default',
  'pre.start': 'Start meeting',
  'pre.joinNow': 'Join now',
  'pre.back': 'Back',
  'pre.micBlocked': 'The microphone is blocked. Allow it in the browser\'s site settings, then try again.',
  'pre.noAudio': 'This browser cannot encode audio, so you can listen but not speak. Chrome, Edge, Brave and Safari can.',
  'pre.audioOnly': 'Audio only for now. Video comes next.',
  'wait.title': 'Asking to join',
  'wait.body': 'The host will let you in.',
  'wait.position': 'Place in line: {n}',
  'wait.reconnecting': 'Reconnecting to the host…',
  'wait.cancel': 'Cancel',
  'room.encrypted': 'End to end encrypted',
  'room.copy': 'Copy link',
  'room.copied': 'Link copied',
  'room.mic': 'Microphone',
  'room.leave': 'Leave',
  'room.people': 'People',
  'room.you': '(you)',
  'room.host': 'Host',
  'room.cohost': 'Co-host',
  'room.muted': 'Muted',
  'room.away': 'Reconnecting',
  'room.audio': 'Turn on audio',
  'room.audioOff': 'Sound is off until you click.',
  'room.noMedia': 'Connecting audio…',
  'people.waiting': 'Waiting',
  'people.in': 'In the meeting',
  'people.admit': 'Admit',
  'people.deny': 'Deny',
  'people.admitAll': 'Admit all',
  'people.remove': 'Remove',
  'people.block': 'Also block from rejoining',
  'knock.asks': '{name} asks to join',
  'knock.view': 'View',
  'leave.title': 'Leave the meeting?',
  'leave.justMe': 'Leave meeting',
  'leave.everyone': 'End meeting for everyone',
  'leave.stay': 'Stay',
  'after.left': 'You left the meeting.',
  'after.rejoin': 'Rejoin',
  'after.home': 'Back to home',
};

const dicts = { en };
let dict = en;

export function lang(code) { dict = dicts[code] || en; }

// t returns the words for key, with {name} style parts filled from vars.
export function t(key, vars) {
  let s = dict[key] || en[key] || key;
  if (vars) for (const k of Object.keys(vars)) s = s.replace('{' + k + '}', vars[k]);
  return s;
}

// i18nApply fills every element that carries data-i18n, and placeholders.
export function i18nApply(root = document) {
  for (const el of root.querySelectorAll('[data-i18n]')) el.textContent = t(el.dataset.i18n);
  for (const el of root.querySelectorAll('[data-i18n-placeholder]')) el.placeholder = t(el.dataset.i18nPlaceholder);
  for (const el of root.querySelectorAll('[data-i18n-title]')) { el.title = t(el.dataset.i18nTitle); el.setAttribute('aria-label', el.title); }
}
