package spot

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func reflectEqual(a, b any) bool { return reflect.DeepEqual(a, b) }

func TestHouseholdReadsGroupsVolumesAndTrack(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 3)
	w.sonos.Start("Kitchen", ids...)
	w.sonos.Join("Kitchen", "Den")
	w.sonos.SetVolume("Kitchen", 30)
	w.sonos.SetVolume("Den", 10)
	w.sonos.AddSatellite("Den") // the other half of a stereo pair is not a room
	w.clock.Advance(42 * time.Second)

	h, err := LoadEverything(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "rooms", h.RoomNames(), []string{"Den", "Kitchen", "Porch", "Study"})
	g := h.Groups[0]
	if g.Coordinator != "Kitchen" {
		g = *h.GroupOf(mustRoom(t, h, "Kitchen").UUID)
	}
	eq(t, "group rooms", g.RoomNames(), []string{"Kitchen", "Den"})
	eq(t, "state", g.State, "playing")
	eq(t, "group volume", g.Volume, 20)
	eq(t, "position", g.PositionMS, int64(42000))
	eq(t, "queue", []int{g.QueuePos, g.QueueLen}, []int{1, 3})
	want := w.spotify.Track(ids[0])
	if g.Track == nil || g.Track.ID != ids[0] || g.Track.Title != want.Name || g.Track.ImageURL == "" ||
		g.Track.DurationMS != want.Length.Milliseconds() {
		t.Fatalf("track not filled in from Spotify: %+v", g.Track)
	}
	// The Connect devices sit beside the rooms.
	if len(h.Connect) != 2 || h.Connect[0].Name != "Pocket Phone" {
		t.Fatalf("connect devices: %+v", h.Connect)
	}
	idle := h.GroupOf(mustRoom(t, h, "Porch").UUID)
	eq(t, "idle room", idle.State, "idle")
}

func mustRoom(t *testing.T, h *Household, name string) *Room {
	t.Helper()
	r, err := h.FindRoom(name)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFindRoomExactThenUniqueSubstring(t *testing.T) {
	w := newWorld(t, "Kitchen", "Kitchen Nook", "Den")
	_ = w
	h, err := LoadHousehold(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "exact wins", mustRoom(t, h, "kitchen").Name, "Kitchen")
	eq(t, "unique part", mustRoom(t, h, "nook").Name, "Kitchen Nook")
	if _, err := h.FindRoom("itch"); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatalf("ambiguous name should say so, got %v", err)
	}
	if _, err := h.FindRoom("Attic"); err == nil || !strings.Contains(err.Error(), "Den") {
		t.Fatalf("unknown room should list the rooms, got %v", err)
	}
}

func TestSetRoomsAddsAndDrops(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	w.sonos.Start("Kitchen", w.tracks(0, 3)...)
	w.sonos.Join("Kitchen", "Den")

	res, err := SetRooms(ctx, []string{"Kitchen", "Porch"}, "")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "joined", res.Joined, []string{"Porch"})
	eq(t, "dropped", res.Dropped, []string{"Den"})
	eq(t, "groups", w.sonos.Groups(), [][]string{{"Den"}, {"Kitchen", "Porch"}, {"Study"}})
	if id, _, state := w.sonos.Playing("Porch"); state != "PLAYING" || id != w.tracks(0, 1)[0] {
		t.Fatalf("Porch should play the group's track, got %s %s", id, state)
	}
	if _, _, state := w.sonos.Playing("Den"); state != "STOPPED" {
		t.Fatalf("Den should have stopped, got %s", state)
	}
}

func TestSetRoomsHandsTheQueueOnWhenTheCoordinatorLeaves(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 4)
	w.sonos.Start("Kitchen", ids...)
	w.clock.Advance(30 * time.Second)

	res, err := SetRooms(ctx, []string{"Den", "Study"}, "")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "delegated to", res.Delegated, "Den")
	eq(t, "groups", w.sonos.Groups(), [][]string{{"Den", "Study"}, {"Kitchen"}, {"Porch"}})
	id, pos, state := w.sonos.Playing("Den")
	if state != "PLAYING" || id != ids[0] || pos != 30*time.Second {
		t.Fatalf("the music should carry on in Den where it was: %s %s %s", id, pos, state)
	}
	eq(t, "queue came along", w.sonos.Queue("Den"), ids)
	if _, _, state := w.sonos.Playing("Kitchen"); state != "STOPPED" {
		t.Fatalf("Kitchen should be silent, got %s", state)
	}
}

func TestVolumeMuteGroupVolume(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	w.sonos.Join("Kitchen", "Den")
	w.sonos.SetVolume("Kitchen", 30)
	w.sonos.SetVolume("Den", 10)

	if _, err := SetRoomVolume(ctx, "den", 25); err != nil {
		t.Fatal(err)
	}
	eq(t, "room volume", w.sonos.Volume("Den"), 25)
	if _, err := SetMute(ctx, "Den", true); err != nil {
		t.Fatal(err)
	}
	eq(t, "muted", w.sonos.Muted("Den"), true)
	// The group volume is set through any room of the group and keeps
	// the rooms' balance.
	if _, err := SetGroupVolume(ctx, "Den", 40); err != nil {
		t.Fatal(err)
	}
	eq(t, "kitchen", w.sonos.Volume("Kitchen"), 42)
	eq(t, "den", w.sonos.Volume("Den"), 37)
}

func TestTransportGoesToTheCoordinatorFromAnyRoom(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 3)
	w.sonos.Start("Kitchen", ids...)
	w.sonos.Join("Kitchen", "Den")

	if _, err := Transport(ctx, "Den", "next"); err != nil {
		t.Fatal(err)
	}
	if id, _, _ := w.sonos.Playing("Kitchen"); id != ids[1] {
		t.Fatalf("next: got %s", id)
	}
	if err := Seek(ctx, "Den", 61000); err != nil {
		t.Fatal(err)
	}
	if _, pos, _ := w.sonos.Playing("Kitchen"); pos != 61*time.Second {
		t.Fatalf("seek: got %s", pos)
	}
	if err := Previous(ctx, "Den"); err != nil {
		t.Fatal(err)
	}
	if id, _, _ := w.sonos.Playing("Kitchen"); id != ids[0] {
		t.Fatalf("previous: got %s", id)
	}
	if _, err := Transport(ctx, "Den", "pause"); err != nil {
		t.Fatal(err)
	}
	if _, _, state := w.sonos.Playing("Kitchen"); state != "PAUSED_PLAYBACK" {
		t.Fatalf("pause: got %s", state)
	}
}

func TestTrackEndsAndTheQueueMovesOn(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 2)
	w.sonos.Start("Kitchen", ids...)
	w.clock.Advance(w.spotify.TrackLength(ids[0]) + 5*time.Second)
	h, err := LoadHousehold(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g := h.GroupOf(mustRoom(t, h, "Kitchen").UUID)
	if g.Track.ID != ids[1] || g.PositionMS != 5000 || g.QueuePos != 2 {
		t.Fatalf("second track 5 s in expected, got %+v pos %d at %d", g.Track, g.PositionMS, g.QueuePos)
	}
	// The move to the next track is recorded as a play.
	rows, err := History(ctx, HistoryFilter{Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 || rows[0].Kind != "play_started" {
		t.Fatalf("queue advance not recorded: %+v", rows)
	}
}

func TestOlderCommandsFindARoomThatJoinedAGroup(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 2)
	w.sonos.Start("Kitchen", ids...)
	w.sonos.Join("Kitchen", "Porch")
	p, err := NowPlaying(ctx, "Porch")
	if err != nil {
		t.Fatal(err)
	}
	if p.Zone != "Kitchen" || p.TrackID != ids[0] || p.ImageURL == "" || p.DurationMS == 0 {
		t.Fatalf("now for a grouped room: %+v", p)
	}
	q, err := ShowQueue(ctx, "Porch")
	if err != nil || len(q.Tracks) != 2 || q.Tracks[1].ImageURL == "" {
		t.Fatalf("queue for a grouped room: %v %+v", err, q)
	}
}
