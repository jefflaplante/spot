package spot

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/plugintest"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// call runs one tool as the gateway would.
func call(t *testing.T, tool, origin string, interactive bool, args any) *plugin.Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cc := protocol.CallContext{Origin: origin, Principal: protocol.PrincipalOwner, Interactive: &interactive}
	res, err := NewPlugin(ctxT(t)).Call(tool, raw, cc)
	if err != nil {
		t.Fatalf("%s: a protocol failure: %v", tool, err)
	}
	return res
}

func mustOK(t *testing.T, res *plugin.Result) *plugin.Result {
	t.Helper()
	if !res.OK {
		t.Fatalf("call failed: %s", res.Error)
	}
	return res
}

func mustRefuse(t *testing.T, res *plugin.Result, word string) {
	t.Helper()
	if res.OK {
		t.Fatalf("call was allowed: %s", res.Content)
	}
	if !strings.Contains(res.Error, word) {
		t.Fatalf("refusal %q does not mention %q", res.Error, word)
	}
}

// view draws a view and returns it as JSON text, after checking its shape.
func view(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	return viewWith(t, name, args, protocol.CapSheet)
}

// viewRich is view as a gateway with surface.rich.v1 asks for it.
func viewRich(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	return viewWith(t, name, args, protocol.CapSheet, protocol.CapRich)
}

func viewWith(t *testing.T, name string, args map[string]any, supports ...string) string {
	t.Helper()
	res := plugintest.Draw(t, NewPlugin(ctxT(t)), name, args, supports...)
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Root map[string]any `json:"root"`
	}
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	checkNode(t, name, back.Root, ids)
	return string(out)
}

// checkNode holds a scene to the rules the gateway checks that are easy
// to break here: known node types, required properties, unique ids, and
// the shape of a slider's and a button's call.
func checkNode(t *testing.T, where string, n map[string]any, ids map[string]bool) {
	t.Helper()
	typ, _ := n["type"].(string)
	need := func(keys ...string) {
		for _, k := range keys {
			if _, ok := n[k]; !ok {
				t.Errorf("%s: a %s node has no %s: %v", where, typ, k, n)
			}
		}
	}
	unique := func(id string) {
		if id == "" || len(id) > 58 {
			t.Errorf("%s: bad id %q", where, id)
		}
		if ids[id] {
			t.Errorf("%s: id %q is used twice", where, id)
		}
		ids[id] = true
	}
	switch typ {
	case "stack", "grid":
		kids, _ := n["children"].([]any)
		if len(kids) == 0 {
			t.Errorf("%s: an empty %s", where, typ)
		}
		for _, k := range kids {
			checkNode(t, where, k.(map[string]any), ids)
		}
	case "text":
		if s, _ := n["value"].(string); s == "" {
			t.Errorf("%s: empty text", where)
		}
	case "divider":
	case "image":
		need("url", "alt")
		for _, k := range []string{"path", "media", "media_type", "w", "h"} {
			if _, ok := n[k]; ok {
				t.Errorf("%s: an image may only name a url, not %s", where, k)
			}
		}
	case "progress":
		need("value", "playhead")
		ph := n["playhead"].(map[string]any)
		for _, k := range []string{"position_ms", "duration_ms", "playing", "as_of"} {
			if _, ok := ph[k]; !ok {
				t.Errorf("%s: playhead has no %s", where, k)
			}
		}
		if _, err := time.Parse("2006-01-02T15:04:05Z", ph["as_of"].(string)); err != nil {
			t.Errorf("%s: as_of %v is not UTC RFC 3339", where, ph["as_of"])
		}
	case "slider":
		need("id", "value", "plugin")
		unique(n["id"].(string))
		args := n["plugin"].(map[string]any)["args"].(map[string]any)
		found := false
		for _, v := range args {
			if s, ok := v.(string); ok && strings.Contains(s, "{{") {
				if s != "{{input.value}}" {
					t.Errorf("%s: slider argument %q", where, s)
				}
				found = true
			}
		}
		if !found {
			t.Errorf("%s: slider %v passes no value", where, n["id"])
		}
	case "icon":
		need("name")
	case "action":
		need("action_id", "label")
		unique(n["action_id"].(string))
		if sheet, ok := n["sheet"].(map[string]any); ok {
			// A button that opens a sheet does only that.
			if _, both := n["plugin"]; both || sheet["view"] == nil || n["form"] != nil {
				t.Errorf("%s: sheet button %v", where, n)
			}
			break
		}
		need("plugin")
		_, hasForm := n["form"]
		for k, v := range n["plugin"].(map[string]any)["args"].(map[string]any) {
			switch x := v.(type) {
			case string:
				if strings.Contains(x, "{{") && !(hasForm && strings.HasPrefix(x, "{{form.")) {
					t.Errorf("%s: button argument %s=%q uses a template", where, k, x)
				}
			case float64, bool, nil:
			default:
				t.Errorf("%s: button argument %s is a %T", where, k, v)
			}
		}
	case "list":
		need("id", "items")
		unique(n["id"].(string))
		rows := map[string]bool{}
		for _, it := range n["items"].([]any) {
			row := it.(map[string]any)
			id, _ := row["id"].(string)
			if id == "" || rows[id] || row["title"] == nil || row["title"] == "" {
				t.Errorf("%s: bad row %v", where, row)
			}
			rows[id] = true
		}
	case "timeline":
		need("events")
	default:
		t.Errorf("%s: node type %q is not one the gateway knows for sure", where, typ)
	}
}

func decode(t *testing.T, doc string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(doc), v); err != nil {
		t.Fatal(err)
	}
}

func setNow(t *testing.T, now time.Time) {
	t.Helper()
	old := pluginNow
	pluginNow = func() time.Time { return now }
	t.Cleanup(func() { pluginNow = old })
}

func TestManifestIsWellFormed(t *testing.T) {
	p := NewPlugin(ctxT(t))
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Protocol int
		Name     string
		Guide    string
		Tools    []struct {
			Name, Description, Effect string
			InputSchema               map[string]any `json:"input_schema"`
			Changes                   []string
		}
		Views []struct {
			Name  string
			Sheet bool
		}
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	eq(t, "protocol", m.Protocol, 1)
	eq(t, "name", m.Name, "spot")
	if len(m.Guide) > 4000 {
		t.Fatalf("guide is %d characters", len(m.Guide))
	}
	views := map[string]bool{}
	for _, v := range m.Views {
		views[v.Name] = true
	}
	for _, want := range []string{"now", "now_compact", "rooms", "next", "foryou", "recent", "limits", "rooms_sheet", "draft"} {
		if !views[want] {
			t.Errorf("no view %s", want)
		}
	}
	writes := map[string]bool{}
	for _, tool := range m.Tools {
		if tool.InputSchema["type"] != "object" || tool.Description == "" {
			t.Errorf("tool %s: bad schema or description", tool.Name)
		}
		writes[tool.Name] = tool.Effect == "write"
		for _, ch := range tool.Changes {
			if !views[ch] {
				t.Errorf("tool %s changes an unknown view %s", tool.Name, ch)
			}
		}
	}
	for _, read := range []string{"now", "rooms", "search", "history", "stats", "top", "recent", "playlists", "mix", "daily", "fresh", "deeper", "rabbithole"} {
		if w, ok := writes[read]; !ok || w {
			t.Errorf("%s should be a read tool", read)
		}
	}
	for _, write := range []string{"play", "transport", "volume", "rooms_set", "rooms_move", "queue", "feedback", "mark", "like", "draft", "playlist", "tick"} {
		if !writes[write] {
			t.Errorf("%s should be a write tool", write)
		}
	}
}

func TestTheAgentNeverStartsMusicOnItsOwn(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))

	mustRefuse(t, call(t, "play", "agent", false, map[string]any{"room": "Kitchen", "playlist": "Saturday cooking"}), "conversation")
	mustRefuse(t, call(t, "play", "timer", false, map[string]any{"room": "Kitchen", "what": "mix"}), "conversation")
	if _, _, state := w.sonos.Playing("Kitchen"); state == "PLAYING" {
		t.Fatal("music started")
	}

	// Paused music is not resumed, a room is not added, music is not moved.
	w.sonos.Start("Kitchen", w.tracks(0, 3)...)
	mustOK(t, call(t, "transport", "agent", false, map[string]any{"action": "pause", "room": "Kitchen"}))
	mustRefuse(t, call(t, "transport", "agent", false, map[string]any{"action": "resume", "room": "Kitchen"}), "conversation")
	mustOK(t, call(t, "transport", "tap", false, map[string]any{"action": "resume", "room": "Kitchen"}))
	mustRefuse(t, call(t, "rooms_set", "agent", false, map[string]any{"play_in": []string{"Kitchen", "Den"}}), "conversation")
	mustRefuse(t, call(t, "rooms_move", "agent", false, map[string]any{"to": "Den"}), "conversation")
	eq(t, "groups", fmt.Sprint(w.sonos.Groups()), "[[Den] [Kitchen] [Porch] [Study]]")

	// With the owner there it plays, but does not replace without a yes.
	mustRefuse(t, call(t, "play", "agent", true, map[string]any{"room": "Kitchen", "playlist": "Saturday cooking"}), "replace")
	res := mustOK(t, call(t, "play", "agent", true, map[string]any{"room": "Kitchen", "playlist": "Saturday cooking", "replace": true}))
	if !hasString(res.Changed, "now") || res.NextTickSeconds <= 0 || res.NextTickSeconds > 5 {
		t.Fatalf("changed %v, next tick %v", res.Changed, res.NextTickSeconds)
	}
	eq(t, "queue", w.sonos.Queue("Kitchen"), w.spotify.PlaylistByName("Saturday cooking").TrackIDs)

	// Not in quiet hours, even when asked; a tap still can.
	setNow(t, at(23, 0))
	mustRefuse(t, call(t, "play", "agent", true, map[string]any{"room": "Den", "what": "mix"}), "quiet hours")
	mustOK(t, call(t, "play", "tap", false, map[string]any{"room": "Den", "playlist": "Morning light"}))

	acts, _ := RecentActions(ctxT(t), 20)
	refused := 0
	for _, a := range acts {
		if a.Outcome == "refused" {
			refused++
		}
	}
	if refused < 6 {
		t.Fatalf("%d refusals on record, want every one: %+v", refused, acts)
	}
}

func TestTheAgentsVolumeIsCappedAndATapIsNot(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	w.sonos.SetVolume("Kitchen", 20)

	res := mustOK(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "level": 80}))
	eq(t, "agent volume", w.sonos.Volume("Kitchen"), 40)
	if !strings.Contains(res.Content, "loudest") {
		t.Fatalf("the cap is not reported: %s", res.Content)
	}
	// A slider gives a number that may not be whole.
	mustOK(t, call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "level": 71.0}))
	eq(t, "tap volume", w.sonos.Volume("Kitchen"), 71)
	mustRefuse(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "level": 90}), "limit")
	mustOK(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "change": -11}))
	eq(t, "lowered to the cap", w.sonos.Volume("Kitchen"), 40)
	mustOK(t, call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "level": 66}))

	// Starting music in a loud room turns it down first.
	res = mustOK(t, call(t, "play", "agent", true, map[string]any{"room": "Kitchen", "playlist": "Morning light"}))
	eq(t, "capped before playing", w.sonos.Volume("Kitchen"), 40)
	if !strings.Contains(res.Content, "turned down") {
		t.Fatalf("not reported: %s", res.Content)
	}

	// Quiet hours: down is fine, up is not, and unmuting is not.
	setNow(t, at(23, 30))
	mustOK(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "level": 10}))
	mustRefuse(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "level": 15}), "quiet hours")
	mustOK(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "mute": true}))
	mustRefuse(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "mute": false}), "quiet hours")
	mustOK(t, call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "group": true, "mute": false}))
	if w.sonos.Muted("Kitchen") {
		t.Fatal("the tap did not unmute")
	}
}

func TestABrokenConfigAllowsTheAgentNothing(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	if err := os.WriteFile(os.Getenv("SPOT_CONFIG"), []byte(`{"agent": {"max_volume": "loud"`), 0600); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, call(t, "volume", "agent", true, map[string]any{"room": "Kitchen", "level": 5}), "config")
	mustRefuse(t, call(t, "play", "agent", true, map[string]any{"room": "Kitchen", "what": "mix"}), "config")
	mustOK(t, call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "level": 33}))
	eq(t, "tap", w.sonos.Volume("Kitchen"), 33)
	if !strings.Contains(view(t, "limits", nil), "cannot be read") {
		t.Fatal("the limits tile does not say the config is broken")
	}
}

func TestDeletingAPlaylistNeedsTheOwnersYes(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	args := func(confirm string) map[string]any {
		m := map[string]any{"action": "delete", "playlist": "Morning light"}
		if confirm != "" {
			m["confirm"] = confirm
		}
		return m
	}
	mustRefuse(t, call(t, "playlist", "agent", false, args("Morning light")), "yes")
	mustRefuse(t, call(t, "playlist", "agent", true, args("")), "confirm")
	mustRefuse(t, call(t, "playlist", "agent", true, args("Saturday cooking")), "confirm")
	if w.spotify.PlaylistByName("Morning light") == nil {
		t.Fatal("deleted without a yes")
	}
	mustOK(t, call(t, "playlist", "agent", true, args("Morning light")))
	if w.spotify.PlaylistByName("Morning light") != nil {
		t.Fatal("not deleted")
	}

	// Making, filling and saving are free, in or out of a conversation.
	ids := w.tracks(3, 2)
	res := mustOK(t, call(t, "draft", "agent", false, map[string]any{"action": "new", "name": "Porch evening", "why": "slow ones",
		"tracks": []map[string]any{{"query": "spotify:track:" + ids[0], "reason": "opens gently"}, {"query": "spotify:track:" + ids[1]}}}))
	if !hasString(res.Changed, "foryou") {
		t.Fatalf("changed: %v", res.Changed)
	}
	mustOK(t, call(t, "draft", "agent", false, map[string]any{"action": "save", "draft": "Porch evening"}))
	pl := w.spotify.PlaylistByName("Porch evening")
	if pl == nil {
		t.Fatal("the draft was not saved")
	}
	eq(t, "saved tracks", pl.TrackIDs, ids)
	mustOK(t, call(t, "draft", "agent", false, map[string]any{"action": "delete", "draft": 1}))
	if w.spotify.PlaylistByName("Porch evening") == nil {
		t.Fatal("deleting a draft deleted the playlist")
	}
}

func TestArgumentsAreChecked(t *testing.T) {
	newWorld(t)
	mustRefuse(t, call(t, "volume", "tap", false, map[string]any{"room": "Kitchen", "levle": 20}), "levle")
	mustRefuse(t, call(t, "play", "tap", false, map[string]any{"room": "Kitchen"}), "exactly one")
	mustRefuse(t, call(t, "tick", "agent", true, nil), "not available to the agent")
	mustRefuse(t, call(t, "tick", "tap", false, nil), "may not be called from origin tap")
	mustRefuse(t, call(t, "nope", "tap", false, nil), `no tool named "nope"`)
}

func TestTheTimerKeepsTheTilesAndSaysWhenToComeBack(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))

	// Before anything was read, every view still draws.
	for _, name := range tileViews {
		view(t, name, nil)
	}

	res := mustOK(t, call(t, "tick", "timer", false, nil))
	eq(t, "idle rhythm", res.NextTickSeconds, 120.0)
	if !hasString(res.Changed, "rooms") {
		t.Fatalf("the rooms tile was not drawn: %v", res.Changed)
	}
	if !strings.Contains(view(t, "now", nil), "Nothing is playing") {
		t.Fatal("now should be empty")
	}

	ids := w.tracks(0, 4)
	w.sonos.Start("Kitchen", ids...)
	w.sonos.Join("Kitchen", "Den")
	res = mustOK(t, call(t, "tick", "timer", false, nil))
	if res.NextTickSeconds > 15 || res.NextTickSeconds < 1 {
		t.Fatalf("next tick while playing: %v", res.NextTickSeconds)
	}
	for _, want := range []string{"now", "now_compact", "rooms", "next", "recent"} {
		if !hasString(res.Changed, want) {
			t.Errorf("%s did not change: %v", want, res.Changed)
		}
	}
	title := w.spotify.Track(ids[0]).Name
	now := view(t, "now", nil)
	for _, want := range []string{title, "playhead", `"pause"`, "vol-now", "Kitchen · Den"} {
		if !strings.Contains(now, want) {
			t.Errorf("now lacks %s: %s", want, now)
		}
	}
	if !strings.Contains(view(t, "recent", nil), title) {
		t.Error("the play is not in Recently")
	}
	next := view(t, "next", nil)
	if strings.Contains(next, `"title":"`+title+`"`) || !strings.Contains(next, w.spotify.Track(ids[1]).Name) {
		t.Errorf("up next should start after the track playing: %s", next)
	}

	// Nothing new: nothing is redrawn, so the bar is the client's to move.
	res = mustOK(t, call(t, "tick", "timer", false, nil))
	if len(res.Changed) != 0 {
		t.Fatalf("a quiet round redrew %v", res.Changed)
	}

	// Near the end of the track the timer asks to come back just after it.
	left := w.spotify.TrackLength(ids[0]) - 4*time.Second
	w.clock.Advance(left)
	res = mustOK(t, call(t, "tick", "timer", false, nil))
	if res.NextTickSeconds < 4 || res.NextTickSeconds > 6 {
		t.Fatalf("next tick near the end: %v", res.NextTickSeconds)
	}
	if !hasString(res.Changed, "now") {
		t.Fatal("a playhead that jumped was not redrawn")
	}
}

func TestDailyAndFreshAreRebuiltInTheMorning(t *testing.T) {
	newWorld(t)
	// Lists that were never built are built by the first round of the
	// timer, whatever the hour: a new install does not wait for morning.
	setNow(t, at(1, 30))
	res := mustOK(t, call(t, "tick", "timer", false, nil))
	if loadBuilt(ctxT(t), dailyKey) == nil {
		t.Fatal("the first round did not build the lists")
	}
	eq(t, "the day is on record", loadBuiltMark(ctxT(t)).Day, at(1, 30).Format("2006-01-02"))
	if !hasString(res.Changed, "foryou") {
		t.Fatalf("changed: %v", res.Changed)
	}
	if !strings.Contains(view(t, "foryou", nil), "play-daily") {
		t.Fatal("no Daily card")
	}
	first := loadBuilt(ctxT(t), dailyKey).BuiltAt

	// From then on: once a day, after six.
	setNow(t, at(5, 30))
	mustOK(t, call(t, "tick", "timer", false, nil))
	setNow(t, at(9, 0))
	mustOK(t, call(t, "tick", "timer", false, nil))
	if !loadBuilt(ctxT(t), dailyKey).BuiltAt.Equal(first) {
		t.Fatal("built twice in a day")
	}
	next := at(5, 30).AddDate(0, 0, 1)
	setNow(t, next)
	mustOK(t, call(t, "tick", "timer", false, nil))
	if !loadBuilt(ctxT(t), dailyKey).BuiltAt.Equal(first) {
		t.Fatal("rebuilt before six the next day")
	}
	next = at(6, 1).AddDate(0, 0, 1)
	setNow(t, next)
	mustOK(t, call(t, "tick", "timer", false, nil))
	if !loadBuilt(ctxT(t), dailyKey).BuiltAt.Equal(next) {
		t.Fatal("not rebuilt after six the next day")
	}
	// A tap plays it.
	mustOK(t, call(t, "play", "tap", false, map[string]any{"room": "Study", "what": "daily"}))
}

func TestAFailedBuildIsSaidOnTheForYouTile(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(8, 0))
	// Spotify cannot be reached with a sign-in: no token.
	if err := os.Remove(os.Getenv("SPOTIFY_TOKEN_PATH")); err != nil {
		t.Fatal(err)
	}
	resetForTest()
	res := mustOK(t, call(t, "tick", "timer", false, nil))
	if loadBuilt(ctxT(t), dailyKey) != nil {
		t.Fatal("built without Spotify")
	}
	tile := view(t, "foryou", nil)
	if !strings.Contains(tile, "Could not make today's lists: spot is not signed in to Spotify") {
		t.Fatalf("the tile does not say why: %s", tile)
	}
	if !hasString(res.Changed, "foryou") {
		t.Fatalf("the tile was not redrawn: %v", res.Changed)
	}
	if why := ListsFailure(ctxT(t)); len(why) > 150 || strings.Contains(why, "\n") {
		t.Fatalf("not a short reason: %q", why)
	}
	if !strings.Contains(tile, "dismiss-lists-note") {
		t.Fatalf("the note has no Dismiss button: %s", tile)
	}

	// Dismissed, the note stays away while the reason is the same.
	res = mustOK(t, call(t, "dismiss", "tap", false, map[string]any{"what": "lists_note"}))
	if !hasString(res.Changed, "foryou") {
		t.Fatalf("the tile was not redrawn: %v", res.Changed)
	}
	if tile := view(t, "foryou", nil); strings.Contains(tile, "Could not make") {
		t.Fatalf("the note stayed after Dismiss: %s", tile)
	}
	// Another reason is shown again; then the first one is put back as it
	// was, for the rest of the test.
	var m builtMark
	first := ""
	_ = UpdateState(ctxT(t), builtKey, &m, func(bool) error { first, m.Error = m.Error, "another reason"; return nil })
	if !strings.Contains(view(t, "foryou", nil), "Could not make today's lists: another reason") {
		t.Fatal("a new reason was not shown")
	}
	_ = UpdateState(ctxT(t), builtKey, &m, func(bool) error { m.Error, m.Dismissed = first, ""; return nil })

	// Not tried again at once; after half an hour it is, and a build
	// that works clears the note.
	token := os.Getenv("SPOTIFY_TOKEN_PATH")
	if err := os.WriteFile(token, []byte(`{"access_token":"fake-access","token_type":"Bearer","refresh_token":"fake-refresh","expiry":"2099-01-01T00:00:00Z"}`), 0600); err != nil {
		t.Fatal(err)
	}
	resetForTest()
	setNow(t, at(8, 10))
	mustOK(t, call(t, "tick", "timer", false, nil))
	if loadBuilt(ctxT(t), dailyKey) != nil {
		t.Fatal("tried again within half an hour")
	}
	setNow(t, at(8, 31))
	mustOK(t, call(t, "tick", "timer", false, nil))
	if loadBuilt(ctxT(t), dailyKey) == nil {
		t.Fatal("not built once Spotify was back")
	}
	if tile := view(t, "foryou", nil); strings.Contains(tile, "Could not make") || !strings.Contains(tile, "play-daily") {
		t.Fatalf("the note stayed after a build that worked: %s", tile)
	}
	eq(t, "failure cleared", ListsFailure(ctxT(t)), "")
	_ = w
}

func TestTilesAndSheetsDrawWhatPlays(t *testing.T) {
	w := newWorld(t)
	setNow(t, at(15, 0))
	ids := w.tracks(0, 3)
	mustOK(t, call(t, "draft", "agent", true, map[string]any{"action": "new", "name": "Supper", "why": "for the stove",
		"tracks": []map[string]any{
			{"query": "spotify:track:" + ids[0], "reason": "starts warm"},
			{"query": "spotify:track:" + ids[1], "reason": "keeps the pace"},
			{"query": "spotify:track:" + ids[2]}}}))
	mustOK(t, call(t, "play", "agent", true, map[string]any{"room": "Kitchen", "draft": "Supper"}))
	w.spotify.PlayOn("Desk Laptop")

	if now := view(t, "now", nil); !strings.Contains(now, "from “Supper”") || !strings.Contains(now, "The agent: ") {
		t.Errorf("now does not say where the music came from: %s", now)
	}
	if next := view(t, "next", nil); !strings.Contains(next, "The agent: keeps the pace") {
		t.Errorf("up next lacks the reason: %s", next)
	}
	rooms := view(t, "rooms", nil)
	for _, want := range []string{"vol-kitchen", "vol-study", "Other speakers", "rooms_sheet", `"id":"arrange"`, `"column":2`} {
		if !strings.Contains(rooms, want) {
			t.Errorf("rooms lacks %s", want)
		}
	}
	if s := view(t, "rooms_sheet", map[string]any{"mode": "group"}); !strings.Contains(s, `"toggle":"Den"`) {
		t.Errorf("group sheet: %s", s)
	}
	if s := view(t, "rooms_sheet", map[string]any{"mode": "move"}); !strings.Contains(s, `"to":"Den"`) || strings.Contains(s, `"to":"Kitchen"`) {
		t.Errorf("move sheet: %s", s)
	}
	if s := view(t, "draft", map[string]any{"id": 1}); !strings.Contains(s, "starts warm") || !strings.Contains(s, "Save to Spotify") {
		t.Errorf("draft sheet: %s", s)
	}
	if s := view(t, "draft", map[string]any{"id": 99}); !strings.Contains(s, "gone") {
		t.Errorf("a missing draft: %s", s)
	}
	if s := view(t, "limits", nil); !strings.Contains(s, "10 PM to 7 AM") || !strings.Contains(s, "Played Supper") {
		t.Errorf("limits: %s", s)
	}
	view(t, "foryou", nil)
	view(t, "now_compact", nil)
	for _, gone := range []string{`"chip"`, `"image":{`, `"type":"icon"`, `"action_id":"move"`} {
		for _, name := range tileViews {
			if s := view(t, name, nil); strings.Contains(s, gone) {
				t.Errorf("%s has %s for a gateway that did not say it takes it", name, gone)
			}
		}
	}

	// A gateway with surface.rich.v1 is given the page as designed.
	mustOK(t, call(t, "rooms_set", "tap", false, map[string]any{"toggle": "Den", "from": "Kitchen"}))
	rich := map[string][]string{
		"now": {`"detail":"2 rooms"`, `"column":1`, `"style":"chip"`, `"value":"KITCHEN"`, `"value":"DEN"`},
		"rooms": {`"detail":"4 speakers"`, `"type":"icon"`, `"name":"speaker"`, `"value":"· with Den"`,
			`"action_id":"move"`, `"label":"Move music…"`, `"action_id":"group"`, `"label":"Group…"`,
			`"sheet":{"args":{"mode":"group"},"view":"rooms_sheet"}`},
		"next":   {`"detail":"Kitchen group"`, `"column":3`, `"image":{"alt":"Cover of `},
		"foryou": {`"column":3`, `"action_id":"open-d1"`, `"sheet":{"args":{"id":1},"view":"draft"}`, `"action_id":"play-d1"`, "Draft · 3 tracks"},
		"recent": {`"detail":"From spot's history"`, `"column":1`},
		"limits": {`"column":2`},
	}
	for name, wants := range rich {
		s := viewRich(t, name, nil)
		for _, want := range wants {
			if !strings.Contains(s, want) {
				t.Errorf("rich %s lacks %s: %s", name, want, s)
			}
		}
	}
	if s := viewRich(t, "rooms", nil); strings.Contains(s, `"id":"arrange"`) || strings.Contains(s, "active recently") {
		t.Errorf("rich rooms still has the rows or the note: %s", s)
	}
	if s := viewRich(t, "foryou", nil); strings.Contains(s, `"id":"drafts"`) {
		t.Errorf("rich for you lists the drafts as rows as well: %s", s)
	}
	mustOK(t, call(t, "rooms_set", "tap", false, map[string]any{"toggle": "Den", "from": "Kitchen"}))

	// The sheets' buttons do what they say.
	mustOK(t, call(t, "rooms_set", "tap", false, map[string]any{"toggle": "Den", "from": "Kitchen"}))
	eq(t, "grouped", fmt.Sprint(w.sonos.Groups()), "[[Kitchen Den] [Porch] [Study]]")
	mustOK(t, call(t, "rooms_set", "tap", false, map[string]any{"toggle": "Den", "from": "Kitchen"}))
	eq(t, "ungrouped", fmt.Sprint(w.sonos.Groups()), "[[Den] [Kitchen] [Porch] [Study]]")
	res := mustOK(t, call(t, "rooms_move", "tap", false, map[string]any{"to": "Pocket Phone"}))
	if dev, id, _, playing := w.spotify.Player(); dev != "Pocket Phone" || id != ids[0] || !playing {
		t.Fatalf("hand-off: %s %s %v (%s)", dev, id, playing, res.Content)
	}
	if now := view(t, "now", nil); !strings.Contains(now, "Pocket Phone") || !strings.Contains(now, `"device":"Pocket Phone"`) {
		t.Errorf("now does not follow the music to the phone: %s", now)
	}
}

func TestQueueRowsNameTheirTrack(t *testing.T) {
	w := newWorld(t)
	ids := w.tracks(2, 4)
	w.sonos.Start("Kitchen", ids...)
	mustOK(t, call(t, "tick", "timer", false, nil))

	mustRefuse(t, call(t, "queue", "tap", false, map[string]any{"action": "remove", "room": "Kitchen", "at": "3:" + ids[3]}), "changed")
	mustOK(t, call(t, "queue", "tap", false, map[string]any{"action": "remove", "room": "Kitchen", "at": "3:" + ids[2]}))
	eq(t, "queue", w.sonos.Queue("Kitchen"), []string{ids[0], ids[1], ids[3]})
	mustOK(t, call(t, "queue", "agent", false, map[string]any{"action": "add", "room": "Kitchen", "tracks": []string{ids[2]}}))
	eq(t, "queue", w.sonos.Queue("Kitchen"), []string{ids[0], ids[1], ids[3], ids[2]})
	mustOK(t, call(t, "like", "tap", false, map[string]any{"room": "Kitchen"}))
	if !hasString(w.spotify.Liked(), ids[0]) {
		t.Fatal("not liked")
	}
	if now := view(t, "now", nil); !strings.Contains(now, "heart-fill") {
		t.Errorf("the heart is not filled: %s", now)
	}
}
