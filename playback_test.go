package spot

import (
	"strings"
	"testing"
)

func TestPlayPlaylistAsContainer(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	w.sonos.Containers = w.spotify.Containers()
	pl := w.spotify.PlaylistByName("Saturday cooking")

	res, err := PlayPlaylist(ctx, "Kitchen", "saturday cooking")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "via", res.Via, "container")
	eq(t, "tracks", res.Tracks, len(pl.TrackIDs))
	eq(t, "queue", w.sonos.Queue("Kitchen"), pl.TrackIDs)
	if id, _, state := w.sonos.Playing("Kitchen"); state != "PLAYING" || id != pl.TrackIDs[0] {
		t.Fatalf("not playing the playlist: %s %s", id, state)
	}
}

func TestPlayPlaylistFallsBackToTracksWhenTheSpeakerRefusesTheContainer(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	pl := w.spotify.PlaylistByName("Saturday cooking")

	res, err := PlayPlaylist(ctx, "Kitchen", "Saturday cooking")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "via", res.Via, "tracks")
	eq(t, "queue", w.sonos.Queue("Kitchen"), pl.TrackIDs)
	if res.First == nil || res.First.ID != pl.TrackIDs[0] {
		t.Fatalf("first track: %+v", res.First)
	}
}

func TestPlayAlbumBothWays(t *testing.T) {
	for _, container := range []bool{true, false} {
		w := newWorld(t)
		ctx := ctxT(t)
		if container {
			w.sonos.Containers = w.spotify.Containers()
		}
		res, err := PlayAlbum(ctx, "Den", "Slow Harbor")
		if err != nil {
			t.Fatal(err)
		}
		want := w.tracks(0, 5)
		eq(t, "queue", w.sonos.Queue("Den"), want)
		if !strings.Contains(res.Name, "Paper Lanterns") {
			t.Fatalf("name: %s", res.Name)
		}
		resetForTest()
	}
}

func TestQueueViewAndEdits(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 5)
	w.sonos.Start("Kitchen", ids...)

	q, err := LoadQueue(ctx, "Kitchen")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "position", q.Position, 1)
	if len(q.Tracks) != 5 || q.Tracks[2].Title != w.spotify.Track(ids[2]).Name || q.Tracks[2].ImageURL == "" {
		t.Fatalf("queue rows should carry titles and covers: %+v", q.Tracks)
	}
	// Play the fifth next, then drop the third.
	if err := QueuePlayNext(ctx, "Kitchen", 5); err != nil {
		t.Fatal(err)
	}
	eq(t, "after play next", w.sonos.Queue("Kitchen"), []string{ids[0], ids[4], ids[1], ids[2], ids[3]})
	if err := QueueRemove(ctx, "Kitchen", 3); err != nil {
		t.Fatal(err)
	}
	eq(t, "after remove", w.sonos.Queue("Kitchen"), []string{ids[0], ids[4], ids[2], ids[3]})
	if id, _, _ := w.sonos.Playing("Kitchen"); id != ids[0] {
		t.Fatalf("the playing track must not change, got %s", id)
	}
	if err := QueueJump(ctx, "Kitchen", 3); err != nil {
		t.Fatal(err)
	}
	if id, _, _ := w.sonos.Playing("Kitchen"); id != ids[2] {
		t.Fatalf("jump: got %s", id)
	}
}

func TestDraftLifecycle(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	ids := w.tracks(0, 3)

	d, err := CreateDraft(ctx, "Sunday slow", "For a slow morning", []DraftInput{
		{Query: "spotify:track:" + ids[0], Reason: "opens gently"},
		{Query: "Saltbox", Reason: "you played it twice this week"},
		{Query: "zzz no such song zzz"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Tracks) != 2 || d.Tracks[0].Reason != "opens gently" || d.Tracks[1].Title != "Saltbox" {
		t.Fatalf("draft tracks: %+v", d.Tracks)
	}
	eq(t, "unresolved", d.Unresolved, []string{"zzz no such song zzz"})
	if d.Saved || len(w.spotify.Playlists()) != 2 {
		t.Fatal("nothing may be written to Spotify before the draft is saved")
	}

	// Save: a new playlist. Change and save again: the same playlist.
	d, err = SaveDraft(ctx, "sunday")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Saved || d.PlaylistID == "" {
		t.Fatalf("not saved: %+v", d)
	}
	pl := w.spotify.PlaylistByName("Sunday slow")
	if pl == nil || len(pl.TrackIDs) != 2 || pl.Description != "For a slow morning" || pl.Public {
		t.Fatalf("playlist: %+v", pl)
	}
	d, err = DraftAdd(ctx, "Sunday slow", []DraftInput{{Query: "spotify:track:" + ids[2], Reason: "closer"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Saved {
		t.Fatal("a changed draft is unsaved again")
	}
	if d, err = DraftDrop(ctx, "Sunday slow", "saltbox"); err != nil || len(d.Tracks) != 2 {
		t.Fatalf("drop: %v %+v", err, d)
	}
	if _, err = SaveDraft(ctx, "Sunday slow"); err != nil {
		t.Fatal(err)
	}
	eq(t, "playlists", len(w.spotify.Playlists()), 3)
	eq(t, "saved tracks", w.spotify.PlaylistByName("Sunday slow").TrackIDs, []string{ids[0], ids[2]})

	// Play it.
	res, err := PlayDraft(ctx, "Study", "Sunday slow")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "kind", res.Kind, "draft")
	eq(t, "queue", w.sonos.Queue("Study"), []string{ids[0], ids[2]})

	// Deleting the playlist leaves the draft, unsaved.
	if _, err := DeletePlaylist(ctx, "Sunday slow"); err != nil {
		t.Fatal(err)
	}
	if w.spotify.PlaylistByName("Sunday slow") != nil {
		t.Fatal("playlist still there")
	}
	d, err = GetDraft(ctx, "Sunday slow")
	if err != nil || d.Saved || d.PlaylistID != "" {
		t.Fatalf("draft after delete: %v %+v", err, d)
	}
}

func TestFallbacksWhenSpotifyTakesEndpointsAway(t *testing.T) {
	w := newWorld(t)
	ctx := ctxT(t)
	w.spotify.Fail = map[string]int{"top-tracks": 403, "tracks-batch": 403}

	// An artist name resolves through search instead of top tracks.
	info, err := resolveTrack(ctx, "Salt Meridian")
	if err != nil {
		t.Fatal(err)
	}
	if info.Artist != "Salt Meridian" || info.Title != "North of Here" {
		t.Fatalf("want the artist's best-known track, got %+v", info)
	}
	// The batch lookup falls back to one by one.
	ids := w.tracks(0, 3)
	got, err := lookupSpotifyTracks(ctx, ids)
	if err != nil || len(got) != 3 || got[ids[1]].Title == "" {
		t.Fatalf("batch fallback: %v %+v", err, got)
	}
	// Deeper used to fail outright without top tracks. (This small
	// catalog leaves it nothing beyond the best-known tracks to return.)
	if _, err := Deeper(ctx, "Salt Meridian", DeeperOptions{}); err != nil {
		t.Fatalf("deeper: %v", err)
	}
}
