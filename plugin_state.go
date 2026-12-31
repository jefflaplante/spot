package spot

import (
	"context"
	"fmt"
	"os"
	"strings"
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
	// ConnectQueue is Spotify's own queue, when the focused group plays
	// through Spotify Connect (picked in the Spotify app) and so does not
	// use the speaker's queue. It can be shown but not changed from here.
	// ConnectQueueDevice is the Connect device's name as Spotify lists it.
	ConnectQueue       []TrackView `json:"connect_queue,omitempty"`
	ConnectQueueDevice string      `json:"connect_queue_device,omitempty"`
	Liked              bool        `json:"liked,omitempty"`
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

// pickFocus chooses what the Now playing tile shows: a group playing a
// track, else a playing Connect device, else a group playing another
// source (the television, a station), else a paused group that holds a
// track.
func pickFocus(h *Household) (*Group, *ConnectDevice) {
	if h == nil {
		return nil, nil
	}
	for i := range h.Groups {
		if h.Groups[i].State == "playing" && h.Groups[i].Track != nil {
			return &h.Groups[i], nil
		}
	}
	for i := range h.Connect {
		if h.Connect[i].Playing {
			return nil, &h.Connect[i]
		}
	}
	for i := range h.Groups {
		if h.Groups[i].State == "playing" && h.Groups[i].Source != "" {
			return &h.Groups[i], nil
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
		if g.QueueLen > 0 && g.Source == "" {
			if q, err := loadQueueOf(ctx, g); err == nil {
				st.Queue = q
			}
		}
		if g.Track != nil && (st.Queue == nil || st.Queue.Position == 0) {
			// The speaker's queue is not what plays. When the Spotify
			// app is driving this room, Spotify holds the queue.
			st.ConnectQueue, st.ConnectQueueDevice = connectQueueFor(ctx, g)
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

	kept, err := saveRefreshed(ctx, st)
	if err != nil {
		fmt.Fprintln(os.Stderr, "spot: saving state:", err)
		return st, nil
	}
	return kept, nil
}

// saveRefreshed saves a reading of the rooms unless a later one is already
// stored, and returns the state that is stored. Reading the rooms takes a
// moment, and a tap and the timer may both be at it: the one that read
// first can finish last, and must not put its older reading over the
// newer one.
func saveRefreshed(ctx context.Context, st *PluginState) (*PluginState, error) {
	var cur PluginState
	kept := st
	err := UpdateState(ctx, stateKey, &cur, func(found bool) error {
		if found && cur.Household != nil && st.Household != nil && cur.Household.ReadAt.After(st.Household.ReadAt) {
			kept = &cur
			return nil
		}
		// The playlists are read every ten minutes: keep the later list.
		if found && cur.PlaylistsAt.After(st.PlaylistsAt) {
			st.Playlists, st.PlaylistsAt = cur.Playlists, cur.PlaylistsAt
		}
		cur = *st
		return nil
	})
	if err != nil {
		return nil, err
	}
	return kept, nil
}

// connectQueueMax is how many tracks of Spotify's queue are kept.
const connectQueueMax = 20

// connectQueueFor returns Spotify's queue when its active device is the
// group g (the room was picked in the Spotify app), and the device's
// name. Nothing when another device is active, or none.
func connectQueueFor(ctx context.Context, g *Group) ([]TrackView, string) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, ""
	}
	st, err := c.PlayerState(ctx)
	if err != nil || st == nil || !st.Device.Active || !deviceIsGroup(st.Device.Name, g) {
		return nil, ""
	}
	q, err := c.GetQueue(ctx)
	if err != nil || q == nil {
		return nil, ""
	}
	var out []TrackView
	for i := range q.Items {
		if q.Items[i].ID == "" || len(out) == connectQueueMax {
			continue
		}
		info := makeTrackInfo(&q.Items[i])
		_ = CacheTrack(ctx, info, int(q.Items[i].Popularity))
		out = append(out, *viewOf(info))
	}
	return out, st.Device.Name
}

// deviceIsGroup reports whether a Connect device, by the name Spotify
// lists it under, is the group: one of its rooms, or the coordinator
// with the others counted ("Kitchen + 1").
func deviceIsGroup(device string, g *Group) bool {
	name := strings.ToLower(strings.TrimSpace(device))
	if name == "" {
		return false
	}
	for i := range g.Rooms { // by index: another reader may be filling in volumes
		if name == strings.ToLower(g.Rooms[i].Name) {
			return true
		}
	}
	return strings.HasPrefix(name, strings.ToLower(g.Coordinator)+" +")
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

// builtMark is what is remembered about building the day's lists.
type builtMark struct {
	// Day is the day (2006-01-02) of the last build that worked, "" when
	// none ever did.
	Day     string    `json:"day"`
	TriedAt time.Time `json:"tried_at"`
	// Error is why the last build failed, in one short line; "" after a
	// build that worked.
	Error string `json:"error,omitempty"`
	// Dismissed is the reason the owner put away on the tile: not shown
	// again until a different one comes up.
	Dismissed string `json:"dismissed,omitempty"`
}

func loadBuiltMark(ctx context.Context) builtMark {
	var m builtMark
	_, _, _ = LoadState(ctx, builtKey, &m)
	return m
}

// ListsFailure is why Daily and Fresh could not be made at the last try,
// "" when the last build worked or none was tried.
func ListsFailure(ctx context.Context) string {
	m := loadBuiltMark(ctx)
	if m.Error == m.Dismissed {
		return ""
	}
	return m.Error
}

// dismissListsFailure puts away the reason the For you tile shows, until
// a build fails for another reason.
func dismissListsFailure(ctx context.Context) error {
	var mark builtMark
	return UpdateState(ctx, builtKey, &mark, func(bool) error { mark.Dismissed = mark.Error; return nil })
}

// rebuildDue reports whether Daily and Fresh are due: once a day, at or
// after six in the morning, and no more often than every half hour when
// a build failed. Lists that were never built are due at once, whatever
// the hour, so a new install does not show an empty tile until morning.
func rebuildDue(ctx context.Context, now time.Time) bool {
	built := loadBuiltMark(ctx)
	if built.Day != "" {
		if now.Hour() < rebuildHour || built.Day == now.Format("2006-01-02") {
			return false
		}
	}
	return built.TriedAt.IsZero() || now.Sub(built.TriedAt) >= 30*time.Minute
}

// rebuildLists builds Daily and Fresh and saves them for the For you
// tile. A failure is remembered for the tile to show until a build works.
func rebuildLists(ctx context.Context, now time.Time) error {
	var mark builtMark
	note := func(change func()) error {
		return UpdateState(ctx, builtKey, &mark, func(bool) error { change(); return nil })
	}
	_ = note(func() { mark.TriedAt = now })
	if err := buildLists(ctx, now); err != nil {
		_ = note(func() { mark.Error = shortReason(err) })
		return err
	}
	return note(func() { mark.Day, mark.Error = now.Format("2006-01-02"), "" })
}

func buildLists(ctx context.Context, now time.Time) error {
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
	return SaveState(ctx, freshKey, fresh)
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
