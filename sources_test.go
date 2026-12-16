package spot

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	sp "github.com/zmb3/spotify/v2"

	"github.com/jefflaplante/spot/spottest"
)

func count(list []string, v string) int {
	n := 0
	for _, s := range list {
		if s == v {
			n++
		}
	}
	return n
}

func groupOf(t *testing.T, room string) *Group {
	t.Helper()
	h, err := LoadEverything(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	return h.GroupOf(mustRoom(t, h, room).UUID)
}

// A track started in the Sonos or Spotify app has names but no id.
func TestATrackStartedElsewhereIsFoundOnSpotify(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	id := w.tracks(3, 1)[0]
	want := w.spotify.Track(id)
	w.sonos.PlayOther("Kitchen", "http://192.0.2.10/library/track-7.mp3",
		strings.ToUpper(want.Name), "paper lanterns", "Slow Harbor", "/getaa?s=1&u=track-7", want.Length)

	g := groupOf(t, "Kitchen")
	if g.Track == nil || g.Track.ID != id {
		t.Fatalf("not found on Spotify: %+v", g.Track)
	}
	eq(t, "state", g.State, "playing")
	eq(t, "title as Spotify has it", g.Track.Title, want.Name)
	eq(t, "length", g.Track.DurationMS, want.Length.Milliseconds())
	if !strings.HasPrefix(g.Track.ImageURL, w.spotify.URL()+"/img/") {
		t.Fatalf("the cover is not Spotify's: %s", g.Track.ImageURL)
	}
	// The answer is remembered: reading the rooms again does not search.
	searches := count(w.spotify.Requests(), "GET search")
	eq(t, "searched once", searches, 1)
	groupOf(t, "Kitchen")
	eq(t, "not searched again", count(w.spotify.Requests(), "GET search"), searches)

	// With an id it is a track like any other: liked, added, marked,
	// judged, and in the history.
	mustOK(t, call(t, "tick", "timer", false, nil))
	now := view(t, "now", nil)
	for _, wantNode := range []string{`"like"`, `"add"`, want.Name} {
		if !strings.Contains(now, wantNode) {
			t.Errorf("now lacks %s: %s", wantNode, now)
		}
	}
	mustOK(t, call(t, "like", "tap", false, map[string]any{"room": "Kitchen"}))
	if !hasString(w.spotify.Liked(), id) {
		t.Fatal("not liked")
	}
	mustOK(t, call(t, "playlist", "tap", false, map[string]any{"action": "add_current", "playlist": "Morning light", "room": "Kitchen"}))
	if !hasString(w.spotify.PlaylistByName("Morning light").TrackIDs, id) {
		t.Fatal("not added to the playlist")
	}
	mustOK(t, call(t, "mark", "tap", false, map[string]any{"note": "from the other app", "room": "Kitchen"}))
	mustOK(t, call(t, "feedback", "tap", false, map[string]any{"verdict": "love", "room": "Kitchen"}))
	if recent := view(t, "recent", nil); !strings.Contains(recent, want.Name) || !strings.Contains(recent, "Kitchen") {
		t.Errorf("the play is not in Recently: %s", recent)
	}
}

func TestATrackSpotifyDoesNotHaveKeepsTheSpeakersPicture(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	w.sonos.PlayOther("Kitchen", "http://192.0.2.10/library/track-9.mp3",
		"Harbor Lights", "The Night Ferry", "Crossing", "/getaa?s=1&u=track-9&v=2", 4*time.Minute)

	g := groupOf(t, "Kitchen")
	if g.Track == nil || g.Track.ID != "" || g.Track.Title != "Harbor Lights" || g.Track.Artist != "The Night Ferry" {
		t.Fatalf("track: %+v", g.Track)
	}
	art := "http://" + w.sonos.Host("Kitchen") + "/getaa?s=1&u=track-9&v=2"
	eq(t, "the speaker's picture, against the speaker", g.Track.ImageURL, art)
	eq(t, "length from the speaker", g.Track.DurationMS, int64(240000))
	resp, err := http.Get(art)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.Header.Get("Content-Type") != "image/png" || len(body) == 0 {
		t.Fatalf("the fake speaker serves no picture: %s", resp.Status)
	}

	// The miss is remembered for a day, then asked again.
	searches := count(w.spotify.Requests(), "GET search")
	if searches == 0 {
		t.Fatal("Spotify was not searched")
	}
	groupOf(t, "Kitchen")
	eq(t, "miss remembered", count(w.spotify.Requests(), "GET search"), searches)
	db, _ := getDB(ctxT(t))
	if _, err := db.Exec(`UPDATE track_matches SET looked_at = looked_at - ?`, int64((matchMissTTL + time.Hour).Seconds())); err != nil {
		t.Fatal(err)
	}
	groupOf(t, "Kitchen")
	if count(w.spotify.Requests(), "GET search") <= searches {
		t.Fatal("a miss older than a day was not asked again")
	}

	// Without an id there is nothing to like or add.
	mustOK(t, call(t, "tick", "timer", false, nil))
	now := view(t, "now", nil)
	if strings.Contains(now, `"like"`) || strings.Contains(now, `"add"`) {
		t.Errorf("now offers Like or Add for a track without an id: %s", now)
	}
	if !strings.Contains(now, "Harbor Lights") || !strings.Contains(now, w.sonos.Host("Kitchen")+"/getaa?s=1") {
		t.Errorf("now lacks the track or the speaker's picture: %s", now)
	}
	mustRefuse(t, call(t, "like", "tap", false, map[string]any{"room": "Kitchen"}), "Spotify has no track")
}

func TestSpeakerArtAddresses(t *testing.T) {
	eq(t, "https as it is", speakerArt("192.0.2.10", "https://images.example.com/a.jpg"), "https://images.example.com/a.jpg")
	eq(t, "a path against the speaker", speakerArt("192.0.2.10", "/getaa?s=1&u=x"), "http://192.0.2.10:1400/getaa?s=1&u=x")
	eq(t, "a speaker on another port", speakerArt("192.0.2.10:5005", "/getaa?s=1"), "http://192.0.2.10:5005/getaa?s=1")
	eq(t, "none", speakerArt("192.0.2.10", ""), "")
	eq(t, "not an address", speakerArt("192.0.2.10", "getaa"), "")
}

func TestOnlyTheSameTrackIsAMatch(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Kite Season", "kite season", true},
		{"Kite Season - Remastered 2011", "Kite Season", true},
		{"Kite Season (Live)", "Kite Season [Mono]", true},
		{"Kite Season", "Kite Seasons", false},
		{"(Intro)", "(Intro)", true},
		{"", "", false},
	} {
		eq(t, c.a+" / "+c.b, sameTitle(c.a, c.b), c.same)
	}
	artists := []sp.SimpleArtist{{Name: "Paper Lanterns"}, {Name: "Salt Meridian"}}
	eq(t, "exact", sameArtist(artists, "paper lanterns"), true)
	eq(t, "a joint credit", sameArtist(artists, "Paper Lanterns, Salt Meridian"), true)
	eq(t, "the second artist", sameArtist(artists, "Salt Meridian"), true)
	eq(t, "another", sameArtist(artists, "Glasshouse Radio"), false)
	eq(t, "none", sameArtist(artists, ""), false)
	eq(t, "key", matchKey(" Kite  Season ", "Paper Lanterns", ""), "kite season|paper lanterns|")
}

func TestRoomsOnOtherSourcesAreNamed(t *testing.T) {
	w := newWorld(t, "Den", "Kitchen", "Living Room", "Porch", "Study")
	setNow(t, at(15, 0))
	w.sonos.PlayTV("Living Room")
	w.sonos.PlayRadio("Study", "Harbour FM")
	w.sonos.PlayRadio("Den", "")
	w.sonos.PlayLineIn("Porch")
	// Something with no name and no id.
	w.sonos.PlayOther("Kitchen", "http://192.0.2.10/unknown", "", "", "", "", time.Minute)

	h, err := LoadEverything(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	for room, want := range map[string][2]string{
		"Living Room": {"tv", "TV"}, "Study": {"radio", "Harbour FM"}, "Den": {"radio", "Radio"}, "Porch": {"line-in", "Line-in"},
	} {
		g := h.GroupOf(mustRoom(t, h, room).UUID)
		eq(t, room+" source", [2]string{g.Source, g.SourceName}, want)
		if g.Track != nil {
			t.Errorf("%s has a track: %+v", room, g.Track)
		}
		eq(t, room+" state", g.State, "playing")
	}
	k := h.GroupOf(mustRoom(t, h, "Kitchen").UUID)
	if k.Track != nil || k.Source != "" || k.State != "idle" {
		t.Fatalf("a nameless stream should read as nothing playing: %+v", k)
	}

	mustOK(t, call(t, "tick", "timer", false, nil))
	rooms := view(t, "rooms", nil) // view() fails on an empty line
	for _, want := range []string{`"TV"`, `"Harbour FM"`, `"Radio"`, `"Line-in"`, `"Nothing playing"`} {
		if !strings.Contains(rooms, want) {
			t.Errorf("rooms lacks %s: %s", want, rooms)
		}
	}
	// The tile shows a source by its name, with nothing to like, add,
	// skip or queue after.
	now := view(t, "now", nil)
	if !strings.Contains(now, `"Radio"`) {
		t.Errorf("now should show the first source playing: %s", now)
	}
	for _, not := range []string{`"like"`, `"add"`, `"next"`, `"previous"`, "Unknown track"} {
		if strings.Contains(now, not) {
			t.Errorf("now has %s for a source: %s", not, now)
		}
	}
	view(t, "now_compact", nil)
	view(t, "rooms_sheet", map[string]any{"mode": "move"})
	view(t, "rooms_sheet", map[string]any{"mode": "group"})
	if next := view(t, "next", nil); !strings.Contains(next, `"items":[]`) {
		t.Errorf("a source has a queue: %s", next)
	}
	mustRefuse(t, call(t, "like", "tap", false, map[string]any{"room": "Living Room"}), "on TV, which is not a track")
	mustRefuse(t, call(t, "playlist", "tap", false, map[string]any{"action": "add_current", "playlist": "Morning light", "room": "Study"}), "Harbour FM")
	mustRefuse(t, call(t, "mark", "tap", false, map[string]any{"note": "x", "room": "Porch"}), "Line-in")
	mustRefuse(t, call(t, "like", "tap", false, map[string]any{"room": "Kitchen"}), "nothing is playing")
	if res := mustOK(t, call(t, "now", "agent", false, nil)); !strings.Contains(res.Content, "on TV") || !strings.Contains(res.Content, "on Harbour FM") {
		t.Errorf("the agent is not told the sources: %s", res.Content)
	}

	// The television alone: no transport at all, and the tile still draws.
	w2 := newWorld(t, "Living Room")
	w2.sonos.PlayTV("Living Room")
	mustOK(t, call(t, "tick", "timer", false, nil))
	now = view(t, "now", nil)
	if !strings.Contains(now, `"TV"`) || strings.Contains(now, `"pause"`) || !strings.Contains(now, "vol-now") {
		t.Errorf("now for the television: %s", now)
	}

	// A track is shown before a source.
	w3 := newWorld(t, "Kitchen", "Living Room")
	w3.sonos.PlayTV("Living Room")
	w3.sonos.Start("Kitchen", w3.tracks(0, 2)...)
	mustOK(t, call(t, "tick", "timer", false, nil))
	if now := view(t, "now", nil); !strings.Contains(now, w3.spotify.Track(w3.tracks(0, 1)[0]).Name) {
		t.Errorf("now should prefer the room playing a track: %s", now)
	}
}

func TestAStationThatNamesItsTrackIsATrack(t *testing.T) {
	var d didlLite
	d.Item.Title, d.Item.Creator = "Kite Season", "Paper Lanterns"
	kind, _ := sourceOf("x-sonosapi-hls-static:abc", &mediaInfo{CurrentURI: "x-sonosapi-radio:station"}, &d)
	eq(t, "kind", kind, "")
	kind, name := sourceOf("x-rincon-mp3radio://192.0.2.10/stream", &mediaInfo{CurrentURI: "x-rincon-mp3radio://192.0.2.10/stream"}, &didlLite{})
	eq(t, "a bare stream", [2]string{kind, name}, [2]string{"radio", "Radio"})
	kind, _ = sourceOf("x-sonos-spotify:spotify%3atrack%3aabc", &mediaInfo{CurrentURI: "x-rincon-queue:RINCON_1#0"}, &didlLite{})
	eq(t, "a queue track", kind, "")
}

// A room picked in the Spotify app plays through Spotify Connect: the
// speaker's queue is not used, and Spotify holds what is next.
func TestSpotifyQueueShowsForARoomTheSpotifyAppDrives(t *testing.T) {
	w := newWorld(t, "Kitchen", "Office")
	setNow(t, at(15, 0))
	ids := w.tracks(10, 5)
	w.spotify.AddDevice(spottest.Device{ID: "fakedeviceoffice", Name: "Office", Type: "Speaker", Volume: 30})
	w.spotify.PlayOn("Office", ids...)
	w.sonos.PlayConnect("Office", w.spotify)
	w.clock.Advance(20 * time.Second)

	h, err := LoadEverything(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	g := h.GroupOf(mustRoom(t, h, "Office").UUID)
	if g.State != "playing" || g.Track == nil || g.Track.ID != ids[0] || g.QueueLen != 0 || g.QueuePos != 0 {
		t.Fatalf("the Connect-played room: %+v track %+v", g, g.Track)
	}
	eq(t, "position follows Spotify", g.PositionMS, int64(20000))
	for _, d := range h.Connect {
		if d.Name == "Office" {
			t.Fatal("the room is listed as another speaker too")
		}
	}

	mustOK(t, call(t, "tick", "timer", false, nil))
	st := loadPluginState(ctxT(t))
	eq(t, "queue device", st.ConnectQueueDevice, "Office")
	eq(t, "queue length", len(st.ConnectQueue), 4)
	next := view(t, "next", nil)
	for _, id := range ids[1:] {
		if !strings.Contains(next, w.spotify.Track(id).Name) {
			t.Errorf("up next lacks %s: %s", w.spotify.Track(id).Name, next)
		}
	}
	if strings.Contains(next, `"title":"`+w.spotify.Track(ids[0]).Name+`"`) {
		t.Errorf("up next holds the track playing: %s", next)
	}
	// Read-only: no actions on the list, no ref and no swipes on a row.
	for _, not := range []string{`"actions"`, `"ref"`, `"plugin"`} {
		if strings.Contains(next, not) {
			t.Errorf("Spotify's queue has %s: %s", not, next)
		}
	}
	if !strings.Contains(next, "Spotify's queue on Office") || !strings.Contains(next, `"leading":[]`) || !strings.Contains(next, `"trailing":[]`) {
		t.Errorf("up next does not say whose queue it is: %s", next)
	}
	// The track is liked like any other.
	mustOK(t, call(t, "like", "tap", false, map[string]any{"room": "Office"}))
	if !hasString(w.spotify.Liked(), ids[0]) {
		t.Fatal("not liked")
	}
	// The room's own buttons reach Spotify.
	mustOK(t, call(t, "transport", "tap", false, map[string]any{"action": "next", "room": "Office"}))
	if _, id, _, _ := w.spotify.Player(); id != ids[1] {
		t.Fatalf("next did not reach Spotify: on %s", id)
	}
	if st := loadPluginState(ctxT(t)); len(st.ConnectQueue) != 3 {
		t.Fatalf("queue after next: %d", len(st.ConnectQueue))
	}

	// Another device becomes the active one: the queue is no longer the
	// room's, and is not shown for it.
	w.sonos.Start("Kitchen", w.tracks(0, 1)...)
	w.spotify.PlayOn("Desk Laptop", w.tracks(20, 3)...)
	mustOK(t, call(t, "tick", "timer", false, nil))
	st = loadPluginState(ctxT(t))
	eq(t, "focus", st.Focus, "Kitchen")
	if len(st.ConnectQueue) != 0 {
		t.Fatalf("a queue of another device is shown: %+v", st.ConnectQueue)
	}
	if next := view(t, "next", nil); strings.Contains(next, "Spotify's queue") {
		t.Errorf("up next: %s", next)
	}
}

func TestAConnectDeviceIsMatchedToItsGroup(t *testing.T) {
	g := &Group{Coordinator: "Kitchen", Rooms: []Room{{Name: "Kitchen"}, {Name: "Den"}}}
	for name, want := range map[string]bool{
		"Kitchen": true, "kitchen": true, "Den": true, "Kitchen + 1": true, "Kitchen + Den": true,
		"Kitchenette": false, "Office": false, "": false,
	} {
		eq(t, name, deviceIsGroup(name, g), want)
	}
}

func TestRecentlySaysWhereHowOftenAndNever(t *testing.T) {
	w := newWorld(t)
	setNow(t, time.Now())
	ctx := ctxT(t)
	ids := w.tracks(0, 3)
	for id, info := range tracksByID(ctx, ids) {
		if info == nil {
			t.Fatalf("no track %s", id)
		}
	}
	play := func(id, room string, ago time.Duration) {
		logEvent(ctx, EventRow{Kind: "play_started", TrackID: nullable(id), Zone: nullable(room), Source: nullable("test"),
			OccurredAt: time.Now().Add(-ago).Unix()})
	}
	play(ids[0], "Kitchen", 50*time.Minute)
	play(ids[1], "Den", 40*time.Minute)
	play(ids[0], "Den", 30*time.Minute)
	play(ids[2], "Porch", 20*time.Minute)
	play(ids[0], "Kitchen", 10*time.Minute)
	if _, err := Feedback(ctx, "spotify:track:"+ids[1], "Den", "skip-forever", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Feedback(ctx, "spotify:track:"+ids[2], "Porch", "love", ""); err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Root struct {
			Items []map[string]any `json:"items"`
		} `json:"root"`
	}
	decode(t, view(t, "recent", nil), &doc)
	rows := doc.Root.Items
	eq(t, "one row per track", len(rows), 3)
	title := func(id string) string { return w.spotify.Track(id).Name }
	// Newest play first.
	eq(t, "first", rows[0]["title"], title(ids[0]))
	eq(t, "where and how often", rows[0]["preview"], "Kitchen, Den · 3 plays")
	if _, has := rows[0]["badge"]; has {
		t.Error("a badge on a track that is not marked")
	}
	eq(t, "second", rows[1]["title"], title(ids[2]))
	eq(t, "played once: only where", rows[1]["preview"], "Porch")
	if _, has := rows[1]["badge"]; has {
		t.Error("a loved track is badged NEVER")
	}
	eq(t, "third", rows[2]["title"], title(ids[1]))
	eq(t, "never again", rows[2]["badge"], "NEVER")
	eq(t, "where", rows[2]["preview"], "Den")
}
