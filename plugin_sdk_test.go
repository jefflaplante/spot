package spot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/plugintest"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// The plugin as the SDK's checks see it: every tile for every kind of
// gateway, every sheet, all against the fakes.

// sheetArgs are the arguments each sheet is opened with from the tiles.
var sheetArgs = map[string][]map[string]any{
	"rooms_sheet":  {{"mode": "move"}, {"mode": "group"}},
	"draft":        {{"id": 1}, {"id": 99}},
	"target_sheet": {{"from": "aim-now"}, {"play": "spotify:album:nowhere", "name": "Some Album"}},
	"library":      {{"from": "music"}},
	"artist":       {{"id": "nobody", "name": "Nobody"}, {}},
}

// checkSheets draws every sheet with each of its arguments for every
// kind of gateway.
func checkSheets(t *testing.T) {
	t.Helper()
	p := NewPlugin(ctxT(t))
	for _, v := range p.Views {
		if !v.Sheet {
			continue
		}
		args, ok := sheetArgs[v.Name]
		if !ok {
			t.Errorf("sheet %s has no arguments to draw it with", v.Name)
		}
		for _, a := range args {
			for _, gw := range []string{"rich", "sheets", "legacy"} {
				plugintest.Draw(t, p, v.Name, a, plugintest.Gateways[gw]...)
			}
		}
	}
}

func TestPluginChecksSignedOut(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	if err := os.Remove(os.Getenv("SPOTIFY_TOKEN_PATH")); err != nil {
		t.Fatal(err)
	}
	resetForTest()
	plugintest.CheckPlugin(t, NewPlugin(ctxT(t)))
	// The timer still reads the rooms; what needs Spotify says why not.
	mustOK(t, call(t, "tick", "timer", false, nil))
	plugintest.CheckPlugin(t, NewPlugin(ctxT(t)))
	checkSheets(t)
	mustRefuse(t, call(t, "find", "agent", true, map[string]any{"q": "night"}), "not signed in")
}

func TestPluginChecksNothingPlaying(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	mustOK(t, call(t, "tick", "timer", false, nil))
	plugintest.CheckPlugin(t, NewPlugin(ctxT(t)))
	checkSheets(t)
}

func TestPluginChecksSomethingPlaying(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	ids := w.tracks(0, 3)
	w.sonos.Start("Kitchen", ids...)
	w.sonos.Join("Kitchen", "Den")
	w.spotify.PlayOn("Desk Laptop")
	mustOK(t, call(t, "draft", "agent", true, map[string]any{"action": "new", "name": "Supper", "why": "for the stove",
		"tracks": []map[string]any{{"query": "spotify:track:" + ids[0], "reason": "starts warm"}, {"query": "spotify:track:" + ids[1]}}}))
	mustOK(t, call(t, "find", "tap", false, map[string]any{"q": "night"}))
	mustOK(t, call(t, "tick", "timer", false, nil))
	plugintest.CheckPlugin(t, NewPlugin(ctxT(t)))
	checkSheets(t)
	// An artist the search found has a sheet of its own.
	if st := loadFind(ctxT(t)); len(st.Artists) > 0 {
		_, id := uriKind(st.Artists[0].URI)
		for _, gw := range []string{"rich", "sheets", "legacy"} {
			plugintest.Draw(t, NewPlugin(ctxT(t)), "artist", map[string]any{"id": id, "name": st.Artists[0].Name}, plugintest.Gateways[gw]...)
		}
	}
}

// TestCallsSettleAsTheyDid holds the plugin to what the SDK leaves to it:
// a write always says what it changed, a refusal of a write still does,
// and a local fault is a protocol failure.
func TestCallsSettleAsTheyDid(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	w.sonos.Start("Kitchen", w.tracks(0, 3)...)
	mustOK(t, call(t, "tick", "timer", false, nil))

	res := mustOK(t, call(t, "tick", "timer", false, nil))
	if res.Changed == nil || len(res.Changed) != 0 {
		t.Fatalf("a quiet round should say it changed nothing, not leave it to the SDK: %#v", res.Changed)
	}
	res = call(t, "play", "agent", false, map[string]any{"room": "Kitchen", "what": "mix"})
	if res.OK || res.NextTickSeconds == 0 || !hasString(res.Changed, "limits") {
		t.Fatalf("a refused write still says what it changed and when to come back: %+v", res)
	}
	if res := call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "level": "33"}); !res.OK {
		t.Fatalf("a level given as a string: %+v", res)
	}
	if res := call(t, "queue", "tap", false, map[string]any{"action": "remove", "room": "Kitchen", "position": "2"}); !res.OK {
		t.Fatalf("a position given as a string: %+v", res)
	}
	if res := call(t, "rooms_set", "tap", false, map[string]any{"play_in": "Kitchen, Den"}); !res.OK {
		t.Fatalf("rooms given as one string: %+v", res)
	}
	mustRefuse(t, call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "level": 20, "loud": true}), `unknown argument "loud"`)

	// The database cannot be opened: that is spot's own fault, not
	// something the agent is told to try again.
	t.Setenv("SPOT_DB_PATH", filepath.Join(os.DevNull, "spot.db"))
	resetForTest()
	if _, err := NewPlugin(ctxT(t)).Call("history", nil, protocol.CallContext{Origin: protocol.OriginAgent}); err == nil {
		t.Fatal("a database that cannot be opened should be a protocol failure")
	}
}

// TestThroughTheGateway runs the built binary the way the gateway does,
// pointed at the fakes by its config entry's environment.
func TestThroughTheGateway(t *testing.T) {
	if testing.Short() {
		t.Skip("builds spot")
	}
	w := newWorld(t)
	w.sonos.Start("Kitchen", w.tracks(0, 3)...)
	// Build first: with HOME in a temporary directory, go would fill a
	// module cache there whose read-only files the test cannot clean up.
	bin := plugintest.Build(t, "./cmd/spot")
	home := t.TempDir()
	t.Setenv("HOME", home)
	env := map[string]string{"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_DATA_HOME": filepath.Join(home, ".local", "share")}
	for _, k := range []string{"SPOTIFY_TOKEN_PATH", "SPOT_DB_PATH", "SPOT_CONFIG", "SONOS_HOST", "SPOTIFY_API_URL",
		"SPOTIFY_TOKEN_URL", "SPOTIFY_AUTH_URL", "SPOTIFY_ID", "SPOTIFY_SECRET"} {
		env[k] = os.Getenv(k)
	}
	g := &plugintest.Gateway{Path: bin, Name: "spot", Env: env}

	m, err := g.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Tools) != 29 || len(m.Views) != 14 {
		t.Fatalf("manifest has %d tools and %d views", len(m.Tools), len(m.Views))
	}
	// The timer reads the rooms and says when to come back.
	res, err := g.Tick("tick")
	if err != nil || !res.OK || res.NextTickSeconds <= 0 || res.NextTickSeconds > 15 || !contains(res.Changed, "now") {
		t.Fatalf("tick: %+v %v", res, err)
	}
	// The agent asks what plays.
	res, err = g.Agent("now", nil, true)
	if err != nil || !res.OK || !strings.Contains(res.Content, "Kitchen") {
		t.Fatalf("now: %+v %v", res, err)
	}
	// A tap on the tile's slider.
	res, err = g.Tap("volume", map[string]any{"room": "Kitchen", "level": 37})
	if err != nil || !res.OK || w.sonos.Volume("Kitchen") != 37 || !contains(res.Changed, "rooms") {
		t.Fatalf("tap: %+v %v", res, err)
	}
	// A refusal is ok false with exit status 0.
	res, err = g.Agent("play", map[string]any{"room": "Den", "what": "mix"}, false)
	if err != nil || res.OK || !strings.Contains(res.Error, "conversation") {
		t.Fatalf("refusal: %+v %v", res, err)
	}
	if res, err = g.Tap("tick", nil); err != nil || res.OK {
		t.Fatalf("a tap on the timer's tool: %+v %v", res, err)
	}
	// paths names the files the run uses.
	res, err = g.Agent("paths", nil, false)
	if err != nil || !res.OK || !strings.Contains(res.Content, os.Getenv("SPOT_DB_PATH")) || !strings.Contains(res.Content, "run as: conduit plugin") {
		t.Fatalf("paths: %+v %v", res, err)
	}
	// A current gateway gets the page as designed.
	v, err := g.View("now", nil)
	if err != nil || v.Detail == "" || v.Column != 1 || !strings.Contains(string(mustJSON(t, v.Root)), `"style":"chip"`) {
		t.Fatalf("view: %+v %v", v, err)
	}
	if v, err = g.View("draft", map[string]any{"id": 7}); err != nil || !strings.Contains(string(mustJSON(t, v.Root)), "gone") {
		t.Fatalf("sheet: %+v %v", v, err)
	}
	// One from before view requests gets what it draws.
	g.Legacy = true
	for _, name := range tileViews {
		v, err := g.View(name, nil)
		if err != nil || v.Detail != "" {
			t.Fatalf("legacy %s: %+v %v", name, v, err)
		}
		if raw := string(mustJSON(t, v.Root)); strings.Contains(raw, `"sheet":`) || strings.Contains(raw, `"style":"chip"`) {
			t.Errorf("legacy %s: %s", name, raw)
		}
	}
}

func contains(list []string, s string) bool { return hasString(list, s) }

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// goldenState is an invented household, saved as the timer would save it:
// the tiles draw from it and from nothing else.
func goldenState(t *testing.T) {
	t.Helper()
	ctx := ctxT(t)
	readAt := time.Date(2031, 3, 4, 18, 30, 0, 0, time.UTC)
	track := func(id, title, artist, album string, ms int64) TrackView {
		return TrackView{ID: id, Title: title, Artist: artist, Album: album,
			ImageURL: "https://covers.example.com/" + id + ".jpg", DurationMS: ms}
	}
	kite := track("trk001", "Kite Season", "Paper Lanterns", "Slow Harbor", 178000)
	queue := []TrackView{kite,
		track("trk002", "Paper Boats", "Paper Lanterns", "Slow Harbor", 201000),
		track("trk003", "Good Company", "The Low Tide Choir", "Saltbox", 189000),
		{Title: "Harbor Lights", Artist: "The Night Ferry", DurationMS: 240000}}
	st := &PluginState{
		Household: &Household{ReadAt: readAt,
			Groups: []Group{
				{ID: "g1", Coordinator: "Kitchen", State: "playing", Track: &kite, PositionMS: 61000, QueuePos: 1, QueueLen: 4, Volume: 30,
					Rooms: []Room{{Name: "Kitchen", UUID: "u-kitchen", Volume: 30}, {Name: "Den", UUID: "u-den", Volume: 22, Muted: true}}},
				{ID: "g2", Coordinator: "Living Room", State: "playing", Source: "tv", SourceName: "TV", Volume: 18,
					Rooms: []Room{{Name: "Living Room", UUID: "u-living", Volume: 18}}},
				{ID: "g3", Coordinator: "Study", State: "idle", Volume: 12,
					Rooms: []Room{{Name: "Study", UUID: "u-study", Volume: 12}}},
			},
			Connect: []ConnectDevice{{ID: "d1", Name: "Pocket Phone", Type: "Smartphone", Volume: 60},
				{ID: "d2", Name: "Desk Laptop", Type: "Computer", Volume: 45, Active: true}}},
		Focus:     "Kitchen",
		Queue:     &QueueView{Rooms: []string{"Kitchen", "Den"}, Position: 1, Tracks: queue},
		Playlists: []string{"Saturday cooking", "Morning light"},
		HeadTrack: "trk001|Kite Season", HeadPlaying: true, HeadPos: 61000, HeadAt: readAt,
	}
	if err := SaveState(ctx, stateKey, st); err != nil {
		t.Fatal(err)
	}
	pick := func(kind, id, name, by string) Pick {
		return Pick{URI: "spotify:" + kind + ":" + id, Kind: kind, Name: name, By: by, Image: "https://covers.example.com/" + id + ".jpg", Tracks: 12}
	}
	shelf := &shelfState{BuiltAt: readAt, TriedAt: readAt,
		Six: []Pick{pick("playlist", "pl1", "Saturday cooking", ""), pick("album", "al1", "Slow Harbor", "Paper Lanterns"),
			pick("playlist", "pl2", "Morning light", "Tide Tables"), pick("album", "al2", "Saltbox", "The Low Tide Choir"),
			pick("playlist", "pl3", "Greenhouse", ""), pick("album", "al3", "Kindling", "Marrow & Pine")}}
	shelf.More = shelf.Six
	if err := SaveState(ctx, shelfKey, shelf); err != nil {
		t.Fatal(err)
	}
	find := &findState{Query: "night", At: readAt, Searches: []string{"night", "harbor", "lanterns"},
		Artists:   []Pick{{URI: "spotify:artist:ar1", Kind: "artist", Name: "Glasshouse Radio", Image: "https://covers.example.com/ar1.jpg"}},
		Albums:    []Pick{pick("album", "al9", "Night Signal", "Glasshouse Radio")},
		Playlists: []Pick{pick("playlist", "pl9", "Night drive", "Tide Tables")},
		Tracks:    []TrackView{track("trk036", "Night Signal", "Glasshouse Radio", "Night Signal", 214000)}}
	if err := SaveState(ctx, findKey, find); err != nil {
		t.Fatal(err)
	}
}

// TestGoldenTiles fixes the main tiles as a current gateway and a gateway
// from before view requests get them. UPDATE_GOLDEN=1 writes the files.
func TestGoldenTiles(t *testing.T) {
	newWorld(t)
	setNow(t, time.Date(2031, 3, 4, 18, 31, 0, 0, time.UTC))
	goldenState(t)
	p := NewPlugin(ctxT(t))
	for _, name := range []string{"now", "now_compact", "music", "find", "rooms", "next"} {
		plugintest.Golden(t, name+"-rich", plugintest.Draw(t, p, name, nil, plugin.AllCapabilities...))
		plugintest.Golden(t, name+"-legacy", plugintest.Draw(t, p, name, nil))
	}
	plugintest.Golden(t, "rooms-sheets", plugintest.Draw(t, p, "rooms", nil, protocol.CapSheet))
	plugintest.Golden(t, "target_sheet-rich", plugintest.Draw(t, p, "target_sheet", map[string]any{"from": "aim-now"}, plugin.AllCapabilities...))
}
