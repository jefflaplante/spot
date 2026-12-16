package spot

import (
	"context"
	"fmt"
	"os"
	"time"

	sp "github.com/zmb3/spotify/v2"
)

// The plugin's state cache: what the rooms were doing when last read, so
// that the views can draw without touching a speaker or the network. Every
// write call and every round of the timer reads the rooms and saves it.

const (
	stateKey  = "plugin.state"
	sourceKey = "plugin.source"
	dailyKey  = "plugin.daily"
	freshKey  = "plugin.fresh"
	builtKey  = "plugin.built"
)

// PluginState is the cache.
type PluginState struct {
	Household *Household `json:"household"`
	// Focus is the coordinator of the group the Now playing tile shows,
	// FocusDevice the Connect device when it shows one. Both empty when
	// nothing plays.
	Focus       string     `json:"focus,omitempty"`
	FocusDevice string     `json:"focus_device,omitempty"`
	Queue       *QueueView `json:"queue,omitempty"`
	Liked       bool       `json:"liked,omitempty"`
	// Playlists are the owner's playlists by name, for the "add to
	// playlist" button.
	Playlists   []string  `json:"playlists,omitempty"`
	PlaylistsAt time.Time `json:"playlists_at"`
	// The playhead as last sent to the tiles. It is rewritten only when
	// the track or its state changes, or the position drifts, so a tile
	// is redrawn when there is something new to show.
	HeadTrack   string    `json:"head_track,omitempty"`
	HeadPlaying bool      `json:"head_playing,omitempty"`
	HeadPos     int64     `json:"head_pos,omitempty"`
	HeadAt      time.Time `json:"head_at"`
}

// playSource is what was last started through the plugin, to say on the
// tile where the music came from.
type playSource struct {
	Coordinator string            `json:"coordinator"`
	Label       string            `json:"label"`  // "Saturday cooking"
	Origin      string            `json:"origin"` // who started it
	Reasons     map[string]string `json:"reasons,omitempty"`
	Tracks      []string          `json:"tracks,omitempty"`
}

// builtList is a list the timer rebuilds each morning.
type builtList struct {
	Tracks  []TrackView `json:"tracks"`
	Note    string      `json:"note,omitempty"`
	BuiltAt time.Time   `json:"built_at"`
}

// pickFocus chooses what the Now playing tile shows: a playing group, else
// a playing Connect device, else a paused group that holds a track.
func pickFocus(h *Household) (*Group, *ConnectDevice) {
	if h == nil {
		return nil, nil
	}
	for i := range h.Groups {
		if h.Groups[i].State == "playing" {
			return &h.Groups[i], nil
		}
	}
	for i := range h.Connect {
		if h.Connect[i].Playing {
			return nil, &h.Connect[i]
		}
	}
	for i := range h.Groups {
		if h.Groups[i].State == "paused" && h.Groups[i].Track != nil {
			return &h.Groups[i], nil
		}
	}
	return nil, nil
}

func loadPluginState(ctx context.Context) *PluginState {
	var st PluginState
	if found, _, err := LoadState(ctx, stateKey, &st); err != nil || !found {
		return &PluginState{}
	}
	return &st
}

// focus returns the group or device the state's tile shows.
func (st *PluginState) focus() (*Group, *ConnectDevice) {
	if st == nil || st.Household == nil {
		return nil, nil
	}
	if st.Focus != "" {
		for i := range st.Household.Groups {
			if st.Household.Groups[i].Coordinator == st.Focus {
				return &st.Household.Groups[i], nil
			}
		}
	}
	if st.FocusDevice != "" {
		for i := range st.Household.Connect {
			if st.Household.Connect[i].Name == st.FocusDevice {
				return nil, &st.Household.Connect[i]
			}
		}
	}
	return nil, nil
}

// headDrift is how far the playhead may be off before a tile is redrawn
// for it: a client moves the bar itself in between.
const headDrift = 1500

// refreshState reads the rooms and saves the cache. It returns the new
// state, and an error when the rooms could not be read at all (the old
// cache is then kept).
func refreshState(ctx context.Context) (*PluginState, error) {
	old := loadPluginState(ctx)
	h, err := LoadEverything(ctx)
	if h == nil {
		return old, err
	}
	st := &PluginState{Household: h, Playlists: old.Playlists, PlaylistsAt: old.PlaylistsAt}
	g, d := pickFocus(h)
	var track *TrackView
	var pos int64
	playing := false
	switch {
	case g != nil:
		st.Focus = g.Coordinator
		track, pos, playing = g.Track, g.PositionMS, g.State == "playing"
		if g.QueueLen > 0 {
			if q, err := loadQueueOf(ctx, g); err == nil {
				st.Queue = q
			}
		}
	case d != nil:
		st.FocusDevice = d.Name
		track, pos, playing = d.Track, d.PositionMS, d.Playing
	}

	if track != nil {
		st.HeadTrack, st.HeadPlaying, st.HeadPos, st.HeadAt = track.ID+"|"+track.Title, playing, pos, h.ReadAt
		if old.HeadTrack == st.HeadTrack && old.HeadPlaying == playing && !old.HeadAt.IsZero() {
			expect := old.HeadPos
			if playing {
				expect += h.ReadAt.Sub(old.HeadAt).Milliseconds()
			}
			if diff := expect - pos; diff > -headDrift && diff < headDrift {
				st.HeadPos, st.HeadAt = old.HeadPos, old.HeadAt
			}
		}
		if track.ID != "" {
			st.Liked = isLiked(ctx, track.ID)
		}
	}

	if st.PlaylistsAt.IsZero() || h.ReadAt.Sub(st.PlaylistsAt) > 10*time.Minute {
		if pls, err := MyPlaylists(ctx); err == nil {
			st.Playlists = nil
			for _, p := range pls {
				st.Playlists = append(st.Playlists, p.Name)
			}
			st.PlaylistsAt = h.ReadAt
		}
	}

	// A group that moved on to another track on its own is a play the
	// history should hold.
	for i := range h.Groups {
		gr := &h.Groups[i]
		if gr.State != "playing" || gr.Track == nil || gr.Track.ID == "" {
			continue
		}
		artist := ""
		if info, err := LookupTrack(ctx, gr.Track.ID); err == nil && info != nil {
			artist = info.ArtistID
		}
		logQueueAdvance(ctx, gr.Coordinator, gr.Track.ID, artist)
	}

	if err := SaveState(ctx, stateKey, st); err != nil {
		fmt.Fprintln(os.Stderr, "spot: saving state:", err)
	}
	return st, nil
}

func isLiked(ctx context.Context, trackID string) bool {
	c, err := getClient(ctx)
	if err != nil {
		return false
	}
	has, err := c.UserHasTracks(ctx, sp.ID(trackID))
	return err == nil && len(has) == 1 && has[0]
}

// rememberSource records what a play call started.
func rememberSource(ctx context.Context, coordinator, label, origin string, tracks []*trackInfo, reasons map[string]string) {
	src := playSource{Coordinator: coordinator, Label: label, Origin: origin, Reasons: reasons}
	for _, t := range tracks {
		src.Tracks = append(src.Tracks, t.TrackID)
	}
	_ = SaveState(ctx, sourceKey, src)
}

// sourceFor returns the source record when it is about what plays now.
func sourceFor(ctx context.Context, coordinator, trackID string) *playSource {
	var src playSource
	if found, _, err := LoadState(ctx, sourceKey, &src); err != nil || !found {
		return nil
	}
	if src.Coordinator != coordinator {
		return nil
	}
	if len(src.Tracks) > 0 && !hasString(src.Tracks, trackID) {
		return nil
	}
	return &src
}

// rebuildHour is the local hour after which the day's lists are rebuilt.
const rebuildHour = 6

// rebuildDue reports whether Daily and Fresh are due: once a day, at or
// after six in the morning, and no more often than every half hour when
// a build failed.
func rebuildDue(ctx context.Context, now time.Time) bool {
	if now.Hour() < rebuildHour {
		return false
	}
	var built struct {
		Day     string    `json:"day"`
		TriedAt time.Time `json:"tried_at"`
	}
	_, _, _ = LoadState(ctx, builtKey, &built)
	if built.Day == now.Format("2006-01-02") {
		return false
	}
	return built.TriedAt.IsZero() || now.Sub(built.TriedAt) >= 30*time.Minute
}

// rebuildLists builds Daily and Fresh and saves them for the For you tile.
func rebuildLists(ctx context.Context, now time.Time) error {
	mark := map[string]any{"day": "", "tried_at": now}
	_ = SaveState(ctx, builtKey, mark)

	daily, err := Daily(ctx, DailyOptions{Length: 30})
	if err != nil {
		return fmt.Errorf("daily: %w", err)
	}
	if err := SaveState(ctx, dailyKey, builtList{Tracks: viewsOf(daily), BuiltAt: now}); err != nil {
		return err
	}

	albums, err := Fresh(ctx, 7*24*time.Hour, 12)
	if err != nil {
		return fmt.Errorf("fresh: %w", err)
	}
	fresh := builtList{BuiltAt: now, Tracks: viewsOf(freshTracks(ctx, albums, 30))}
	if n := len(albums); n > 0 {
		fresh.Note = fmt.Sprintf("%d new releases", n)
	}
	if err := SaveState(ctx, freshKey, fresh); err != nil {
		return err
	}
	mark["day"] = now.Format("2006-01-02")
	return SaveState(ctx, builtKey, mark)
}

// freshTracks takes tracks of new releases in turn, album by album, up to
// max.
func freshTracks(ctx context.Context, albums []FreshAlbum, max int) []*trackInfo {
	var ids []string
	for round := 0; len(ids) < max; round++ {
		added := false
		for _, a := range albums {
			if round < len(a.TrackIDs) && len(ids) < max {
				ids = append(ids, a.TrackIDs[round])
				added = true
			}
		}
		if !added {
			break
		}
	}
	byID := tracksByID(ctx, ids)
	var out []*trackInfo
	for _, id := range ids {
		if t := byID[id]; t != nil {
			out = append(out, t)
		}
	}
	return out
}

func viewsOf(tracks []*trackInfo) []TrackView {
	out := make([]TrackView, 0, len(tracks))
	for _, t := range tracks {
		if v := viewOf(t); v != nil {
			out = append(out, *v)
		}
	}
	return out
}

func loadBuilt(ctx context.Context, key string) *builtList {
	var b builtList
	if found, _, err := LoadState(ctx, key, &b); err != nil || !found || len(b.Tracks) == 0 {
		return nil
	}
	return &b
}

// infosOf turns saved tracks back into what the player takes.
func infosOf(tracks []TrackView) []*trackInfo {
	out := make([]*trackInfo, 0, len(tracks))
	for _, t := range tracks {
		if t.ID == "" {
			continue
		}
		out = append(out, &trackInfo{TrackID: t.ID, Title: t.Title, Artist: t.Artist, Album: t.Album,
			ImageURL: t.ImageURL, DurationMS: t.DurationMS})
	}
	return out
}
