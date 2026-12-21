package spot

import (
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// viewCompact is view as a gateway with surface.compact.v1 asks for it.
func viewCompact(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	return viewWith(t, name, args, protocol.CapSheet, protocol.CapRich, capCompact)
}

// The compact Rooms tile: one line per room led by a small round button
// whose look says the room's state and whose label says it in words. No
// Play here; the rarer settings sit behind links.
func TestCompactRoomsTile(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	rooms := viewCompact(t, "rooms", nil)
	if strings.Contains(rooms, "Play here") {
		t.Fatalf("the compact tile still says Play here: %s", rooms)
	}
	eq(t, "small round buttons", strings.Count(rooms, `"size":"s"`), 4)
	for _, want := range []string{
		`"action_id":"here-kitchen"`, "Kitchen: idle. Click to start music here.",
		`"style":"link"`, "Move music…", "Group…", `"width":110`, `"wrap":true`,
	} {
		if !strings.Contains(rooms, want) {
			t.Fatalf("compact rooms has no %s: %s", want, rooms)
		}
	}

	// Choosing a room rings its button and says so in its label.
	mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "Porch"}))
	rooms = viewCompact(t, "rooms", nil)
	if !strings.Contains(rooms, "Porch: idle. Music you start plays here.") {
		t.Fatalf("the chosen room does not say so: %s", rooms)
	}
	eq(t, "rings", strings.Count(rooms, `"on":true`), 1)

	// Without the capability the tile is the one there was.
	if plain := viewRich(t, "rooms", nil); !strings.Contains(plain, "Play here") || strings.Contains(plain, `"style":"link"`) {
		t.Fatalf("the rich tile changed: %s", plain)
	}

	// The other speakers sheet opens from the footer link.
	if others := viewCompact(t, "rooms_sheet", map[string]any{"mode": "others"}); !strings.Contains(others, "Other speakers") {
		t.Fatalf("others sheet: %s", others)
	}
}

// Your music as six small covers across, up to shelfSize of them, a name
// under each, and links under them.
func TestCompactMusicTile(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	n := len(loadShelf(ctxT(t)).Six)
	music := viewCompact(t, "music", nil)
	eq(t, "small covers", strings.Count(music, `"size":"s"`), n)
	for _, want := range []string{`"columns":6`, "More…", `"lines":1`, `"style":"link"`} {
		if !strings.Contains(music, want) {
			t.Fatalf("compact music has no %s: %s", want, music)
		}
	}
	if rich := viewRich(t, "music", nil); strings.Contains(rich, `"style":"link"`) {
		t.Fatalf("the rich tile changed: %s", rich)
	}
}

// Find music: recent searches and artists as links, small thumbnails.
func TestCompactFindTile(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	mustOK(t, call(t, "find", "tap", false, map[string]any{"q": "glass"}))
	mustOK(t, call(t, "find", "tap", false, map[string]any{"q": "coast"}))
	find := viewCompact(t, "find", nil)
	for _, want := range []string{"Recent:", `"style":"link"`, `"image_size":"s"`} {
		if !strings.Contains(find, want) {
			t.Fatalf("compact find has no %s: %s", want, find)
		}
	}
}

// Recently: a thumbnail on each row and one line of who, where, how often.
func TestCompactRecentTile(t *testing.T) {
	newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	recent := viewCompact(t, "recent", nil)
	if !strings.Contains(recent, `"image_size":"s"`) || strings.Contains(recent, `"preview"`) {
		t.Fatalf("compact recent: %s", recent)
	}
}

// For you and the artist sheet draw in their compact form too.
func TestCompactForYouAndArtist(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	tick(t)
	if fy := viewCompact(t, "foryou", nil); strings.Contains(fy, `"type":"list"`) && strings.Contains(fy, "Play here") {
		t.Fatalf("for you: %s", fy)
	}
	mustOK(t, call(t, "target", "tap", false, map[string]any{"room": "Den"}))
	artist := w.spotify.Track(w.tracks(0, 1)[0])
	sheet := viewCompact(t, "artist", map[string]any{"id": artist.ArtistID, "name": artistName(t, w)})
	for _, want := range []string{"Top tracks", "Deeper cuts", "Rabbit hole", "Mix", "Queue top tracks", `"style":"link"`} {
		if !strings.Contains(sheet, want) {
			t.Fatalf("compact artist sheet has no %s: %s", want, sheet)
		}
	}
}

// A cover with no picture is a small round play button, which keeps to
// its cell, not a plain button as wide as its label.
func TestSmallCoverWithoutPicture(t *testing.T) {
	c := smallCover("pick-p-x", "A very long playlist name · Playlist", "", "Cover of it")
	for k, want := range map[string]any{"size": "s", "style": "round", "icon": "play"} {
		if c[k] != want {
			t.Fatalf("%s = %v, want %v: %v", k, c[k], want, c)
		}
	}
	if _, has := c["image"]; has {
		t.Fatalf("an image with no address: %v", c)
	}
	c = smallCover("pick-p-y", "Named · Playlist", "https://i.example.com/c.jpg", "Cover of it")
	if c["style"] != nil || c["icon"] != nil || c["size"] != "s" || c["image"] == nil {
		t.Fatalf("the picture cover changed: %v", c)
	}
}

// The group sheet leads each row with the room's name and follows it
// with a button as wide as its words, not a tracker's square.
func TestGroupSheetButtons(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	ids := w.tracks(0, 1)
	mustOK(t, call(t, "draft", "agent", true, map[string]any{"action": "new", "name": "Supper",
		"tracks": []map[string]any{{"query": "spotify:track:" + ids[0]}}}))
	mustOK(t, call(t, "play", "agent", true, map[string]any{"room": "Kitchen", "draft": "Supper"}))
	group := viewCompact(t, "rooms_sheet", map[string]any{"mode": "group"})
	if strings.Contains(group, `"square"`) {
		t.Fatalf("the group sheet still draws squares: %s", group)
	}
	for _, want := range []string{`"label":"Take out"`, `"label":"Add"`} {
		if !strings.Contains(group, want) {
			t.Fatalf("group sheet has no %s: %s", want, group)
		}
	}
}
