package spot

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tick runs the timer's call, which reads the rooms and the library.
func tick(t *testing.T) {
	t.Helper()
	mustOK(t, call(t, "tick", "timer", false, map[string]any{}))
}

// A page nobody has used: nothing plays, no room was used and none is the
// default. One tap picks a room, one more on a cover starts music there.
func TestAColdPagePlaysFromACover(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	tick(t)

	now := viewRich(t, "now", nil)
	if !strings.Contains(now, "Nothing is playing.") || !strings.Contains(now, "Choose where to play") || !strings.Contains(now, `"target_sheet"`) {
		t.Fatalf("the idle Now playing tile offers no way to choose a room: %s", now)
	}
	shelf := loadShelf(ctxT(t))
	if n := len(shelf.Six); n < shelfShown || n > shelfSize {
		t.Fatalf("covers: got %d, want %d to %d", n, shelfShown, shelfSize)
	}
	first := shelf.Six[0]

	// With four rooms and nothing to go by, a cover asks where: its sheet
	// lists the rooms, and each plays the cover there.
	cold := viewRich(t, "music", nil)
	if strings.Contains(cold, `"tool":"play"`) || strings.Count(cold, `"view":"target_sheet"`) != 7 {
		t.Fatalf("a cover of the cold tile does not ask where: %s", cold)
	}
	ask := viewRich(t, "target_sheet", map[string]any{"play": first.URI, "name": first.Name})
	if !strings.Contains(ask, `"args":{"replace":true,"room":"Porch","uri":"`+first.URI+`"},"tool":"play"`) || !strings.Contains(ask, "Pick the room to play "+first.Name) {
		t.Fatalf("the sheet a cover opens: %s", ask)
	}
	// A play without a room says what is missing.
	mustRefuse(t, call(t, "play", "tap", false, map[string]any{"uri": first.URI, "replace": true}), "name a room")

	res := mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "den"}))
	if !hasString(res.Changed, "music") || !hasString(res.Changed, "now") || !hasString(res.Changed, "target_sheet") {
		t.Fatalf("a pick redraws %v", res.Changed)
	}
	music := viewRich(t, "music", nil)
	if !strings.Contains(music, "Plays on Den") || !strings.Contains(music, `"detail":"On Den"`) {
		t.Fatalf("Your music does not say where it plays: %s", music)
	}
	mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": first.URI, "replace": true}))
	if _, _, state := w.sonos.Playing("Den"); state != "PLAYING" {
		t.Fatalf("Den is %s after a tap on a cover", state)
	}
	if got := w.sonos.Queue("Den"); len(got) == 0 {
		t.Fatal("nothing was queued")
	}
	if strings.Contains(viewRich(t, "now", nil), "Nothing is playing.") {
		t.Fatal("the Now playing tile still says nothing plays")
	}
}

// Where a play without a room goes, in order: a pick, the room in use,
// the room last used, the default, the only room.
func TestWhereAPlayGoes(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	where := func() string {
		t.Helper()
		h, _ := LoadEverything(ctxT(t))
		if h == nil {
			t.Fatal("the rooms could not be read")
		}
		cfg, _ := LoadConfig()
		a := resolveAim(h, cfg, loadAim(ctxT(t)))
		return a.text() + "/" + a.Why
	}
	eq(t, "nothing to go by", where(), "/")

	// The default from the config.
	if err := os.WriteFile(os.Getenv("SPOT_CONFIG"), []byte(`{"default_room":"Study","agent":{"max_volume":40}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	eq(t, "default", where(), "Study/default")

	// A play in a room is remembered, and outlasts the music.
	mustOK(t, call(t, "play", "tap", false, map[string]any{"room": "Kitchen", "playlist": "Morning light"}))
	eq(t, "playing", where(), "Kitchen/playing")
	mustOK(t, call(t, "transport", "tap", false, map[string]any{"action": "stop", "room": "Kitchen"}))
	w.sonos.Start("Kitchen") // an empty queue: nothing to resume
	eq(t, "last", where(), "Kitchen/last")
	mustOK(t, call(t, "play", "tap", false, map[string]any{"what": "daily"}))
	if _, _, state := w.sonos.Playing("Kitchen"); state != "PLAYING" {
		t.Fatalf("a play without a room went elsewhere: Kitchen is %s", state)
	}

	// Music playing somewhere else is where the next play goes.
	mustOK(t, call(t, "transport", "tap", false, map[string]any{"action": "pause", "room": "Kitchen"}))
	w.sonos.Start("Porch", w.tracks(0, 2)...)
	eq(t, "the room playing", where(), "Porch/playing")

	// A pick comes before all of it, until the next play.
	mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "Den"}))
	eq(t, "picked", where(), "Den/picked")
	mustOK(t, call(t, "queue", "tap", false, map[string]any{"action": "add", "uri": "spotify:album:" + w.spotify.SavedAlbums()[0]}))
	if len(w.sonos.Queue("Den")) == 0 {
		t.Fatal("the queue of the picked room got nothing")
	}
	mustOK(t, call(t, "play", "tap", false, map[string]any{"playlist": "Saturday cooking", "replace": true}))
	eq(t, "Den's queue", w.sonos.Queue("Den"), w.spotify.PlaylistByName("Saturday cooking").TrackIDs)

	// Moving the music moves the aim with it.
	mustOK(t, call(t, "rooms_move", "tap", false, map[string]any{"to": "Study", "from": "Den"}))
	eq(t, "moved", strings.SplitN(where(), "/", 2)[0], "Study")

	// One room: it is the answer.
	one := newWorld(t, "Kitchen")
	_ = one
	eq(t, "only", where(), "Kitchen/only")
}

// Make default writes default_room and keeps the rest of the config; the
// agent may pick a room but not change the default.
func TestMakingARoomTheDefault(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	path := os.Getenv("SPOT_CONFIG")
	if err := os.WriteFile(path, []byte(`{"agent":{"max_volume":35,"quiet_start":"22:00","quiet_end":"07:00"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, call(t, "target", "agent", true, map[string]any{"room": "Porch", "default": true}), "owner")
	res := mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "porch", "default": true}))
	if !hasString(res.Changed, "target_sheet") {
		t.Fatalf("the sheet is not redrawn: %v", res.Changed)
	}
	if !strings.Contains(res.Content, "Porch is now the default room") {
		t.Fatalf("answer: %s", res.Content)
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "default_room", cfg.DefaultRoom, "Porch")
	eq(t, "max volume kept", cfg.Agent.MaxVolume, 35)
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", info.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".config-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
	sheet := viewRich(t, "target_sheet", nil)
	if !strings.Contains(sheet, "Default room: Porch") || strings.Contains(sheet, "Make Porch the default") {
		t.Fatalf("sheet: %s", sheet)
	}
	// The agent may say where, and pick when it may start music.
	mustRefuse(t, call(t, "target", "agent", false, map[string]any{"room": "Den"}), "conversation")
	mustOK(t, call(t, "target", "agent", true, map[string]any{"room": "Den"}))
	if got := mustOK(t, call(t, "target", "agent", false, map[string]any{})); !strings.Contains(got.Content, "Den") {
		t.Fatalf("where: %s", got.Content)
	}
	if !strings.Contains(viewRich(t, "target_sheet", nil), "Make Den the default") {
		t.Fatal("the sheet does not offer the picked room as the default")
	}

	// A config with a mistake is left alone.
	if err := os.WriteFile(path, []byte(`{"default_room":"Porch","agnet":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetDefaultRoom("Den"); err == nil {
		t.Fatal("a broken config was written over")
	}
	raw, _ := os.ReadFile(path)
	eq(t, "config", string(raw), `{"default_room":"Porch","agnet":{}}`)
}

// The six: what spot started most in 30 days, then what the account
// played lately, then the playlists and saved albums in turn; a cover
// keeps its place when the others change.
func TestTheSixCovers(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	sh := loadShelf(ctxT(t))
	var names []string
	for _, p := range sh.Six {
		names = append(names, p.Kind+":"+p.Name)
		if p.Image == "" || p.URI == "" {
			t.Errorf("pick %+v has no cover or address", p)
		}
	}
	// Played lately (an album, someone else's playlist), then the two
	// playlists and three saved albums in turn; the album played lately is
	// one of the saved ones and is not shown twice.
	recentAlbum := w.spotify.Album(w.spotify.Track(w.tracks(2, 1)[0]).AlbumID)
	if names[0] != "album:"+recentAlbum.Name || names[1] != "playlist:Coast road radio" {
		t.Fatalf("the six start with %v", names[:2])
	}
	if names[2] != "playlist:Saturday cooking" || names[4] != "playlist:Morning light" {
		t.Fatalf("the six: %v", names)
	}
	eq(t, "more", len(sh.More), 2+len(w.spotify.SavedAlbums()))
	eq(t, "recent contexts", len(sh.Recent), 2)

	// The tile: six cards that play, More and where it plays.
	mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "Kitchen"}))
	doc := viewRich(t, "music", nil)
	eq(t, "cards", strings.Count(doc, `"action_id":"pick-`), 6)
	eq(t, "pictures", strings.Count(doc, `"image":{"alt":"Cover of `), 6)
	if !strings.Contains(doc, `"args":{"replace":true,"uri":"`+sh.Six[0].URI+`"}`) || !strings.Contains(doc, `"view":"library"`) {
		t.Fatalf("music tile: %s", doc)
	}
	// Without the rich nodes: a list whose rows play on a tap.
	plain := view(t, "music", nil)
	if strings.Contains(plain, `"grid"`) || !strings.Contains(plain, `"tap":"play"`) {
		t.Fatalf("plain music tile: %s", plain)
	}
	lib := viewRich(t, "library", nil)
	if !strings.Contains(lib, "Morning light") || !strings.Contains(lib, "Play next") || !strings.Contains(lib, `"options"`) {
		t.Fatalf("library: %s", lib)
	}

	// Night drive is played three times and Morning light once: they
	// lead the ranking, and the covers that stay keep their places.
	for i := 0; i < 3; i++ {
		mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": "spotify:playlist:fakepublic0000000003", "replace": true}))
	}
	mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": "spotify:playlist:fakeplaylist00000002", "replace": true}))
	before := sh.Six
	if err := rebuildShelf(ctxT(t), at(15, 40)); err != nil {
		t.Fatal(err)
	}
	after := loadShelf(ctxT(t)).Six
	if len(after) < len(before) || len(after) > shelfSize {
		t.Fatalf("covers after a rebuild: got %d, had %d", len(after), len(before))
	}
	found := false
	for i, p := range after {
		if p.Name == "Night drive" {
			found = true
			eq(t, "plays", p.Plays, 3)
			continue
		}
		if p.URI != before[i].URI {
			t.Errorf("slot %d changed from %s to %s", i, before[i].Name, p.Name)
		}
	}
	if !found {
		t.Fatalf("the playlist played most is not on the shelf: %+v", after)
	}

	// Only the timer reads the library: drawing asks Spotify for nothing.
	asked := len(w.spotify.Requests())
	viewRich(t, "music", nil)
	viewRich(t, "find", nil)
	viewRich(t, "library", nil)
	eq(t, "requests while drawing", len(w.spotify.Requests()), asked)

	// The library fails: the shelf stays and the timer tries again later.
	w.spotify.Fail = map[string]int{"playlists": 500, "saved-albums": 500, "recent": 500}
	_ = rebuildShelf(ctxT(t), at(16, 30))
	eq(t, "shelf kept", len(loadShelf(ctxT(t)).Six), len(after))
}

func TestShelfTiming(t *testing.T) {
	now := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		built, tried time.Duration // ago; -1 for never
		due          bool
	}{
		{-1, -1, true},
		{-1, time.Minute, false},
		{-1, 3 * time.Minute, true},
		{10 * time.Minute, 10 * time.Minute, false},
		{31 * time.Minute, 31 * time.Minute, true},
		{31 * time.Minute, time.Minute, false},
	} {
		s := &shelfState{}
		if c.built >= 0 {
			s.BuiltAt = now.Add(-c.built)
		}
		if c.tried >= 0 {
			s.TriedAt = now.Add(-c.tried)
		}
		if got := shelfDue(s, now); got != c.due {
			t.Errorf("built %v ago, tried %v ago: due %v", c.built, c.tried, got)
		}
	}
	a, b, c, d := Pick{URI: "a"}, Pick{URI: "b"}, Pick{URI: "c"}, Pick{URI: "d"}
	got := settleShelf([]Pick{a, b, c}, []Pick{d, c, a})
	eq(t, "settled", fmt.Sprint(got[0].URI, got[1].URI, got[2].URI), "adc")
}

// Find music: one search shows artists, albums, playlists and tracks, a
// tap plays one, and an artist opens ways to start their music.
func TestFindMusic(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	empty := viewRich(t, "find", nil)
	if !strings.Contains(empty, `"compose"`) || !strings.Contains(empty, "Played lately") || !strings.Contains(empty, "Coast road radio") {
		t.Fatalf("the empty Find music tile: %s", empty)
	}

	artist := w.spotify.Track(w.tracks(0, 1)[0])
	name := artistName(t, w)
	res := mustOK(t, call(t, "find", "tap", false, map[string]any{"q": "  " + strings.ToLower(name) + " "}))
	if !hasString(res.Changed, "find") || !strings.Contains(res.Content, "spotify:artist:"+artist.ArtistID) {
		t.Fatalf("find: changed %v, %s", res.Changed, res.Content)
	}
	// With nowhere to play, a result asks where; with a room, a tap plays.
	if doc := viewRich(t, "find", nil); strings.Contains(doc, `"tap":"play"`) || !strings.Contains(doc, `"play":"spotify:album:`) {
		t.Fatalf("results with no room known: %s", doc)
	}
	if sheet := viewRich(t, "artist", map[string]any{"id": artist.ArtistID, "name": name}); strings.Contains(sheet, `"tool":"play"`) {
		t.Fatalf("the artist's sheet plays with no room known: %s", sheet)
	}
	mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "Kitchen"}))
	doc := viewRich(t, "find", nil)
	for _, want := range []string{"Artists", "Albums", "Playlists", "Tracks", `"view":"artist"`, `"tap":"play"`, name + " essentials", `"image":{"alt":"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("results lack %s", want)
		}
	}
	if t.Failed() {
		t.Fatalf("results: %s", doc)
	}
	st := loadFind(ctxT(t))
	if len(st.Artists) == 0 || len(st.Albums) == 0 || len(st.Playlists) == 0 || len(st.Tracks) == 0 {
		t.Fatalf("found %+v", st)
	}

	// A tap on a result plays it where music starts.
	mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": st.Albums[0].URI, "replace": true}))
	_, albumID := uriKind(st.Albums[0].URI)
	eq(t, "album queued", w.sonos.Queue("Kitchen"), w.spotify.Album(albumID).TrackIDs)
	mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": "spotify:track:" + st.Tracks[0].ID, "replace": true}))
	if id, _, state := w.sonos.Playing("Kitchen"); state != "PLAYING" || id != st.Tracks[0].ID {
		t.Fatalf("Kitchen plays %s (%s)", id, state)
	}
	// Someone else's playlist plays too.
	mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": st.Playlists[0].URI, "replace": true}))
	if len(w.sonos.Queue("Kitchen")) != 6 {
		t.Fatalf("the found playlist queued %v", w.sonos.Queue("Kitchen"))
	}

	// Play next puts an album after the track playing; Add to queue at the end.
	playing, _, _ := w.sonos.Playing("Kitchen")
	mustOK(t, call(t, "queue", "tap", false, map[string]any{"action": "add", "uri": st.Albums[0].URI, "next": true}))
	q := w.sonos.Queue("Kitchen")
	album := w.spotify.Album(albumID).TrackIDs
	if q[0] != playing || fmt.Sprint(q[1:1+len(album)]) != fmt.Sprint(album) {
		t.Fatalf("play next: %v, want %v after %s", q, album, playing)
	}
	mustOK(t, call(t, "queue", "tap", false, map[string]any{"action": "add", "uri": "spotify:track:" + st.Tracks[0].ID}))
	if q = w.sonos.Queue("Kitchen"); q[len(q)-1] != st.Tracks[0].ID {
		t.Fatalf("add to queue: %v", q)
	}

	// The artist's sheet: four ways to start, each one tap.
	_, artistID := uriKind(st.Artists[0].URI)
	sheet := viewRich(t, "artist", map[string]any{"id": artistID, "name": st.Artists[0].Name})
	for _, want := range []string{"Top tracks", "Deeper cuts", "Rabbit hole", "A mix around", `"what":"deeper"`, `"seed":"spotify:artist:` + artistID + `"`} {
		if !strings.Contains(sheet, want) {
			t.Fatalf("artist sheet lacks %s: %s", want, sheet)
		}
	}
	// The catalog's artists have no tracks past their ten best known, so
	// Deeper cuts has nothing and says so.
	mustRefuse(t, call(t, "play", "tap", false, map[string]any{"what": "deeper", "seed": st.Artists[0].URI, "replace": true}), "nothing past the singles")
	for _, what := range []string{"artist", "rabbithole", "mix"} {
		res := mustOK(t, call(t, "play", "tap", false, map[string]any{"what": what, "seed": st.Artists[0].URI, "replace": true}))
		if _, _, state := w.sonos.Playing("Kitchen"); state != "PLAYING" || len(w.sonos.Queue("Kitchen")) == 0 {
			t.Fatalf("%s: %s, Kitchen is %s", what, res.Content, state)
		}
	}
	mustOK(t, call(t, "play", "tap", false, map[string]any{"uri": st.Artists[0].URI, "replace": true}))
	for _, id := range w.sonos.Queue("Kitchen") {
		if w.spotify.Track(id).ArtistID != artistID {
			t.Fatalf("top tracks holds another artist's track %s", id)
		}
	}
	mustRefuse(t, call(t, "play", "tap", false, map[string]any{"what": "deeper"}), "seed")
	mustRefuse(t, call(t, "play", "tap", false, map[string]any{"uri": "spotify:show:x"}), "uri must be")

	// The last searches come back as buttons; Clear empties the results.
	mustOK(t, call(t, "find", "tap", false, map[string]any{"q": "night"}))
	doc = viewRich(t, "find", nil)
	if !strings.Contains(doc, `"args":{"q":"`+strings.ToLower(name)+`"}`) || !strings.Contains(doc, `"label":"Clear"`) {
		t.Fatalf("no button for the last search: %s", doc)
	}
	mustOK(t, call(t, "find", "tap", false, map[string]any{"clear": true}))
	doc = viewRich(t, "find", nil)
	if strings.Contains(doc, "found-albums") || !strings.Contains(doc, `"args":{"q":"night"}`) {
		t.Fatalf("after Clear: %s", doc)
	}
	// Nothing found is said, and the agent may search too.
	got := mustOK(t, call(t, "find", "agent", false, map[string]any{"q": "zzzzqqqq"}))
	if !strings.Contains(got.Content, "Nothing found") || !strings.Contains(viewRich(t, "find", nil), "Nothing found for") {
		t.Fatalf("an empty search: %s", got.Content)
	}
}

// artistName is the name of the artist of the catalog's first track.
func artistName(t *testing.T, w *world) string {
	t.Helper()
	res := mustOK(t, call(t, "search", "tap", false, map[string]any{"query": w.spotify.Track(w.tracks(0, 1)[0]).Name}))
	for _, line := range strings.Split(res.Content, "\n") {
		if i := strings.Index(line, " by "); i >= 0 {
			name := strings.TrimSpace(line[i+4:])
			if j := strings.Index(name, " ("); j > 0 {
				name = name[:j]
			}
			return name
		}
	}
	t.Fatalf("no artist in %q", res.Content)
	return ""
}

// A phone or a computer can be where music starts: the tracks are handed
// to Spotify.
func TestPlayingOnADevice(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	sheet := viewRich(t, "target_sheet", nil)
	if !strings.Contains(sheet, `"args":{"device":"Desk Laptop"},"tool":"target"`) || !strings.Contains(sheet, `"args":{"room":"Kitchen"},"tool":"target"`) {
		t.Fatalf("target sheet: %s", sheet)
	}
	mustOK(t, call(t, "target", "tap", false, map[string]any{"device": "desk laptop"}))
	if !strings.Contains(viewRich(t, "music", nil), "Plays on Desk Laptop") {
		t.Fatal("the tile does not name the device")
	}
	mustRefuse(t, call(t, "target", "tap", false, map[string]any{"device": "Desk Laptop", "default": true}), "room")
	res := mustOK(t, call(t, "play", "tap", false, map[string]any{"playlist": "Morning light", "replace": true}))
	device, track, _, playing := w.spotify.Player()
	want := w.spotify.PlaylistByName("Morning light").TrackIDs
	if device != "Desk Laptop" || !playing || track != want[0] {
		t.Fatalf("%s: player is %s on %s, playing %v", res.Content, track, device, playing)
	}
	for _, room := range []string{"Kitchen", "Den", "Porch", "Study"} {
		if _, _, state := w.sonos.Playing(room); state == "PLAYING" {
			t.Fatalf("%s plays too", room)
		}
	}
	// The agent on its own starts nothing there either.
	mustRefuse(t, call(t, "play", "agent", false, map[string]any{"device": "Desk Laptop", "what": "daily"}), "conversation")
	mustRefuse(t, call(t, "play", "tap", false, map[string]any{"device": "Desk Laptop", "room": "Den", "what": "daily"}), "not both")
}

// Play here on the Rooms tile picks the room, and says so on it.
func TestRoomsOfferPlayHere(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	rooms := viewRich(t, "rooms", nil)
	eq(t, "Play here buttons", strings.Count(rooms, `"label":"Play here"`), 4)
	mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "Porch"}))
	rooms = viewRich(t, "rooms", nil)
	eq(t, "Play here buttons", strings.Count(rooms, `"label":"Play here"`), 3)
	if !strings.Contains(rooms, "Music starts here") {
		t.Fatalf("rooms: %s", rooms)
	}
}
