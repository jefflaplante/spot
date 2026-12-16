package spot

import (
	"strings"
	"testing"
	"time"
)

func TestMoveBetweenRoomsKeepsTheQueuePlaying(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 3)
	w.sonos.Start("Kitchen", ids...)
	w.clock.Advance(20 * time.Second)

	res, err := MoveMusic(ctx, []string{"Porch"}, "")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "kind", res.Kind, "rooms")
	eq(t, "from/to", []string{res.From, res.To}, []string{"Kitchen", "Porch"})
	id, pos, state := w.sonos.Playing("Porch")
	if id != ids[0] || pos != 20*time.Second || state != "PLAYING" {
		t.Fatalf("Porch should carry on: %s %s %s", id, pos, state)
	}
	if _, _, state := w.sonos.Playing("Kitchen"); state != "STOPPED" {
		t.Fatalf("Kitchen should be silent, got %s", state)
	}
}

func TestHandOffToPhoneSameTrackSamePlaceRestOfQueue(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 5)
	w.sonos.Start("Kitchen", ids...)
	w.sonos.Join("Kitchen", "Den")
	// Second track, 48 s in.
	w.clock.Advance(w.spotify.TrackLength(ids[0]) + 48*time.Second)

	res, err := MoveMusic(ctx, []string{"pocket"}, "")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "kind", res.Kind, "to-device")
	eq(t, "to", res.To, "Pocket Phone")
	eq(t, "carried", res.Carried, 4)
	eq(t, "position", res.PositionMS, int64(48000))
	dev, track, pos, playing := w.spotify.Player()
	if dev != "Pocket Phone" || track != ids[1] || pos != 48*time.Second || !playing {
		t.Fatalf("phone should play the same track at the same place: %s %s %s %v", dev, track, pos, playing)
	}
	eq(t, "queue on the phone", w.spotify.PlayerQueue(), ids[1:])
	// The speakers stop only after the phone was heard: paused, queue kept.
	if _, _, state := w.sonos.Playing("Kitchen"); state != "PAUSED_PLAYBACK" {
		t.Fatalf("speakers should be paused, got %s", state)
	}
	calls := strings.Join(w.sonos.Calls(), "\n")
	reqs := w.spotify.Requests()
	if !strings.Contains(calls, "Kitchen Pause") || !containsStr(reqs, "PUT me/player/play") {
		t.Fatalf("expected play on the phone then pause on the speakers; calls:\n%s\n%v", calls, reqs)
	}
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func TestHandOffLeavesTheSpeakersPlayingWhenThePhoneNeverStarts(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	w.sonos.Start("Kitchen", w.tracks(0, 2)...)
	w.spotify.Fail = map[string]int{"play": 502}

	_, err := MoveMusic(ctx, []string{"Pocket Phone"}, "")
	if err == nil || !strings.Contains(err.Error(), "still playing in Kitchen") {
		t.Fatalf("a failed hand-off must say the music is still playing, got %v", err)
	}
	if _, _, state := w.sonos.Playing("Kitchen"); state != "PLAYING" {
		t.Fatalf("the speakers must keep playing, got %s", state)
	}
}

func TestHandOffToADeviceThatIsNotListedExplainsWhy(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	w.sonos.Start("Kitchen", w.tracks(0, 2)...)
	w.spotify.RemoveDevice("Pocket Phone")

	_, err := MoveMusic(ctx, []string{"Pocket Phone"}, "")
	if err == nil || !strings.Contains(err.Error(), "active recently") {
		t.Fatalf("want the reason a phone is missing, got %v", err)
	}
	if _, _, state := w.sonos.Playing("Kitchen"); state != "PLAYING" {
		t.Fatalf("the speakers must keep playing, got %s", state)
	}
}

func TestHandOffFromPhoneToRooms(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(10, 4)
	w.spotify.PlayOn("Pocket Phone", ids...)
	w.clock.Advance(75 * time.Second)
	// Den is in a group with Study; only Den and Porch are asked for.
	w.sonos.Join("Study", "Den")

	res, err := MoveMusic(ctx, []string{"Den", "Porch"}, "")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "kind", res.Kind, "to-rooms")
	eq(t, "from", res.From, "Pocket Phone")
	eq(t, "carried", res.Carried, 4)
	eq(t, "groups", w.sonos.Groups(), [][]string{{"Den", "Porch"}, {"Kitchen"}, {"Study"}})
	id, pos, state := w.sonos.Playing("Porch")
	if id != ids[0] || pos != 75*time.Second || state != "PLAYING" {
		t.Fatalf("rooms should pick up the same track at the same place: %s %s %s", id, pos, state)
	}
	eq(t, "queue in the rooms", w.sonos.Queue("Den"), ids)
	if _, _, _, playing := w.spotify.Player(); playing {
		t.Fatal("the phone should have been paused")
	}
}

func TestMoveWithNothingPlaying(t *testing.T) {
	w := newWorld(t)
	_ = w
	if _, err := MoveMusic(ctxT(t), []string{"Porch"}, ""); err == nil || !strings.Contains(err.Error(), "nothing is playing") {
		t.Fatalf("got %v", err)
	}
}

func TestConnectDeviceControls(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 3)
	w.spotify.PlayOn("Desk Laptop", ids...)

	if _, err := ConnectTransport(ctx, "laptop", "next"); err != nil {
		t.Fatal(err)
	}
	if _, track, _, _ := w.spotify.Player(); track != ids[1] {
		t.Fatalf("next: got %s", track)
	}
	if _, err := ConnectTransport(ctx, "laptop", "pause"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, playing := w.spotify.Player(); playing {
		t.Fatal("pause did not pause")
	}
	d, err := ConnectVolume(ctx, "laptop", 30)
	if err != nil || d.Volume != 30 {
		t.Fatalf("volume: %v %+v", err, d)
	}
	// A phone keeps its volume to itself; the error says so.
	if _, err := ConnectVolume(ctx, "Pocket Phone", 30); err == nil || !strings.Contains(err.Error(), "own buttons") {
		t.Fatalf("phone volume: got %v", err)
	}
}
