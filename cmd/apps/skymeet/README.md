# skymeet

`skymeet` is the meeting app. A meeting lives on the visor that starts it.
Its link carries that visor's key, the room and a secret, so only someone
holding the link can ask to join, and the host never takes a hello whose
proof of the secret is wrong.

It runs the meeting itself: rooms, the waiting list, who is in, removing
and banning, ending, and coming back after a broken connection. And it
carries audio: each person's microphone is encoded as Opus in their own
browser, sealed end to end in the core under a room key the host makes,
and forwarded by the host's visor, which passes on the three loudest voices
and cannot open what it forwards. Video comes next. The plan is in
`skymeet/skymeet-playbook.md`.

## The page

Open `http://127.0.0.1:8020/` on the visor's machine, or the desk's ☰ meet
entry, which starts the app in the tab's visor and opens its page. Audio
needs WebCodecs: Chrome, Edge, Brave and Safari have it.

## Running it

Config generation lists it with auto start off. Start it with

```
skywire cli visor app start skymeet
```

It accepts control connections on port 86 and media connections on port 87,
over dmsg and skynet, and serves its page and local API on `127.0.0.1:8020`
(`--addr`, empty for none). The visor reaches the same API in process for
`skywire cli meet`.

## Access modes

| Mode | Who gets in at once | Everyone else |
|---|---|---|
| open | anyone with the link | |
| trusted, the default | the host's contacts and invited keys | waits for a host or co-host |
| restricted | invited keys | is refused |

Someone removed without a ban may ask again and waits. Someone banned is
refused. A participant whose connection breaks keeps their place for 30
seconds and comes back with the same number.

## CLI

```
skywire cli meet new --title "Weekly sync"          # start one, print its link
skywire cli meet join skymeet:sm1...                # join by link
skywire cli meet                                    # this visor's meeting and rooms
skywire cli meet roster                             # who is in, who waits
skywire cli meet admit 3                            # let participant 3 in
skywire cli meet remove 3 --ban                     # send them out for good
skywire cli meet end                                # end it for everyone
skywire cli meet mute                               # mute this visor's microphone, --off to unmute
skywire cli meet stats                              # what this visor forwarded and received
skywire cli meet bot <link> --count 5 --seconds 60  # synthetic speakers for load tests
```

`meet bot` runs in the CLI process. Each bot has its own key and dmsg client,
so the host sees separate people. Each speaks a tone as real Opus, and they
print the one-way delay from one bot to another through the host.

## Local API

JSON in and out, errors as `{"error": "..."}`.

| Method and path | Purpose |
|---|---|
| `GET /meet/state` | this visor's meeting, or none |
| `GET /meet/events` | server sent events: `state` after any change, `knock` when someone asks to join |
| `GET /meet/rooms` | the rooms this visor hosts |
| `POST /meet/rooms` | start a meeting and join it as host: `title`, `access`, `invited`, `name`, `muted` |
| `POST /meet/rooms/{room}/end` | end a hosted meeting for everyone |
| `POST /meet/join` | join by link: `link`, `name`, `companion`, `muted` |
| `POST /meet/leave` | leave |
| `GET /meet/roster` | who is in and who waits |
| `POST /meet/participants/{participant}/admit` | let someone in |
| `POST /meet/participants/{participant}/deny` | turn someone away |
| `POST /meet/participants/{participant}/remove` | send someone out, `ban` to refuse them from then on |
| `POST /meet/self` | this visor's own state: `muted` |
| `GET /meet/media` | the media bridge: a WebSocket, or the `skymeet-media` upgrade a desk page uses |
| `GET /meet/stats` | what the host forwarded and held back, and whether frames failed to open. With `?frames=1`, the last microphone frames sent and heard with their times, so two visors on one clock can measure the delay between them |

Every POST must be `Content-Type: application/json`. A page on another site
cannot send that without a preflight, which this API never answers. The
address also refuses a request named for any host but 127.0.0.1, localhost,
::1 or the desk's vnet, so a site that points its own name at 127.0.0.1 (DNS
rebinding) is refused too. Open the page by one of those names.
