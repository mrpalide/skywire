# skymeet

`skymeet` is the meeting app. A meeting lives on the visor that starts it.
Its link carries that visor's key, the room and a secret, so only someone
holding the link can ask to join, and the host never takes a hello whose
proof of the secret is wrong.

This first version runs the meeting itself: rooms, the waiting list, who is
in, removing and banning, ending, and coming back after a broken
connection. Audio and video come next. The plan is in
`skymeet/skymeet-playbook.md`.

## Running it

Config generation lists it with auto start off. Start it with

```
skywire cli visor app start skymeet
```

It accepts control connections on port 86 over dmsg and skynet, and serves
its local API on `127.0.0.1:8020` (`--addr`, empty for none). The visor
reaches the same API in process for `skywire cli meet`.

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
```

## Local API

JSON in and out, errors as `{"error": "..."}`.

| Method and path | Purpose |
|---|---|
| `GET /meet/state` | this visor's meeting, or none |
| `GET /meet/events` | server sent events: `state` after any change, `knock` when someone asks to join |
| `GET /meet/rooms` | the rooms this visor hosts |
| `POST /meet/rooms` | start a meeting and join it as host: `title`, `access`, `invited`, `name` |
| `POST /meet/rooms/{room}/end` | end a hosted meeting for everyone |
| `POST /meet/join` | join by link: `link`, `name`, `companion` |
| `POST /meet/leave` | leave |
| `GET /meet/roster` | who is in and who waits |
| `POST /meet/participants/{participant}/admit` | let someone in |
| `POST /meet/participants/{participant}/deny` | turn someone away |
| `POST /meet/participants/{participant}/remove` | send someone out, `ban` to refuse them from then on |
