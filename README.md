# spotify

A small Go library and `spot` CLI that play Spotify tracks on Sonos (or any
other Spotify Connect device) via the Spotify Web API. Designed for an agent
harness running on a headless Linux VM.

Three ways to use it:

- **Library** — `import "github.com/jefflaplante/spot"` and call
  `spot.Play(ctx, query, room)` from Go code.
- **CLI** — `spot play "bonobo migration" "Living Room"` from a shell or
  subprocess.
- **Claude Code skill** — natural-language control from inside Claude
  Code (e.g. "play Bonobo in the parlor"). See [`skills/`](skills/).

Sonos appears to Spotify as a Connect device once you've linked your Spotify
account in the Sonos app, so this driver doesn't stream audio itself — it
just tells Spotify which device to play on.

## Prerequisites

- **Spotify Premium account.** Player endpoints reject Free accounts.
- **Sonos linked to Spotify** in the Sonos app (Settings → Services & Voice
  → Add a Service → Spotify).
- **Go 1.22+** on the Linux host.
- A browser somewhere — even on a different machine — to complete the
  one-time OAuth consent. After that, the VM can run fully headless.

## Setup

### 1. Create a Spotify app

1. Sign in at <https://developer.spotify.com/dashboard> and click
   **Create app**.
2. Name and description: anything.
3. **Redirect URI:** `http://127.0.0.1:8888/callback` — exactly this
   string. Spotify deprecated `localhost` and bare `http://` URLs in 2025;
   `127.0.0.1` over `http` is still allowed for development.
4. APIs to use: **Web API**.
5. Save and note the **Client ID** and **Client secret**.

### 2. Build and install

```bash
git clone https://github.com/jefflaplante/spot.git
cd spot
make install        # or: make build  →  ./spot
```

`make install` builds `spot` and copies it to `~/.local/bin/spot`
(`PREFIX := $(HOME)/.local`, as the other tools in this family do; no
sudo). Put `~/.local/bin` on `PATH` if it is not there. To install
somewhere else: `make install PREFIX=/some/where`. `make uninstall`
removes it, `make build` leaves `./spot` in the repo root, and `make help`
lists the targets.

### 3. One-time OAuth

The agent needs a refresh token, which takes one sign-in in a browser.
After that the token is kept in `~/.config/spot/token.json` (see
[Where spot keeps its files](#where-spot-keeps-its-files)) and renewed
without you.

Set the credentials and run `auth`:

```bash
export SPOTIFY_ID=<your client id>
export SPOTIFY_SECRET=<your client secret>
spot auth
```

On a machine with a browser, spot listens on the redirect address
(`127.0.0.1:8888` unless `SPOTIFY_REDIRECT_URI` says otherwise) and prints
an address to open. Sign in, and the browser says "Signed in. You can
close this tab."

#### On a server with no browser

Over SSH, or on a Linux machine with no display, `spot auth` does not
listen. It prints the address and waits for you to paste one back:

1. Open the printed address in a browser on any device and sign in.
2. The browser then goes to an address that starts with
   `http://127.0.0.1:8888/callback?code=` and shows a page that cannot be
   loaded. That is expected: nothing listens there.
3. Copy that whole address from the address bar, paste it into the
   waiting `spot auth` and press Enter.

`spot auth --paste` does this on any machine.

The other way is an SSH tunnel, so the browser's last step reaches the
server. On the computer with the browser:

```bash
ssh -L 8888:127.0.0.1:8888 <server>
```

Leave that open. On the server run `spot auth --listen` and open the
address it prints in the browser on your computer. The port is the one in
the redirect address; `spot auth --help` prints the command with the port
your setup uses.

Either way spot ends with `Signed in as: <your name>`. Treat the token
file like a credential: anyone with it and your client secret can control
your Spotify playback. `spot auth status` shows where the file is and
whether it still works.

### 4. Verify Sonos is reachable

Open the Sonos or Spotify app and start any track on a Sonos zone — this
"wakes" the speaker as a Spotify Connect device. Then:

```bash
spot play "test" "Living Room"
```

Replace `Living Room` with any case-insensitive substring of one of your
zone names.

## Commands

The CLI exits `0` on success, `1` on error, and respects `SIGINT`/`SIGTERM`
for clean shutdown when killed by a harness. Every command targeting a
Sonos zone matches the zone name as a case-insensitive substring, so
`Parlor`, `parlor`, and `parl` all match a zone named "Parlor".

Every command also accepts a global `--json` flag that emits a
machine-readable JSON document instead of the human-readable table or
single-line summary. Useful for piping into `jq` or wiring into a
harness.

### Authentication

#### `spot auth`

The one-time sign-in. Reads `SPOTIFY_ID` and `SPOTIFY_SECRET` from the
environment, prints the Spotify address to open, and writes the token to
`~/.config/spot/token.json` (or `SPOTIFY_TOKEN_PATH`).

```bash
spot auth            # chooses: paste over SSH or with no display, else listen
spot auth --paste    # paste back the address the browser ends on
spot auth --listen   # listen on the redirect address's port
```

After this runs once, every other command works without you. See
[§ 3. One-time OAuth](#3-one-time-oauth) for a server with no browser.

#### `spot auth status`

Where spot's three files are and why (default, set by a variable, or
copied from an older place), whether the token is there, when it runs
out, and whether Spotify renews it. It asks for a new access token now and
saves it, and exits `1` when the sign-in does not work.

```bash
spot auth status
# token    /home/agent/.config/spot/token.json
#          default; there
# config   /home/agent/.config/spot/config.json
#          default; not there
# database /home/agent/.local/share/spot/spot.db
#          copied from /var/lib/conduit/plugins/spot/spot.db; there
#
# expires:   2026-12-16 15:04 PST (in 1h0m0s)
# refresh:   works
```

### Discovery and introspection

#### `spot devices`

List the playback devices currently visible to Spotify (i.e. Spotify
Connect endpoints registered to your account). Includes Echo, modern
Sonos with current firmware, phones running the Spotify app, etc.

```bash
spot devices
# NAME    TYPE        ACTIVE  RESTRICTED  ID
# iPhone  Smartphone  false   false       e9c38024…
# Office  Speaker     true    false       b6acd95b-…_amzn_1
```

#### `spot zones`

List Sonos zones discovered on the LAN via SSDP, with the IP of each
zone's coordinator.

```bash
spot zones
# ZONE         COORDINATOR
# Parlor       192.0.2.42
# Living Room  192.0.2.43
```

Set `SONOS_HOST=<ip>` to skip SSDP if multicast is blocked on your network.

#### `spot diag <zone>`

Print the Spotify SMAPI service registration that the Sonos zone reports
(sid, type, sn). Useful for debugging "UPnP error 800" if Sonos refuses a
playback request.

```bash
spot diag Parlor
# zone:        Parlor
# coordinator: 192.0.2.42
# sid:         12
# type:        57863
# sn:          1  (override with SONOS_SN env var)
```

#### `spot probe <zone>`

Dump the raw `TrackURI` and `TrackMetaData` (DIDL-Lite) of whatever the
zone is currently playing. Useful for capturing the URI/metadata format
Sonos itself uses, e.g. when adding support for a new content type.

```bash
spot probe Parlor
```

#### `spot now <zone>`

Show what's playing on a Sonos zone — title, artist, album, position, and
state (`playing`, `paused`, `stopped`, `transitioning`). For Spotify
tracks, missing fields are looked up via the Spotify Web API since Sonos
strips DIDL metadata for SMAPI items.

```bash
spot now Parlor
# Parlor (playing)
#   Subtronics — Itchy Scratchy
#   album: Itchy Scratchy
#   01:23 / 03:13
```

### Personalization (read-only)

These commands read your Spotify account and don't mutate anything.
All of them honour the global `--json` flag for machine-readable output.

#### `spot top tracks [short|medium|long] [--limit N]`

List your top tracks for the given Spotify time range (default `medium`,
~6 months). `short` ≈ last 4 weeks, `long` ≈ several years.

| Flag       | Default | Meaning                                       |
|------------|---------|-----------------------------------------------|
| `--limit`  | `20`    | Number of tracks to return (Spotify max 50).  |

```bash
spot top tracks
spot top tracks short --limit 10
# RANK  ARTIST       TITLE              POP
# 1     Subtronics   Itchy Scratchy     63
# …
```

#### `spot top artists [short|medium|long] [--limit N]`

Same as above, but artists. Output includes Spotify's genre tags, which
`mix`/`rabbithole`/`fresh` lean on.

| Flag       | Default | Meaning                                        |
|------------|---------|------------------------------------------------|
| `--limit`  | `20`    | Number of artists to return (Spotify max 50).  |

```bash
spot top artists long --limit 5
```

#### `spot recent [--since DURATION] [--limit N]`

List recently-played tracks. Spotify only remembers the **last fifty**
plays — there is no way to fetch more from the Web API. `--since`
filters that list to plays within the given Go duration (e.g. `24h`,
`168h`).

| Flag      | Default | Meaning                                                            |
|-----------|---------|--------------------------------------------------------------------|
| `--since` |         | Drop plays older than this duration (`24h`, `168h`, `30m`).        |
| `--limit` | `50`    | Max items to fetch from Spotify before `--since` filtering (≤ 50). |

```bash
spot recent --since 24h
# WHEN                  ARTIST       TITLE
# 2026-05-05T08:14:02Z  Subtronics   Itchy Scratchy
# …
```

#### `spot liked [--limit N]`

List your saved (liked) tracks. Paginates transparently — `--limit`
above 50 fetches as many pages as needed.

```bash
spot liked --limit 200
```

#### `spot follows`

List every artist the current user follows. Walks all pages.

```bash
spot follows
# NAME         POP  GENRES
# Bonobo       72   downtempo, electronica, trip hop
# …
```

#### `spot playlists`

List playlists you own or follow. Walks all pages.

```bash
spot playlists
# NAME            OWNER  TRACKS  PUBLIC
# Mowing music    you    42      false
# …
```

### Library mutation

State-changing operations against your Spotify account. Each one also
records an event in the local memory layer (see [Memory](#memory)).

#### `spot like [<query>|--current <zone>]`

Save a track to your Liked Songs (`PUT /v1/me/tracks`). With a
`<query>` (free-text or `spotify:track:…` URI), the top hit is liked.
With `--current <zone>`, whatever's playing on the named Sonos zone
gets liked instead — handy for "save what I'm hearing right now".

| Flag         | Default | Meaning                                                          |
|--------------|---------|------------------------------------------------------------------|
| `--current`  |         | Like the track currently playing on this Sonos zone.             |

```bash
spot like "subtronics phaze 2"
spot like --current Parlor
```

#### `spot unlike [<query>|--current <zone>]`

Inverse of `like` — removes the resolved track from your Liked Songs
(`DELETE /v1/me/tracks`).

```bash
spot unlike --current Parlor
```

#### `spot follow <artist>`

Resolve `<artist>` (free-text or `spotify:artist:…` URI) and follow them
(`PUT /v1/me/following?type=artist`).

```bash
spot follow "bonobo"
```

#### `spot unfollow <artist>`

Inverse of `follow`.

```bash
spot unfollow "some artist I no longer care about"
```

#### `spot playlist new <name> [--description] [--public]`

Create a new playlist owned by the current user. Private by default.

| Flag            | Default | Meaning                                       |
|-----------------|---------|-----------------------------------------------|
| `--description` | `""`    | Free-text description.                        |
| `--public`      | `false` | Make the playlist public.                     |

```bash
spot playlist new "Mowing music"
spot playlist new "Friday late" --description "after 11pm only" --public
```

#### `spot playlist add <playlist> <query>`

Match `<playlist>` by case-insensitive substring against your playlists,
resolve `<query>` to a track, and add it. Errors if zero or more than one
playlist match.

```bash
spot playlist add "mowing" "bonobo migration"
```

#### `spot playlist remove <playlist> <query>`

Inverse of `playlist add`.

```bash
spot playlist remove "mowing" "that one track I don't like anymore"
```

### Memory

`spot` keeps a small SQLite database (`spot.db`) next to its OAuth
cache. Every state-mutating command logs an event there, and `now`/
`queue` calls produce `observe` events as a side effect — together
they form a queryable local history that the discovery commands also
read from. See [Privacy](#privacy) for what's stored and how to clear
it.

#### `spot feedback love|hate|skip-forever <query>|--current <zone> [--note]`

Record a verdict on a track. `love` boosts a track in `daily`; `hate`
and `skip-forever` exclude a track from `mix` and `daily`. The resolved
track is also cached so future `history` rows show artist/title.

| Flag        | Default | Meaning                                                    |
|-------------|---------|------------------------------------------------------------|
| `--current` | `false` | Apply the verdict to the zone's currently-playing track.   |
| `--zone`    |         | Sonos zone name (required with `--current`).               |
| `--note`    | `""`    | Free-text note attached to the feedback event.             |

```bash
spot feedback love "bonobo migration"
spot feedback skip-forever --current --zone Parlor --note "wife hates it"
```

#### `spot mark <note>`

Annotate the currently-playing track with a free-text note. With no
`--zone`, picks the first zone in the household reporting `PLAYING`; if
nothing's playing, errors out.

| Flag     | Default | Meaning                                                  |
|----------|---------|----------------------------------------------------------|
| `--zone` |         | Sonos zone (default: first zone reporting `PLAYING`).    |

```bash
spot mark "perfect for the drive home"
spot mark --zone Parlor "what is this synth"
```

#### `spot history [--zone --since --artist --kind --limit]`

Print rows from the events table joined to the cached track metadata.
Newest first.

| Flag       | Default | Meaning                                                               |
|------------|---------|-----------------------------------------------------------------------|
| `--zone`   |         | Filter by Sonos zone name.                                            |
| `--artist` |         | Substring match on cached artist name, or `spotify:artist:<id>`.      |
| `--kind`   |         | Filter by event kind (`play_started`, `observe`, `feedback`, `note`). |
| `--since`  | `24h`   | Go duration window relative to now.                                   |
| `--limit`  | `50`    | Max rows.                                                             |

```bash
spot history --since 168h --kind play_started
spot history --artist "subtronics"
```

#### `spot stats [--top N --recent --skipped]`

Aggregate the events table. Modes are mutually exclusive; default is
`--top 10`.

| Flag        | Default | Meaning                                                                     |
|-------------|---------|-----------------------------------------------------------------------------|
| `--top`     | `10`    | Top-N most-played tracks and artists from `play_started` events (all time). |
| `--recent`  | `false` | Same as `--top` but limited to the last 7 days.                             |
| `--skipped` | `false` | Tracks with the most `skip` events in the last 7 days.                      |

```bash
spot stats --top 10
spot stats --skipped
```

### Discovery and recommendations

Curated track lists built from your Spotify history, your followed
artists, and the local memory layer. Every command supports `--zone Y`
to queue the result on a Sonos zone (omit to just print) and
`--explain` to print the algorithmic reasoning before the list.

#### `spot mix [--length N] [--seed <q>] [--exclude-recent DAYS] [--zone Y] [--explain]`

Curated mix from your medium-term top tracks (or, with `--seed`, the
seed track plus its primary artist's top tracks), filtered against
local feedback (`hate`/`skip-forever` verdicts drop tracks) and recent
plays. Truncated to `--length`.

| Flag               | Default | Meaning                                                          |
|--------------------|---------|------------------------------------------------------------------|
| `--length`         | `20`    | Number of tracks in the mix.                                     |
| `--seed`           |         | Anchor mix to this track or artist (URI or query).               |
| `--exclude-recent` | `7`     | Drop tracks played in the last N days (`0` disables).            |
| `--zone`           |         | Queue the result on this Sonos zone via UPnP.                    |
| `--explain`        | `false` | Print the pool / dropped / kept counts before the track list.    |

```bash
spot mix --zone Parlor
spot mix --seed "bonobo" --length 30 --explain
```

#### `spot daily [--zone Y] [--length N] [--explain]`

Spotify-Daily replacement: long-term top tracks the user has not played
in the last 30 days, with local feedback applied. `love` verdicts boost
to the front; `hate`/`skip-forever` drop entirely.

| Flag        | Default | Meaning                                          |
|-------------|---------|--------------------------------------------------|
| `--length`  | `20`    | Max number of tracks to return.                  |
| `--zone`    |         | Queue the result on this Sonos zone.             |
| `--explain` | `false` | Print the algorithmic reasoning before the list. |

```bash
spot daily --zone Parlor
spot daily --explain --length 30
```

#### `spot fresh [--days 30] [--zone Y] [--all-tracks] [--explain]`

Recent releases from artists you follow. Walks each followed artist's
albums and lists those released within the last `--days`. By default
each fresh album contributes only its first track; `--all-tracks`
surfaces every track on each album.

| Flag           | Default | Meaning                                          |
|----------------|---------|--------------------------------------------------|
| `--days`       | `30`    | Lookback window in days (must be positive).      |
| `--zone`       |         | Queue the result on this Sonos zone.             |
| `--all-tracks` | `false` | Include every track per album, not just the first. |
| `--explain`    | `false` | Print the algorithmic reasoning before the list. |

```bash
spot fresh --days 60
spot fresh --zone Parlor --all-tracks
```

#### `spot deeper <artist> [--zone Y] [--per-album N] [--explain]`

Surface deep cuts from a single artist: walk their full-length albums
in chronological order (oldest first) and pick 1–2 tracks from each,
**skipping the artist's top 10 "greatest hits"** so you get the deeper
material instead. Singles, compilations, and appears-on records are
filtered out.

`<artist>` may be free-text (`"radiohead"`) or a Spotify artist URI.

| Flag          | Default | Meaning                                                       |
|---------------|---------|---------------------------------------------------------------|
| `--per-album` | `1`     | Tracks to surface per album (`1` or `2` keeps the queue tight). |
| `--zone`      |         | Queue the result on this Sonos zone.                          |
| `--explain`   | `false` | Print the catalog walk before the track list.                 |

```bash
spot deeper "radiohead"
spot deeper "spotify:artist:4Z8W4fKeB5YxbusRsdQVPb" --per-album 2 --zone Parlor
```

#### `spot rabbithole [--seed <q>] [--length N] [--zone Y] [--explain]`

Walk from a seed artist through genre overlap with your top artists.
Substitute for Spotify's deprecated related-artists endpoint: read the
seed's genre tags, score your medium- and long-term top artists by how
many of those genres they share, take the top eight, and pull a couple
of top tracks from each.

| Flag        | Default                          | Meaning                                                          |
|-------------|----------------------------------|------------------------------------------------------------------|
| `--seed`    | your top short-term artist       | Seed artist (free-text query or `spotify:artist:<id>`).          |
| `--length`  | `20`                             | Max number of tracks to return.                                  |
| `--zone`    |                                  | Queue the result on this Sonos zone.                             |
| `--explain` | `false`                          | Print the artist-by-artist walk before the track list.           |

```bash
spot rabbithole --seed "bonobo" --zone Parlor
spot rabbithole --explain
```

### Playback

#### `spot play <query> <zone> [-v connect|sonos] [-c] [-s]`

Search Spotify for `<query>` and start playback on `<zone>`.

`<query>` may be free-text (`"bonobo migration"`), Spotify search syntax
(`'artist:Subtronics track:"Itchy Scratchy"'`), or a Spotify URI
(`"spotify:track:4cOdK2wGLETKBW3PvgPWqT"`). Top hit wins.

| Flag           | Default   | Meaning                                                                                          |
|----------------|-----------|--------------------------------------------------------------------------------------------------|
| `-v`, `--via`  | `connect` | Playback transport. `connect` uses the Spotify Web API; `sonos` uses UPnP directly to the zone.  |
| `-c`, `--continue` | off   | After the seed track, queue the artist's top tracks (~10 more) so the music keeps playing.       |
| `-s`, `--shuffle`  | off   | With `-c`, broaden the candidate pool with a random sample of the artist's album cuts and shuffle. Repeated invocations produce different track sets. The seed track still plays first. |

```bash
spot play "bonobo migration" "Living Room"               # via Spotify Connect
spot play -v sonos "subtronics drums" Parlor             # via Sonos UPnP
spot play -c -v sonos "armin van buuren" Parlor          # seed + 10 more, on Sonos
spot play -c -s -v sonos "underworld" Parlor             # different tracks each time
spot play "spotify:track:4cOdK2wGLETKBW3PvgPWqT" Kitchen # exact URI
```

`connect` works for any device that appears in `spot devices`. `sonos`
works for any Sonos zone, including older speakers (Play:1, Play:3, One
SL) that don't register as Spotify Connect devices — see
[Gotchas](#gotchas).

#### `spot pause <zone>`

Pause playback on a Sonos zone.

#### `spot resume <zone>`

Resume playback from the current position.

#### `spot stop <zone>`

Stop playback. Unlike pause, this resets position to the start of the
current track.

#### `spot next <zone>` (alias: `spot skip`)

Advance to the next track in the zone's queue. Only meaningful when a
queue is loaded — e.g. after `spot play -c …` or playback started from
the Sonos app. Single-track playback (without `-c`) has nothing to
advance to.

```bash
spot next Parlor
spot skip Parlor   # same thing
```

#### `spot shuffle <zone> [off]`

Toggle the zone's Sonos shuffle mode. Default arg turns shuffle **on**
(`SHUFFLE_NOREPEAT`); pass `off` to restore sequential playback. The
queue's stored order isn't physically changed — Sonos just plays items
in random order while shuffle is on.

```bash
spot shuffle Parlor          # turn shuffle on
spot shuffle Parlor off      # turn it off
```

For *content-level* entropy (different tracks each time you ask for an
artist), use the `-s` flag on `spot play` — see that command.

### Queue

#### `spot enqueue <query> <zone>`

Append a track to a Sonos zone's playback queue. Resolves the query the
same way `play` does. Does not change transport state — if the zone
isn't already playing from its queue, start it with `spot play -v sonos
-c …` first, then `enqueue` adds to the same queue.

```bash
spot enqueue "subtronics phaze 2" Parlor
# Parlor: queued at position 11 (queue now has 11 tracks)
```

#### `spot queue <zone> [--raw]`

Show the playback queue and the current position.

```bash
spot queue Parlor
# Parlor — 10 tracks, playing 3
#     1  Armin van Buuren — Blah Blah Blah
#     2  Armin van Buuren — In and Out of Love
#  >  3  Armin van Buuren — This Is What It Feels Like
#     …
```

`--raw` prints the unparsed DIDL-Lite XML returned by Sonos's
`Browse Q:0` — handy for debugging metadata issues.

### Volume

#### `spot vol <zone> [up|down|<level>] [step]`

Show or change the volume of a Sonos zone (`0`–`100`). With no extra args,
prints the current level. Any change prints the resulting clamped value.

```bash
spot vol Parlor          # show
spot vol Parlor up       # +5
spot vol Parlor up 10    # +10
spot vol Parlor down     # -5
spot vol Parlor down 10  # -10
spot vol Parlor 50       # absolute
```

`up`/`down` are used instead of `+5`/`-5` so the leading dash isn't
parsed as a flag.

## Library

```go
import (
    "context"

    "github.com/jefflaplante/spot"
)

func playSomething(ctx context.Context) error {
    return spot.Play(ctx, "bonobo migration", "Living Room")
}
```

The package lazy-initialises a singleton client on the first `Play` call,
so `Play` is safe to call from multiple goroutines without explicit setup.

## Configuration

Credentials and overrides are environment variables.

| Variable               | Required | Default                              | Notes                                                         |
|------------------------|----------|--------------------------------------|---------------------------------------------------------------|
| `SPOTIFY_ID`           | yes      |                                      | Client ID from the Spotify dashboard.                         |
| `SPOTIFY_SECRET`       | yes      |                                      | Client secret from the Spotify dashboard.                     |
| `SPOTIFY_REDIRECT_URI` | no       | `http://127.0.0.1:8888/callback`     | Must match the URI registered on the app exactly. `spot auth --listen` listens on its port. |
| `SPOTIFY_TOKEN_PATH`   | no       | `~/.config/spot/token.json`          | The sign-in. Mode `0600`.                                     |
| `SPOT_CONFIG`          | no       | `~/.config/spot/config.json`         | The agent's limits. See [What the agent may do](#what-the-agent-may-do). |
| `SPOT_DB_PATH`         | no       | `~/.local/share/spot/spot.db`        | History, drafts and the plugin's state. Mode `0600`. See [Privacy](#privacy). |
| `SONOS_HOST`           | no       |                                      | A Sonos speaker to ask first for the household (one that stays on). If it does not answer within 1.5 s, spot tries the speaker that answered last, then an SSDP search. |
| `SONOS_SN`             | no       | `1`                                  | Spotify "service number" in Sonos. Try `2` or `3` if playback fails on the Sonos path. |
| `SPOT_HOUSE_DIR`       | no       |                                      | An absolute directory shared by the spots of a household. See [For the rest of the household](#for-the-rest-of-the-household). |

### Where spot keeps its files

spot has one home, whoever starts it: you in a shell, a Conduit gateway,
a systemd unit. So the command line and the plugin share one sign-in, one
history and one set of limits.

| File | What | Mode |
|------|------|------|
| `~/.config/spot/token.json` | the Spotify sign-in | `0600`, directory `0700` |
| `~/.config/spot/config.json` | the agent's limits | |
| `~/.local/share/spot/spot.db` | history, drafts, the plugin's state | `0600`, directory `0700` |

`XDG_CONFIG_HOME` and `XDG_DATA_HOME` move the two directories.
`SPOTIFY_TOKEN_PATH`, `SPOT_CONFIG` and `SPOT_DB_PATH` each put one file
somewhere else and always win. Since the home follows the user, run the
plugin and your own commands as the same user (or point both at the same
files with the three variables).

Older versions kept the files elsewhere: in the working directory
(`.spotify-cache`, `spot.json`, `spot.db`), or in the directory a Conduit
gateway gave the plugin (`CONDUIT_PLUGIN_DATA`). That directory no longer
decides anything. The first run that finds a file missing at the new
place copies it from the plugin's directory, or else from the working
directory when a `.spotify-cache` is there. It copies, never moves and
never overwrites, says so once on stderr, and leaves the old files where
they were; delete them when you are satisfied. `spot auth status` shows
where each file is and where it came from.

`spot paths` (add `--json` for a script) is the check that the command
line and the plugin use the same files. It shows the token, config file
and database a run would use, what chose each (a variable or the
default), the variables consulted (a secret only as set or not), and any
older place that still holds spot's files, with a warning. Unlike every
other command it copies nothing: a file the next command would copy from
an older place is named as such. The plugin answers for itself:

```bash
spot paths                         # what a command typed here would use
conduit plugins call spot paths    # what the plugin uses
```

Back these files up yourself: they are outside what `conduit backup`
carries.

### Example systemd unit

```ini
[Unit]
Description=Spotify agent harness
After=network-online.target

[Service]
Environment=SPOTIFY_ID=...
Environment=SPOTIFY_SECRET=...
# The token, config and database are in the home of User (see
# "Where spot keeps its files"); sign in once as that user.
ExecStart=/home/agent/.local/bin/spot play "lofi beats" "Office"
User=agent

[Install]
WantedBy=multi-user.target
```

For real harness use, the agent process will call `spot` (or the library)
on demand; the unit above just illustrates env wiring.

## Privacy

`spot` keeps a small SQLite database on disk so that `history`, `stats`,
and the discovery commands (`mix`, `daily`, …) have something to read.
This section covers exactly what it stores and how to get rid of it.

### What `spot.db` records

- **Mutating commands.** Every `play`, `enqueue`, `pause`, `resume`,
  `next`, `stop`, `like`, `unlike`, `follow`, `unfollow`, `playlist
  new`/`add`/`remove`, `feedback`, and `mark` writes a row to the
  `events` table with the kind, the resolved Spotify track or artist
  ID, the zone (when applicable), and a timestamp.
- **`observe` events.** `spot now` and `spot queue` emit an `observe`
  event each time they poll a zone. This is how `history` shows what
  Sonos was doing without requiring you to instrument the speakers.
- **Track-metadata cache.** A `tracks` table caches title, artist
  name, artist ID, album, and Spotify popularity for every track ID
  the CLI has touched. Entries refresh after 30 days. This lets
  `history` render artist/title for tracks you played weeks ago
  without re-hitting the Spotify API.
- **Feedback verdicts.** `love`, `hate`, and `skip-forever` are
  events; the discovery commands read them back to bias the output.
- **Free-text notes.** Anything you pass to `spot mark "<note>"` or
  `spot feedback --note "<note>"` lands verbatim in the event row's
  payload column.

### Where it lives

`SPOT_DB_PATH` if you set it; otherwise `~/.local/share/spot/spot.db`
(see [Where spot keeps its files](#where-spot-keeps-its-files)). The file
is `chmod`'d to `0600` and its directory to `0700` on first open.

### What it doesn't do

- The database **never leaves the machine.** There is no telemetry, no
  analytics endpoint, no upload to Spotify or anywhere else.
- Nothing in `spot.db` is sent to Spotify. Library mutation calls
  (`like`, `follow`, etc.) hit Spotify's API directly; the local
  event log is purely a side-effect for your own consumption.

### How to clear it

```bash
rm "${SPOT_DB_PATH:-${XDG_DATA_HOME:-$HOME/.local/share}/spot/spot.db}"
```

The next `spot` invocation re-creates an empty schema. Feedback
verdicts and the cached track metadata are gone too, so `mix` and
`daily` will start over without your "hate" / "love" history.

The cached `tracks` table holds artist names + album names. It's
useful for offline `history` lookups but worth knowing — anyone with
read access to `spot.db` can see every artist and album the CLI has
ever resolved on this machine.

## Gotchas

- **Sonos drops out of the device list when idle.** If `spot play`
  returns `no device matching "<room>"; visible: []` on the default
  Connect path, the speaker isn't registered with Spotify Connect.
  Use `spot play -v sonos ...` instead — that path goes through Sonos's
  native Spotify integration over UPnP and works on every Sonos speaker
  with Spotify linked, regardless of Connect registration.
- **Older Sonos hardware (Play:1, Play:3, One SL, Connect, Connect:Amp)
  never registers as a Spotify Connect device** — their firmware doesn't
  speak Connect. Always use `-v sonos` for these.
- **SSDP requires multicast.** Some VM/container networks block UDP
  multicast, so SSDP discovery returns nothing. Set `SONOS_HOST=<ip>` to
  the IP of any Sonos speaker on your LAN to skip discovery.
- **Look up devices by name each call**, not by cached ID. Sonos device
  IDs rotate.
- **Premium-only.** Player endpoints return `403` for Free accounts.
- **Rate limits.** Spotify returns `429` with a `Retry-After` header; the
  underlying client doesn't auto-retry. Don't poll `/me/player` more than
  ~once per second.
- **Refresh-token rotation.** The library writes refreshed tokens back to
  the token file on every refresh, so harness restarts after long
  uptimes don't fail. Don't symlink or bind-mount that file read-only.

## Project layout

```
.
├── cmd/spot/main.go      # Cobra CLI entry point (binary: spot)
├── cmd/spot/output.go    # --json envelope helper shared by every subcommand
├── play.go               # Spotify Web API path: Authenticate, Devices, Play,
│                         #   PlayOption / WithContinue, resolveTrack and
│                         #   batched lookups via /v1/tracks
├── sonos.go              # Sonos UPnP/SOAP path: SSDP discovery, ListSonosZones,
│                         #   PlayViaSonos, EnqueueViaSonos, ShowQueue,
│                         #   NowPlaying, Pause / Resume / Stop / Next,
│                         #   Volume / SetVolume, plus diagnostic helpers
├── personalization.go    # top / recent / liked / follows / playlists (read)
├── library.go            # like / follow / playlist new|add|remove (write)
├── memory.go             # feedback / mark / history / stats
├── events.go             # logEvent — instruments every mutating command
├── db.go / db_test.go    # SQLite scaffold + tracks cache
├── discovery.go          # fresh + helpers shared with the discovery commands
├── mix.go                # `spot mix`
├── daily.go              # `spot daily`
├── deeper.go             # `spot deeper`
├── rabbithole.go         # `spot rabbithole`
├── Makefile              # build / install / vet / fmt / tidy / clean
├── skills/                # Claude Code skill that wraps the CLI
│   ├── README.md
│   └── spot/SKILL.md
├── go.mod / go.sum
└── README.md
```

## Rooms, grouping and moving the music

The household is read from the speakers over UPnP, the way the Sonos app
sees it: rooms, the groups they are in, each room's volume, and what each
group plays. A stereo pair or a home theatre set is one room. A room is
named by its exact name in any case, or by a part of the name that fits
only one room.

```sh
spot rooms                                  # every room, what plays where, and the Spotify devices
spot rooms set --play-in Kitchen,Porch      # play in exactly these rooms; others of the group drop out
spot rooms move --to Den                    # carry on in other rooms; the queue never stops
spot rooms move --to "Pocket Phone"         # hand off to a phone or computer
spot rooms move --to Kitchen                # ...and back to the rooms
spot gvol Kitchen 30                        # volume of the whole group, keeping the rooms' balance
spot mute Den on
spot previous Kitchen
spot seek Kitchen 1:23
spot device "Desk Laptop" pause             # pause, resume, next, previous, volume <n>
```

`rooms set` and `rooms move` take `--from <room>` when more than one group
is playing. When the room holding the queue is dropped, the queue is
handed to the first room named, so the music does not restart.

A hand-off to or from a Spotify device starts the same track at the same
place with the rest of the queue behind it, and stops the source only
once the target is heard to play. If the target never starts, the source
keeps playing and the command says so. Two limits come from Spotify:

- A phone or computer can be moved to only while Spotify lists it, which
  it does while its Spotify app was active recently. `spot rooms` shows
  what is listed now.
- Moving from a device to the rooms carries the current track and up to
  the next 20 queued, which is all Spotify reports.

## Whole playlists, albums and drafts

```sh
spot playlist play "Saturday cooking" Kitchen
spot album "Slow Harbor" Den
spot playlist delete "Old mix" --yes
```

A playlist or album is first handed to the speaker as one container; if
the speaker refuses it, the tracks are queued one by one (up to 300).

A draft is a playlist in the making. It lives in `spot.db` with a reason
for every track, and nothing is written to Spotify until it is saved.
Saving again updates the same playlist.

```sh
spot draft new "Sunday slow" --why "For a slow morning" --reason "opens gently" "Tin Roof Morning"
spot draft add "Sunday slow" --reason "you played it twice this week" "Saltbox"
spot draft show "Sunday slow"
spot draft drop "Sunday slow" saltbox
spot draft play "Sunday slow" Kitchen       # play it before deciding
spot draft save "Sunday slow"               # now it is a private Spotify playlist
spot draft list
spot draft delete "Sunday slow"             # the saved playlist stays in Spotify
```

`spot now`, `spot queue` and `spot history` carry `image_url` (the cover)
and `duration_ms` in their `--json` output.

## What the agent may do

When spot runs as a plugin for an agent, the agent is held to limits kept
in spot's config file and enforced in the binary. Your own taps and
commands are never limited.

```json
{
  "agent": {
    "max_volume": 40,
    "quiet_start": "22:00",
    "quiet_end": "07:00",
    "timezone": "America/Los_Angeles",
    "rooms": []
  }
}
```

- The agent's volume is capped at `max_volume`.
- In quiet hours the agent makes nothing louder and starts nothing.
- `timezone` names where the quiet hours are, an IANA name like
  `America/Los_Angeles`. Without it quiet hours follow the host's clock;
  set it when the server runs in UTC on purpose. A name the zone
  database does not know breaks the config, and the agent is then
  allowed nothing the limits cover.
- The agent starts music only when you ask in a conversation, never on
  its own and never from a timer.
- `rooms` lists the rooms the agent may play in; empty means every room.
- A room that is already playing is not taken over without asking.
- A playlist is deleted only when you say yes in a conversation.

Pausing, skipping, turning down, queueing and making drafts are always
allowed. The file is `~/.config/spot/config.json`, or the path in
`SPOT_CONFIG`; without a
file the values above hold. A file that cannot be read lifts nothing: the
agent is then refused everything the limits cover. `spot limits` shows the
limits and what the agent did, was capped at, or was refused.

## Where music plays

A play that names no room goes to the first of these that gives an
answer:

1. the room or device you picked on the Music page in the last six
   hours and have not played on yet;
2. the group that is playing a track, else a phone or computer that is,
   else a paused group that still holds a track (a room on the
   television or a radio station does not count);
3. the room or device a play last started on or the music was last
   moved to;
4. `default_room` from the config file;
5. the only room, when there is one.

When none does, the play is refused with the rooms' names. `spot_play`,
`spot_queue` and every cover and search result on the Music page use
this, so a tap starts music without a room being chosen first.

The Music page says where that is ("Plays on Kitchen") on the Your music
tile and on Now playing when nothing plays. The button opens a sheet of
the rooms and the Spotify devices in reach; a tap on one picks it. Each
room of the Rooms tile has **Play here**, which does the same; on a
compact gateway (below) it is the room's small round speaker button.

To set the default room, either

- open that sheet, pick the room, and tap **Make <room> the default**,
  which writes `default_room` into the config file and leaves the rest
  of it as it is; or
- put it in `~/.config/spot/config.json` yourself:

  ```json
  {"default_room": "Kitchen"}
  ```

  beside `agent`, if the file has one.

The agent may pick a room for the next play (`spot_target`) where and
when it may start music: in a conversation with you, outside quiet
hours, in a room it is allowed. Only you can change the default.

## As a Conduit plugin

spot is also a plugin of a [Conduit](https://github.com/jefflaplante/conduit)
gateway (plugin protocol 1): `spot conduit manifest|call|view`. The agent
gets spot's commands as tools, and the gateway draws a Music page from
spot's views. The protocol is the shared
[plugin SDK](https://github.com/jefflaplante/aegis-plugin-sdk)'s: it
reads the request, checks the arguments against each tool's schema (an
argument a tool does not take is refused by name), refuses a tool to an
origin it is not for, and makes each scene fit the gateway that asked.
spot keeps its own tools, tiles, limits and the timer's pace.

```json
{
  "name": "spot",
  "path": "~/.local/bin/spot",
  "env": {"SPOTIFY_ID": "${SPOTIFY_ID}", "SPOTIFY_SECRET": "${SPOTIFY_SECRET}"},
  "timeout_seconds": 60,
  "tiles": ["now_compact", "now", "music", "find", "rooms", "next", "foryou", "recent", "limits"],
  "page": "Music",
  "home_tiles": ["now_compact"],
  "tick": {"tool": "tick", "every_seconds": 120}
}
```

`make install` puts the binary at that path. The plugin needs no
`private_data`: spot keeps its token, config and database in its own home
(`~/.config/spot` and `~/.local/share/spot` of the user the gateway runs
as; see [Where spot keeps its files](#where-spot-keeps-its-files)), the
same files `spot` uses from a shell. Sign in once as that user with
`spot auth`; on a server that is the paste or tunnel way in
[§ 3. One-time OAuth](#3-one-time-oauth).

A gateway that ran an older spot with `"private_data": true` holds the
token, config and database in the plugin's directory. Keep the setting
for the first run of the new version: it is how spot is told where that
directory is, and that run copies the three files to the new home (the
gateway's log shows a `spot: copied ...` line for each). After that the
setting can go.

`conduit backup` does not carry `~/.config/spot` or `~/.local/share/spot`.
Back them up yourself, or sign in again after a restore (history and
drafts are in `spot.db`).

- **Tools.** Reads: `now`, `rooms`, `find`, `search`, `history`, `stats`,
  `top`, `recent`, `playlists`, `mix`, `daily`, `fresh`, `deeper`,
  `rabbithole`, and `dismiss` (the For you tile's Dismiss button: puts
  away the note on why today's lists failed, until they fail for another
  reason).
  Writes: `play`, `target`, `transport`, `volume`, `rooms_set`, `rooms_move`,
  `queue`, `feedback`, `mark`, `like`, `draft`, `playlist`, and `tick` for
  the gateway's timer (the agent and a tap are refused it). `paths` is
  the SDK's: where spot keeps its files, the same report as `spot paths`.
- **Failures.** Almost every failure is an answer with `ok: false` and a
  sentence for the agent: a speaker or Spotify out of reach, not signed
  in, a limit, a wrong argument. Only a fault in spot's own files (the
  database or the config file cannot be read or written) is a protocol
  failure, a non-zero exit the gateway logs.
- **Limits.** Every write tool reads who is calling from the call's
  context. The agent and the timer are held to the limits above; a tap on
  a tile and `conduit plugins call` are a person's own hand and are not.
  So the agent cannot start music outside a conversation with the owner,
  cannot raise the volume past the cap or in quiet hours, and cannot
  delete a playlist without the owner's yes, whatever its prompt says.
- **Views.** `now`, `now_compact`, `music`, `find`, `rooms`, `next`,
  `foryou`, `recent` and `limits` are tiles; `rooms_sheet` (group rooms,
  move the music), `draft`, `target_sheet` (where music plays),
  `library` (every playlist and saved album) and `artist` open from rows
  and buttons. A gateway whose plugin entry lists `tiles` shows only the
  ones named there, so add `music` and `find` to it. They use the
  gateway's media controls: sliders for volume, a playhead the client moves itself, round transport
  buttons, covers by URL. On a gateway that lists `surface.rich.v1` in
  the view request they also use a line in each tile's header ("2
  rooms", "Kitchen group"), room chips, a speaker beside each room,
  cover thumbnails on queue rows, "Move music…" and "Group…" as buttons,
  and a card for every draft; on an older gateway the same things are
  labels and list rows, and the header line is left out. Each tile names its column for a wide page: now
  playing over Find music and recently played; Your music over the rooms; what is next over For you.
- **Your music.** Playlists and albums as covers; a tap plays one
  where music plays and replaces the queue. The covers (up to 18) are the albums and
  playlists spot itself started most often in the last 30 days (the
  newest first among equals). When those are fewer than 18 they are
  topped up with the albums and playlists the Spotify account played
  lately on any device, then with your playlists and saved albums in
  turn. A cover that stays on the shelf keeps its place; a new one takes
  the place of the one that left. The timer reads the library every half
  hour and keeps the answer, so drawing the tile asks Spotify for
  nothing. **More…** lists every playlist and saved album; hold a row
  (or swipe it) for Play next, Add to queue and Play on…. The covers
  need a gateway and a client with the picture button of
  `surface.rich.v1`; older ones show the first six as a list.
- **Compact tiles.** A gateway that lists `surface.compact.v1` in the
  view request is drawn denser tiles. Rooms: one line per room, led by a
  small round speaker whose look is the room's state (filled: plays and
  music starts here; ring: music starts here; dim: plays; outline: idle)
  and whose label (hover help on the Mac, a long press on a phone) says
  it in words; a click makes it the room music starts in. Then the room,
  the rooms grouped with it, what plays, and a short volume slider. "Move
  music…", "Group…" and "N other speakers ›" are links under the rooms.
  Your music: up to 18 small covers, six across, a name under each, and
  "More…" and "Plays on …" as links. For you: Daily, Fresh and every
  draft as small covers (DRAFT on a draft), the draft's name a link to
  its sheet. Find music: the last searches as one line of links with
  "clear" at the right, artists as name links, small thumbnails on the
  rows; the artist sheet's choices are links. Recently: a cover on each
  row and one line of artist, rooms and plays.
- **Find music.** A field that searches Spotify without the agent: the
  answer is artists, albums, playlists and tracks with their pictures,
  and a tap plays one. An artist opens a sheet with Top tracks, Deeper
  cuts, Rabbit hole and a mix around them. The last searches stay as
  buttons, and with nothing searched the tile lists what the account
  played lately.
- **The timer.** `tick` reads the rooms and reports only the tiles that
  changed. It asks to be called again a second after the track ends, at
  most 15 seconds later while something plays, and every two minutes when
  the house is quiet. Once a day, after six in the morning, it rebuilds
  Daily and Fresh for the For you tile; when they were never built (a new
  install) the first round builds them, whatever the hour. A build that
  fails is tried again half an hour later, and until one works the tile
  says "Could not make today's lists:" with the reason.
- **Music spot did not start.** A track started in the Sonos or Spotify
  app comes without a Spotify id. spot looks it up on Spotify by title
  and artist (preferring the same album) and remembers the answer in
  `spot.db`, a miss for a day. Found, it has its cover and length and can
  be liked, added to a playlist and seen in the history like any other.
  Not found, the tile shows the speaker's own picture when the gateway
  may fetch it, and offers no Like. A room on the television, a line-in
  or a radio station is named for that ("TV", "Line-in", the station's
  name) and has nothing to like or queue.
- **Up next for a room the Spotify app drives.** A room picked in the
  Spotify app plays through Spotify Connect and does not use the
  speaker's queue. Up next then lists Spotify's own queue, to read only:
  it is changed in the Spotify app.
- **Recently.** One row per track, with the rooms it played in, how many
  times when more than once, and a `NEVER` badge on a track marked
  `hate` or `skip-forever`.
- **No network in a view.** A view draws from what the last write call or
  timer round saved, so the gateway can draw one at any time. Only the
  first drawing after an install reads the rooms itself.

`agent_name` in the config file is what the tiles call the agent
("Loudest Jules may set"); without it they say "the agent".

## For the rest of the household

A Conduit gateway can give each member of the household a spot of their
own (`"members": "own"`): their own Spotify sign-in, settings, history,
drafts and lists, in a private directory of their own, and their own
tiles. The speakers are the household's.

```json
{
  "name": "spot",
  "path": "~/.local/bin/spot",
  "env": {"SPOTIFY_ID": "${SPOTIFY_ID}", "SPOTIFY_SECRET": "${SPOTIFY_SECRET}",
          "SPOT_HOUSE_DIR": "/srv/conduit/spot-house"},
  "tiles": ["now_compact", "now", "music", "find", "rooms", "next", "foryou", "recent"],
  "tick": {"tool": "tick", "every_seconds": 120},
  "members": "own",
  "member_consent": true,
  "member_env": {"SPOTIFY_ID": "${SPOTIFY_ID}", "SPOTIFY_SECRET": "${SPOTIFY_SECRET}",
                 "SPOT_HOUSE_DIR": "/srv/conduit/spot-house"}
}
```

Set `SONOS_HOST` in `member_env` too if you set it in `env`. Your own
files and sign-in stay where they are.

What each person does, in their own chat:

1. `/plugins signin spot`, open the link, sign in to their own Spotify
   account, and send back the address of the last page.
2. To play in the rooms: add their Spotify account in the Sonos app
   (Services), then `/plugins signin spot speakers`. spot names a song;
   they play it from the Sonos app with their own account and send
   `/plugins signin spot speakers <room>`.

**Five people at most.** A Spotify app in development mode lets in its
owner's account and the ones listed under User Management in the Spotify
dashboard, five users in all, and its owner needs Premium. Add each
person's Spotify account there first; one who is not listed can agree on
Spotify's page and is still refused.

**Whose music is it?** The speakers number the Spotify accounts linked in
the Sonos app, and a track carries the number of the account that plays
it. Step 2 finds out a person's number. `SPOT_HOUSE_DIR` holds one file
with who has which number, and never a track, a title or a time.

- Music somebody else plays is shown as "Someone else's music": no title,
  no cover, no queue, and no word of whose. It goes into no history and
  no list. That holds for you as well as for the others.
- Taking over a room that plays somebody else's music asks first: a
  button asks, and the agent has to ask and be told yes. That covers
  playing, skipping, moving music there and adding the room to a group.
  Pausing and the volume are free to all, as on the speaker itself.
- What a person plays in a room counts in their own Spotify account and
  not in yours. Until step 2 is done they can play on their own phone or
  computer only.
- Your own spot must have `SPOT_HOUSE_DIR` too. Until it has written your
  number there, no member can play in a room.

`spot accounts` (with `SPOT_HOUSE_DIR` set) lists the numbers, and `spot
accounts forget <member>` removes one, for somebody who left or who
linked the wrong account.

What it cannot do: somebody who has not done step 2 but plays from the
Sonos app is unknown, so you see their music as you always did, and the
other members see "Someone else's music". A room picked in the Spotify
app names no account; it is shown to the person whose Spotify says it is
playing there. The Sonos app itself shows everybody everything, and
spot's own commands in a shell on the server do not ask.

## Tests and the fake household

`go test -race ./...` never touches a real speaker, the real Spotify API,
your token or your `spot.db`. Tests run against the `spottest` package: a
fake Sonos household (one local HTTP server per speaker, answering the
UPnP calls spot makes) and a fake Spotify Web API with an invented
catalog. To try spot by hand against the same fakes:

```sh
go run ./cmd/spot-fake -dir /tmp/spot-fake &
set -a; . /tmp/spot-fake/env; set +a
spot rooms
echo '{"protocol":1,"tool":"tick","context":{"origin":"timer"}}' | spot conduit call tick
echo '{"protocol":1,"view":"rooms"}' | spot conduit view rooms
```

The env file names the fake speakers and the fake API and puts the token,
config and database in that directory, so nothing of yours is read. The
household it starts has one of each thing the Music page draws:

| Room | Plays |
|------|-------|
| Kitchen, with Den | a playlist from the speaker's own queue |
| Porch | a track started in another app: names and a picture on the speaker, no Spotify id, and not in the fake catalog |
| Living Room | the television |
| Study | a radio station, "Harbour FM" |
| Office | picked in the Spotify app (Spotify Connect): the speaker's queue is empty and the fake Spotify holds what is next |
| Bedroom | nothing |

`-playing`, `-group`, `-other`, `-tv`, `-radio`, `-station` and `-connect`
choose the rooms; an empty value leaves that one out. Now playing and Up
next follow the first room playing a track, so start with `-playing ''`
(or pause Kitchen) to see Spotify's queue for Office. `spot auth --paste`
and `spot auth --listen` work against the fake too: its authorize page
always agrees.

The plugin tests use the SDK's `plugintest` on top of these fakes: its
checks of every tool and view with nothing playing, something playing
and signed out; a run of the built binary as the gateway runs it (the
agent, a tap, a refusal, the timer, `paths`, and views for a current and
an older gateway); and golden files of the main tiles, drawn from an
invented household at a fixed time, in `testdata/`. After a change to a
tile, `UPDATE_GOLDEN=1 go test -run TestGoldenTiles` writes them again;
read the diff before committing it.

## License

[PolyForm Noncommercial 1.0.0](LICENSE).
