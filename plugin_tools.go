package spot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	sp "github.com/zmb3/spotify/v2"
)

// The plugin's tools. A read tool only reports. A write tool changes
// something, and everything that starts or raises sound goes through the
// call's Guard first.

// tileViews are the views shown as tiles; a write call may change any.
var tileViews = []string{"now", "now_compact", "rooms", "next", "foryou", "recent", "limits"}

func pluginTools() []pluginTool {
	const roomProp = `"room":{"type":"string","description":"A room name. Left out: where music plays now."}`
	return []pluginTool{
		{name: "now", desc: "What is playing in every room and on every Spotify device, with position and queue place.",
			schema: `"properties":{}`, run: toolNow},
		{name: "rooms", desc: "Every room with its group, volume and state, and the Spotify Connect devices in reach.",
			schema: `"properties":{}`, run: toolNow},
		{name: "paths", desc: "Where spot keeps its files and what chose each place: the token, the config and the database, the environment variables consulted (never a secret's value), and any older place that still holds spot's files. For checking that the command line and the plugin use the same files. Reads only.",
			schema: `"properties":{}`, run: toolPaths},
		{name: "search", desc: "Search Spotify for tracks. Returns ids to pass to other tools.",
			schema: `"properties":{"query":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":20}},"required":["query"]`, run: toolSearch},
		{name: "history", desc: "What was played here, newest first, from spot's own log.",
			schema: `"properties":{"hours":{"type":"integer","description":"How far back; default 24."},"limit":{"type":"integer"},"room":{"type":"string"},"artist":{"type":"string"}}`, run: toolHistory},
		{name: "stats", desc: "Most played tracks and artists (top, recent) or most skipped (skipped), from spot's own log.",
			schema: `"properties":{"mode":{"type":"string","enum":["top","recent","skipped"]},"limit":{"type":"integer"}}`, run: toolStats},
		{name: "top", desc: "The owner's top tracks or artists on Spotify over a short, medium or long range.",
			schema: `"properties":{"kind":{"type":"string","enum":["tracks","artists"]},"range":{"type":"string","enum":["short","medium","long"]},"limit":{"type":"integer"}}`, run: toolTop},
		{name: "recent", desc: "What the owner's Spotify account played recently, on any device.",
			schema: `"properties":{"hours":{"type":"integer"},"limit":{"type":"integer"}}`, run: toolRecent},
		{name: "playlists", desc: "The owner's Spotify playlists and spot's drafts.",
			schema: `"properties":{}`, run: toolPlaylists},
		{name: "mix", desc: "Suggest a mix from the owner's taste, or around a seed track or artist. Suggests only.",
			schema: `"properties":{"seed":{"type":"string"},"length":{"type":"integer"}}`, run: toolMix},
		{name: "daily", desc: "Suggest today's list: long-time favourites not played lately. Suggests only.",
			schema: `"properties":{"length":{"type":"integer"}}`, run: toolDaily},
		{name: "fresh", desc: "New releases by artists the owner follows. Suggests only.",
			schema: `"properties":{"days":{"type":"integer"},"limit":{"type":"integer"}}`, run: toolFresh},
		{name: "deeper", desc: "Album cuts by one artist, past the singles. Suggests only.",
			schema: `"properties":{"artist":{"type":"string"},"per_album":{"type":"integer"}},"required":["artist"]`, run: toolDeeper},
		{name: "rabbithole", desc: "Walk from a seed artist to related artists the owner likes. Suggests only.",
			schema: `"properties":{"seed":{"type":"string"},"length":{"type":"integer"}}`, run: toolRabbithole},

		{name: "play", write: true, desc: "Start music in a room: words to search for (query), a playlist, an album, a draft, a list of track ids, or what: daily, fresh or mix. Give exactly one. Refused outside a conversation with the owner and in quiet hours. Replaces a playing queue only with replace true.",
			schema: `"properties":{` + roomProp + `,"query":{"type":"string"},"playlist":{"type":"string"},"album":{"type":"string"},"draft":{"type":"string"},"what":{"type":"string","enum":["daily","fresh","mix"]},"tracks":{"type":"array","items":{"type":"string"},"description":"Track ids or spotify:track: URIs, in order."},"name":{"type":"string","description":"What to call a list of tracks."},"replace":{"type":"boolean"}}`, run: toolPlay},
		{name: "transport", write: true, desc: "pause, resume, stop, next or previous, in a room's group or on a Spotify device. resume starts music, so it is limited like play.",
			schema: `"properties":{"action":{"type":"string","enum":["pause","resume","stop","next","previous"]},` + roomProp + `,"device":{"type":"string","description":"A Spotify Connect device, in place of a room."}},"required":["action"]`, run: toolTransport},
		{name: "volume", write: true, desc: "Set the volume (level 0 to 100, or change by a step) of a room, of a room's whole group (group true) or of a Spotify device, or mute and unmute. The agent's level is capped.",
			schema: `"properties":{` + roomProp + `,"group":{"type":"boolean"},"device":{"type":"string"},"level":{"type":"number"},"change":{"type":"number","description":"Steps up (positive) or down (negative) from the current level."},"mute":{"type":"boolean"}}`, run: toolVolume},
		{name: "rooms_set", write: true, desc: "Choose the rooms the music plays in: play_in lists exactly the rooms that should play. Adding a room starts music there, so it is limited like play.",
			schema: `"properties":{"play_in":{"description":"Room names: a list, or one string with commas.","anyOf":[{"type":"array","items":{"type":"string"}},{"type":"string"}]},"from":{"type":"string","description":"A room of the group to change, when more than one group plays."},"toggle":{"type":"string","description":"Add this room to the music, or take it out."}}`, run: toolRoomsSet},
		{name: "rooms_move", write: true, desc: "Move the music: to other rooms, or between the rooms and a Spotify device (a phone, a computer), keeping the track, the place in it and the queue. Limited like play.",
			schema: `"properties":{"to":{"description":"Room names (a list or one string with commas) or one device name.","anyOf":[{"type":"array","items":{"type":"string"}},{"type":"string"}]},"from":{"type":"string"}},"required":["to"]`, run: toolRoomsMove},
		{name: "queue", write: true, desc: "The queue of a room's group: show it, add tracks to its end, or by position remove one, play one next, or jump to one.",
			schema: `"properties":{"action":{"type":"string","enum":["show","add","remove","play_next","jump"]},` + roomProp + `,"query":{"type":"string"},"tracks":{"type":"array","items":{"type":"string"}},"position":{"type":["integer","string"],"description":"1-based place in the queue."},"at":{"type":"string","description":"position:trackid, as a row gives it."}},"required":["action"]`, run: toolQueue},
		{name: "feedback", write: true, desc: "Record the owner's verdict on a track (love, hate, skip-forever): the one playing, or one named by query.",
			schema: `"properties":{"verdict":{"type":"string","enum":["love","hate","skip-forever"]},"query":{"type":"string"},` + roomProp + `,"note":{"type":"string"}},"required":["verdict"]`, run: toolFeedback},
		{name: "mark", write: true, desc: "Keep a note on the track playing now.",
			schema: `"properties":{"note":{"type":"string"},` + roomProp + `},"required":["note"]`, run: toolMark},
		{name: "like", write: true, desc: "Save a track to the owner's Liked Songs, or with on false take it out: the one playing, or one named by query.",
			schema: `"properties":{"on":{"type":"boolean"},"query":{"type":"string"},` + roomProp + `}`, run: toolLike},
		{name: "draft", write: true, desc: "Playlist drafts, kept by spot until saved: list, show, new (name, why, tracks), add (tracks with reasons), drop (one track), edit (name, why), save (write it to Spotify as a private playlist), delete (the draft only).",
			schema: `"properties":{"action":{"type":"string","enum":["list","show","new","add","drop","edit","save","delete"]},"draft":{"type":["string","integer"],"description":"A draft's id or name."},"name":{"type":"string"},"why":{"type":"string"},"tracks":{"type":"array","items":{"type":"object","properties":{"query":{"type":"string"},"reason":{"type":"string"}},"required":["query"]}},"track":{"type":"string","description":"For drop: the track's id, or words of its title."}},"required":["action"]`, run: toolDraft},
		{name: "playlist", write: true, desc: "The owner's Spotify playlists: create, add or remove a track, add_current (the track playing), or delete. delete needs the owner's yes: pass confirm with the playlist's exact name.",
			schema: `"properties":{"action":{"type":"string","enum":["create","add","remove","add_current","delete"]},"playlist":{"type":"string"},"name":{"type":"string"},"description":{"type":"string"},"query":{"type":"string"},"confirm":{"type":"string"},` + roomProp + `},"required":["action"]`, run: toolPlaylist},
		{name: "tick", write: true, desc: "Read the rooms and bring the tiles up to date. Called by the gateway's timer.",
			schema: `"properties":{}`, run: toolTick},
	}
}

func clockMS(ms int64) string {
	s := ms / 1000
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func trackText(t *TrackView) string {
	if t == nil {
		return "nothing"
	}
	title := t.Title
	if title == "" {
		title = "a track with no name"
	}
	if t.Artist != "" {
		return title + " by " + t.Artist
	}
	return title
}

func infoLines(tracks []*trackInfo) string {
	var b strings.Builder
	for _, t := range tracks {
		fmt.Fprintf(&b, "- `spotify:track:%s` %s by %s\n", t.TrackID, t.Title, t.Artist)
	}
	return b.String()
}

func trackURI(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "spotify:") {
		return s
	}
	return "spotify:track:" + s
}

func orDefault(n, def, max int) int {
	if n <= 0 {
		return def
	}
	if n > max {
		return max
	}
	return n
}

// ---- reads

// toolPaths is answered by PluginCall before anything is resolved or
// copied; this is the same answer for a caller that comes through the
// table.
func toolPaths(_ context.Context, c *pluginCall) (string, any, error) {
	if err := c.decode(&struct{}{}); err != nil {
		return "", nil, err
	}
	r := PathsReport(pluginVersion)
	return r.Text(), r, nil
}

func toolNow(ctx context.Context, c *pluginCall) (string, any, error) {
	if err := c.decode(&struct{}{}); err != nil {
		return "", nil, err
	}
	h, err := LoadEverything(ctx)
	if h == nil {
		return "", nil, err
	}
	var b strings.Builder
	for i := range h.Groups {
		g := &h.Groups[i]
		fmt.Fprintf(&b, "- **%s**: %s", strings.Join(g.RoomNames(), " + "), g.State)
		if g.Source != "" {
			fmt.Fprintf(&b, ", on %s (not a track: nothing to like or queue)", g.SourceName)
		} else if g.Track != nil && g.State != "idle" {
			fmt.Fprintf(&b, ", %s", trackText(g.Track))
			if g.Track.DurationMS > 0 {
				fmt.Fprintf(&b, " (%s of %s)", clockMS(g.PositionMS), clockMS(g.Track.DurationMS))
			}
			if g.QueueLen > 0 && g.QueuePos > 0 {
				fmt.Fprintf(&b, ", track %d of %d in the queue", g.QueuePos, g.QueueLen)
			}
		}
		b.WriteString("; volume ")
		for j, r := range g.Rooms {
			if j > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s %d", r.Name, r.Volume)
			if r.Muted {
				b.WriteString(" (muted)")
			}
		}
		b.WriteString("\n")
	}
	if len(h.Connect) > 0 {
		b.WriteString("\nSpotify devices in reach:\n")
		for _, d := range h.Connect {
			state := "idle"
			if d.Playing {
				state = "playing " + trackText(d.Track)
			}
			fmt.Fprintf(&b, "- **%s** (%s): %s\n", d.Name, d.Type, state)
		}
	} else if err != nil {
		fmt.Fprintf(&b, "\nSpotify devices could not be read: %v\n", err)
	}
	return b.String(), h, nil
}

// SearchTracks searches Spotify for tracks.
func SearchTracks(ctx context.Context, query string, limit int) ([]*trackInfo, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	res, err := c.Search(ctx, query, sp.SearchTypeTrack, sp.Limit(orDefault(limit, 8, 20)))
	if err != nil {
		return nil, fmt.Errorf("search %q: %w", query, err)
	}
	var out []*trackInfo
	if res.Tracks != nil {
		for i := range res.Tracks.Tracks {
			out = append(out, makeTrackInfo(&res.Tracks.Tracks[i]))
		}
	}
	return out, nil
}

func toolSearch(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(a.Query) == "" {
		return "", nil, errors.New("query is required")
	}
	tracks, err := SearchTracks(ctx, a.Query, a.Limit)
	if err != nil {
		return "", nil, err
	}
	if len(tracks) == 0 {
		return "Nothing found for " + strconv.Quote(a.Query) + ".", nil, nil
	}
	return infoLines(tracks), viewsOf(tracks), nil
}

func toolHistory(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Hours  int    `json:"hours"`
		Limit  int    `json:"limit"`
		Room   string `json:"room"`
		Artist string `json:"artist"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	rows, err := History(ctx, HistoryFilter{Zone: a.Room, Artist: a.Artist, Kind: "play_started",
		Since: time.Duration(orDefault(a.Hours, 24, 24*90)) * time.Hour, Limit: orDefault(a.Limit, 30, 200)})
	if err != nil {
		return "", nil, err
	}
	if len(rows) == 0 {
		return "Nothing was played in that time.", nil, nil
	}
	var b strings.Builder
	for _, r := range rows {
		if r.Track == nil {
			continue
		}
		fmt.Fprintf(&b, "- %s %s by %s", r.OccurredAt.Local().Format("Mon 15:04"), r.Track.Title, r.Track.Artist)
		if r.Zone != "" {
			fmt.Fprintf(&b, " (%s)", r.Zone)
		}
		b.WriteString("\n")
	}
	return b.String(), nil, nil
}

func toolStats(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Mode  string `json:"mode"`
		Limit int    `json:"limit"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if a.Mode == "" {
		a.Mode = "top"
	}
	st, err := ComputeStats(ctx, a.Mode, orDefault(a.Limit, 10, 50))
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	list := func(title string, tracks []TrackStat) {
		if len(tracks) == 0 {
			return
		}
		b.WriteString(title + ":\n")
		for _, t := range tracks {
			fmt.Fprintf(&b, "- %s by %s (%d)\n", t.Title, t.Artist, t.Count)
		}
	}
	list("Tracks", st.TopTracks)
	if len(st.TopArtists) > 0 {
		b.WriteString("Artists:\n")
		for _, ar := range st.TopArtists {
			fmt.Fprintf(&b, "- %s (%d)\n", ar.Name, ar.Count)
		}
	}
	list("Skipped", st.Skipped)
	if b.Len() == 0 {
		return "No plays are on record yet.", st, nil
	}
	return b.String(), st, nil
}

func toolTop(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Kind  string `json:"kind"`
		Range string `json:"range"`
		Limit int    `json:"limit"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	if a.Kind == "artists" {
		artists, err := TopArtists(ctx, TopRange(a.Range), a.Limit)
		if err != nil {
			return "", nil, err
		}
		for _, ar := range artists {
			fmt.Fprintf(&b, "- `spotify:artist:%s` %s\n", ar.ID, ar.Name)
		}
		return b.String(), nil, nil
	}
	tracks, err := TopTracks(ctx, TopRange(a.Range), a.Limit)
	if err != nil {
		return "", nil, err
	}
	var infos []*trackInfo
	for i := range tracks {
		infos = append(infos, makeTrackInfo(&tracks[i]))
	}
	return infoLines(infos), nil, nil
}

func toolRecent(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Hours int `json:"hours"`
		Limit int `json:"limit"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	items, err := RecentlyPlayed(ctx, time.Duration(orDefault(a.Hours, 24, 24*30))*time.Hour, orDefault(a.Limit, 20, 50))
	if err != nil {
		return "", nil, err
	}
	if len(items) == 0 {
		return "Spotify reports nothing played in that time.", nil, nil
	}
	var b strings.Builder
	for _, it := range items {
		artist := ""
		if len(it.Track.Artists) > 0 {
			artist = it.Track.Artists[0].Name
		}
		fmt.Fprintf(&b, "- %s `spotify:track:%s` %s by %s\n", it.PlayedAt.Local().Format("Mon 15:04"), it.Track.ID, it.Track.Name, artist)
	}
	return b.String(), nil, nil
}

func toolPlaylists(ctx context.Context, c *pluginCall) (string, any, error) {
	if err := c.decode(&struct{}{}); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	pls, err := MyPlaylists(ctx)
	if err != nil {
		return "", nil, err
	}
	b.WriteString("Playlists on Spotify:\n")
	for _, p := range pls {
		fmt.Fprintf(&b, "- `spotify:playlist:%s` %s (%d tracks)\n", p.ID, p.Name, p.Tracks.Total)
	}
	drafts, err := ListDrafts(ctx)
	if err == nil && len(drafts) > 0 {
		b.WriteString("\nDrafts:\n")
		for _, d := range drafts {
			fmt.Fprintf(&b, "- draft %d %s (%d tracks, %s)\n", d.ID, d.Name, len(d.Tracks), draftSaved(d))
		}
	}
	return b.String(), nil, nil
}

func draftSaved(d *Draft) string {
	switch {
	case d.Saved:
		return "saved to Spotify"
	case d.PlaylistID != "":
		return "changed since it was saved"
	}
	return "not saved yet"
}

func toolMix(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Seed   string `json:"seed"`
		Length int    `json:"length"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	tracks, err := Mix(ctx, MixOptions{Seed: a.Seed, Length: a.Length})
	if err != nil {
		return "", nil, err
	}
	return infoLines(tracks), viewsOf(tracks), nil
}

func toolDaily(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Length int `json:"length"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	tracks, err := Daily(ctx, DailyOptions{Length: a.Length})
	if err != nil {
		return "", nil, err
	}
	return infoLines(tracks), viewsOf(tracks), nil
}

func toolFresh(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Days  int `json:"days"`
		Limit int `json:"limit"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	albums, err := Fresh(ctx, time.Duration(orDefault(a.Days, 7, 90))*24*time.Hour, orDefault(a.Limit, 12, 50))
	if err != nil {
		return "", nil, err
	}
	if len(albums) == 0 {
		return "No new releases from followed artists in that time.", nil, nil
	}
	var b strings.Builder
	for _, al := range albums {
		fmt.Fprintf(&b, "- `spotify:album:%s` %s by %s (%s, %d tracks)\n", al.AlbumID, al.AlbumName, al.ArtistName,
			al.ReleaseDate.Format("Jan 2"), len(al.TrackIDs))
	}
	return b.String(), nil, nil
}

func toolDeeper(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Artist   string `json:"artist"`
		PerAlbum int    `json:"per_album"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(a.Artist) == "" {
		return "", nil, errors.New("artist is required")
	}
	tracks, err := Deeper(ctx, a.Artist, DeeperOptions{PerAlbum: a.PerAlbum})
	if err != nil {
		return "", nil, err
	}
	if len(tracks) == 0 {
		return "Nothing past the singles was found for " + a.Artist + ".", nil, nil
	}
	var b strings.Builder
	for _, t := range tracks {
		fmt.Fprintf(&b, "- `spotify:track:%s` %s by %s (%s)\n", t.TrackID, t.Title, t.Artist, t.AlbumName)
	}
	return b.String(), nil, nil
}

func toolRabbithole(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Seed   string `json:"seed"`
		Length int    `json:"length"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	tracks, steps, err := Rabbithole(ctx, RabbitholeOptions{Seed: a.Seed, Length: a.Length})
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	if len(steps) > 0 {
		var names []string
		for _, s := range steps {
			names = append(names, s.ArtistName)
		}
		b.WriteString("By way of " + strings.Join(names, ", ") + ":\n")
	}
	b.WriteString(infoLines(tracks))
	return b.String(), viewsOf(tracks), nil
}

// ---- writes

func toolPlay(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Room     string   `json:"room"`
		Query    string   `json:"query"`
		Playlist string   `json:"playlist"`
		Album    string   `json:"album"`
		Draft    flexWord `json:"draft"`
		What     string   `json:"what"`
		Tracks   []string `json:"tracks"`
		Name     string   `json:"name"`
		Replace  bool     `json:"replace"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	given := 0
	for _, s := range []string{a.Query, a.Playlist, a.Album, string(a.Draft), a.What} {
		if strings.TrimSpace(s) != "" {
			given++
		}
	}
	if len(a.Tracks) > 0 {
		given++
	}
	if given != 1 {
		return "", nil, errors.New("give exactly one of query, playlist, album, draft, tracks or what")
	}
	room, err := c.room(ctx, a.Room)
	if err != nil {
		return "", nil, err
	}
	g, err := c.groupOf(ctx, room)
	if err != nil {
		return "", nil, err
	}
	rooms, coordinator := g.RoomNames(), g.Coordinator
	if err := c.guard.Start(ctx, rooms, "play"); err != nil {
		return "", nil, err
	}
	if err := c.guard.Takeover(ctx, g, a.Replace); err != nil {
		return "", nil, err
	}
	note := cappedNote(c.capRooms(ctx, rooms), c.guard.Limits.MaxVolume)

	var res *PlayResult
	var tracks []*trackInfo
	var reasons map[string]string
	label := ""
	switch {
	case a.Query != "":
		if err := PlayViaSonos(ctx, a.Query, room, WithContinue()); err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("Played %q in %s", a.Query, strings.Join(rooms, ", ")))
		_ = SaveState(ctx, sourceKey, playSource{})
		return "Playing " + strconv.Quote(a.Query) + " in " + strings.Join(rooms, ", ") + "." + note, nil, nil
	case a.Playlist != "":
		res, err = PlayPlaylist(ctx, room, a.Playlist)
	case a.Album != "":
		res, err = PlayAlbum(ctx, room, a.Album)
	case a.Draft != "":
		var d *Draft
		if d, err = GetDraft(ctx, string(a.Draft)); err == nil {
			reasons = map[string]string{}
			for _, t := range d.Tracks {
				tracks = append(tracks, &trackInfo{TrackID: t.ID})
				if t.Reason != "" {
					reasons[t.ID] = t.Reason
				}
			}
			res, err = PlayDraft(ctx, room, string(a.Draft))
		}
	case a.What != "":
		switch a.What {
		case "daily", "fresh":
			key := dailyKey
			label = "Daily"
			if a.What == "fresh" {
				key, label = freshKey, "Fresh"
			}
			built := loadBuilt(ctx, key)
			if built == nil {
				if err = rebuildLists(ctx, c.caller.now()); err == nil {
					built = loadBuilt(ctx, key)
				}
			}
			if err == nil && built == nil {
				err = errors.New(label + " has nothing in it yet")
			}
			if err == nil {
				tracks = infosOf(built.Tracks)
			}
		case "mix":
			label = "Mix"
			tracks, err = Mix(ctx, MixOptions{Length: 30})
		default:
			err = fmt.Errorf("what must be daily, fresh or mix, not %q", a.What)
		}
		if err == nil {
			res, err = PlayTracks(ctx, room, tracks, a.What, label, "plugin-"+a.What)
		}
	default:
		var uris []string
		for _, id := range a.Tracks {
			uris = append(uris, strings.TrimPrefix(trackURI(id), "spotify:track:"))
		}
		byID := tracksByID(ctx, uris)
		for _, id := range uris {
			if t := byID[id]; t != nil {
				tracks = append(tracks, t)
			}
		}
		if len(tracks) == 0 {
			return "", nil, errors.New("none of those track ids were found")
		}
		label = a.Name
		if label == "" {
			label = fmt.Sprintf("%d tracks", len(tracks))
		}
		res, err = PlayTracks(ctx, room, tracks, "tracks", label, "plugin-tracks")
	}
	if err != nil {
		return "", nil, err
	}
	rememberSource(ctx, coordinator, res.Name, c.caller.Origin, tracks, reasons)
	c.guard.Note(ctx, fmt.Sprintf("Played %s in %s", res.Name, strings.Join(res.Rooms, ", ")))
	return res.Summary() + note, res, nil
}

// flexWord is a name or id an argument may carry as a string or a number.
type flexWord string

func (f *flexWord) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	*f = flexWord(strings.Trim(s, `"`))
	return nil
}

func toolTransport(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Action string `json:"action"`
		Room   string `json:"room"`
		Device string `json:"device"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	switch a.Action {
	case "pause", "resume", "stop", "next", "previous":
	default:
		return "", nil, fmt.Errorf("action must be pause, resume, stop, next or previous, not %q", a.Action)
	}
	if a.Device == "" && a.Room == "" {
		// With nothing named, act on what the tile shows.
		if h, err := c.household(ctx); err == nil {
			if g, d := pickFocus(h); g == nil && d != nil {
				a.Device = d.Name
			}
		}
	}
	if a.Device != "" {
		if a.Action == "resume" {
			if err := c.guard.Start(ctx, nil, "resume on "+a.Device); err != nil {
				return "", nil, err
			}
		}
		d, err := ConnectTransport(ctx, a.Device, a.Action)
		if err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("%s on %s", a.Action, d.Name))
		return fmt.Sprintf("Done: %s on %s.", a.Action, d.Name), nil, nil
	}
	room, err := c.room(ctx, a.Room)
	if err != nil {
		return "", nil, err
	}
	note := ""
	if a.Action == "resume" {
		g, err := c.groupOf(ctx, room)
		if err != nil {
			return "", nil, err
		}
		if err := c.guard.Start(ctx, g.RoomNames(), "resume"); err != nil {
			return "", nil, err
		}
		note = cappedNote(c.capRooms(ctx, g.RoomNames()), c.guard.Limits.MaxVolume)
	}
	g, err := Transport(ctx, room, a.Action)
	if err != nil {
		return "", nil, err
	}
	c.guard.Note(ctx, fmt.Sprintf("%s in %s", a.Action, strings.Join(g.RoomNames(), ", ")))
	return fmt.Sprintf("Done: %s in %s.", a.Action, strings.Join(g.RoomNames(), ", ")) + note, nil, nil
}

func toolVolume(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Room   string  `json:"room"`
		Group  bool    `json:"group"`
		Device string  `json:"device"`
		Level  flexInt `json:"level"`
		Change flexInt `json:"change"`
		Mute   *bool   `json:"mute"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if a.Mute == nil && !a.Level.set && !a.Change.set {
		return "", nil, errors.New("give level, change or mute")
	}
	want := func(current int) int {
		if a.Level.set {
			return a.Level.v
		}
		return current + a.Change.v
	}

	if a.Device != "" {
		h, err := c.household(ctx)
		if err != nil {
			return "", nil, err
		}
		d, err := h.FindConnect(a.Device)
		if err != nil {
			return "", nil, err
		}
		if a.Mute != nil {
			return "", nil, errors.New("a Spotify device cannot be muted from here; set its level")
		}
		level, err := c.guard.Volume(ctx, d.Name, want(d.Volume), d.Volume)
		if err != nil {
			return "", nil, err
		}
		if _, err := ConnectVolume(ctx, d.Name, level); err != nil {
			return "", nil, err
		}
		return volumeDone(d.Name, want(d.Volume), level), nil, nil
	}

	room, err := c.room(ctx, a.Room)
	if err != nil {
		return "", nil, err
	}
	g, err := c.groupOf(ctx, room)
	if err != nil {
		return "", nil, err
	}

	if a.Mute != nil {
		names := []string{room}
		if a.Group || a.Room == "" {
			names = g.RoomNames()
		}
		for _, name := range names {
			if !*a.Mute {
				if err := c.guard.Unmute(ctx, name); err != nil {
					return "", nil, err
				}
			}
			if _, err := SetMute(ctx, name, *a.Mute); err != nil {
				return "", nil, err
			}
		}
		word := "Muted"
		if !*a.Mute {
			word = "Unmuted"
		}
		c.guard.Note(ctx, word+" "+strings.Join(names, ", "))
		if !a.Level.set && !a.Change.set {
			return word + " " + strings.Join(names, ", ") + ".", nil, nil
		}
	}

	if a.Group {
		where := strings.Join(g.RoomNames(), ", ")
		asked := want(g.Volume)
		level, err := c.guard.Volume(ctx, where, asked, g.Volume)
		if err != nil {
			return "", nil, err
		}
		if _, err := SetGroupVolume(ctx, g.Coordinator, level); err != nil {
			return "", nil, err
		}
		c.stale()
		// A group volume moves every room by its own share, so a room
		// may still end above the cap.
		c.capRooms(ctx, g.RoomNames())
		return volumeDone(where, asked, level), nil, nil
	}

	h, _ := c.household(ctx)
	r, err := h.FindRoom(room)
	if err != nil {
		return "", nil, err
	}
	asked := want(r.Volume)
	level, err := c.guard.Volume(ctx, r.Name, asked, r.Volume)
	if err != nil {
		return "", nil, err
	}
	if _, err := SetRoomVolume(ctx, r.Name, level); err != nil {
		return "", nil, err
	}
	return volumeDone(r.Name, asked, level), nil, nil
}

func volumeDone(where string, asked, set int) string {
	asked = clampInt(asked, 0, 100)
	if set < asked {
		return fmt.Sprintf("Volume in %s is %d, not %d: %d is the loudest the agent may set.", where, set, asked, set)
	}
	return fmt.Sprintf("Volume in %s is %d.", where, set)
}

func toolRoomsSet(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		PlayIn flexList `json:"play_in"`
		From   string   `json:"from"`
		Toggle string   `json:"toggle"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	h, err := c.household(ctx)
	if err != nil {
		return "", nil, err
	}
	var source *Group
	if a.From != "" {
		if source, err = c.groupOf(ctx, a.From); err != nil {
			return "", nil, err
		}
	} else {
		source, _ = pickFocus(h)
	}
	if a.Toggle != "" {
		if len(a.PlayIn) > 0 {
			return "", nil, errors.New("give play_in or toggle, not both")
		}
		if source == nil {
			return "", nil, errors.New("nothing is playing: start music first, then choose its rooms")
		}
		r, err := h.FindRoom(a.Toggle)
		if err != nil {
			return "", nil, err
		}
		for _, name := range source.RoomNames() {
			if name != r.Name {
				a.PlayIn = append(a.PlayIn, name)
			}
		}
		if !source.has(r.UUID) {
			a.PlayIn = append(a.PlayIn, r.Name)
		} else if len(a.PlayIn) == 0 {
			return "", nil, fmt.Errorf("%s is the only room playing; pause it instead", r.Name)
		}
		a.From = source.Coordinator
	}
	if len(a.PlayIn) == 0 {
		return "", nil, errors.New("play_in is required: the rooms that should play")
	}
	// Rooms that would start playing are new music in those rooms.
	var added []string
	for _, name := range a.PlayIn {
		r, err := h.FindRoom(name)
		if err != nil {
			return "", nil, err
		}
		if source == nil || !source.has(r.UUID) {
			added = append(added, r.Name)
		}
	}
	note := ""
	if len(added) > 0 && (source == nil || source.State == "playing") {
		if err := c.guard.Start(ctx, added, "adding "+strings.Join(added, ", ")); err != nil {
			return "", nil, err
		}
		note = cappedNote(c.capRooms(ctx, added), c.guard.Limits.MaxVolume)
	}
	res, err := SetRooms(ctx, a.PlayIn, a.From)
	if err != nil {
		return "", nil, err
	}
	c.guard.Note(ctx, res.Summary())
	return res.Summary() + note, res, nil
}

func toolRoomsMove(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		To   flexList `json:"to"`
		From string   `json:"from"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if len(a.To) == 0 {
		return "", nil, errors.New("to is required: the rooms or the device to move the music to")
	}
	if err := c.guard.Start(ctx, nil, "moving the music to "+strings.Join(a.To, ", ")); err != nil {
		return "", nil, err
	}
	h, err := c.household(ctx)
	if err != nil {
		return "", nil, err
	}
	var rooms []string
	for _, name := range a.To {
		if r, err := h.FindRoom(name); err == nil {
			rooms = append(rooms, r.Name)
		}
	}
	if len(rooms) > 0 {
		// Checked again by room, for the rooms the agent may use.
		if err := c.guard.Start(ctx, rooms, "moving the music to "+strings.Join(rooms, ", ")); err != nil {
			return "", nil, err
		}
	}
	note := cappedNote(c.capRooms(ctx, rooms), c.guard.Limits.MaxVolume)
	res, err := MoveMusic(ctx, a.To, a.From)
	if err != nil {
		return "", nil, err
	}
	c.guard.Note(ctx, res.Summary())
	return res.Summary() + note, res, nil
}

func toolQueue(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Action   string   `json:"action"`
		Room     string   `json:"room"`
		Query    string   `json:"query"`
		Tracks   []string `json:"tracks"`
		Position flexInt  `json:"position"`
		At       string   `json:"at"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	room, err := c.room(ctx, a.Room)
	if err != nil {
		return "", nil, err
	}
	switch a.Action {
	case "show":
		q, err := LoadQueue(ctx, room)
		if err != nil {
			return "", nil, err
		}
		if len(q.Tracks) == 0 {
			return "The queue in " + strings.Join(q.Rooms, ", ") + " is empty.", q, nil
		}
		var b strings.Builder
		for i := range q.Tracks {
			mark := "  "
			if i+1 == q.Position {
				mark = "> "
			}
			fmt.Fprintf(&b, "%s%d. %s\n", mark, i+1, trackText(&q.Tracks[i]))
		}
		return b.String(), q, nil
	case "add":
		items := append([]string{}, a.Tracks...)
		for i := range items {
			items[i] = trackURI(items[i])
		}
		if a.Query != "" {
			items = append(items, a.Query)
		}
		if len(items) == 0 {
			return "", nil, errors.New("give query or tracks to add")
		}
		added := 0
		var last *EnqueueResult
		for _, it := range items {
			res, err := EnqueueViaSonos(ctx, it, room)
			if err != nil {
				if added == 0 {
					return "", nil, err
				}
				return fmt.Sprintf("Added %d, then stopped: %v", added, err), nil, nil
			}
			added, last = added+1, res
		}
		c.guard.Note(ctx, fmt.Sprintf("Queued %d in %s", added, last.Zone))
		return fmt.Sprintf("Added %d to the queue in %s (now %d long).", added, last.Zone, last.NewLength), nil, nil
	case "remove", "play_next", "jump":
		pos := a.Position.v
		if a.At != "" {
			// A row names its place and its track, so a queue that
			// moved on since the tile was drawn is not cut in the
			// wrong place.
			p, id, _ := strings.Cut(a.At, ":")
			n, err := strconv.Atoi(p)
			if err != nil {
				return "", nil, fmt.Errorf("bad at %q", a.At)
			}
			q, err := LoadQueue(ctx, room)
			if err != nil {
				return "", nil, err
			}
			if n < 1 || n > len(q.Tracks) || q.Tracks[n-1].ID != id {
				return "", nil, errors.New("the queue has changed since; look again")
			}
			pos = n
		}
		if pos < 1 {
			return "", nil, errors.New("position is required, counted from 1")
		}
		switch a.Action {
		case "remove":
			err = QueueRemove(ctx, room, pos)
		case "play_next":
			err = QueuePlayNext(ctx, room, pos)
		default:
			g, gerr := c.groupOf(ctx, room)
			if gerr != nil {
				return "", nil, gerr
			}
			if g.State != "playing" {
				if err := c.guard.Start(ctx, g.RoomNames(), "jump"); err != nil {
					return "", nil, err
				}
			}
			err = QueueJump(ctx, room, pos)
		}
		if err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("Queue %s at %d in %s", a.Action, pos, room))
		return fmt.Sprintf("Done: %s at place %d.", strings.ReplaceAll(a.Action, "_", " "), pos), nil, nil
	}
	return "", nil, fmt.Errorf("action must be show, add, remove, play_next or jump, not %q", a.Action)
}

// currentTrack is the Spotify track playing in a room's group.
func (c *pluginCall) currentTrack(ctx context.Context, room string) (string, *TrackView, error) {
	room, err := c.room(ctx, room)
	if err != nil {
		return "", nil, err
	}
	g, err := c.groupOf(ctx, room)
	if err != nil {
		return "", nil, err
	}
	if g.Source != "" {
		return "", nil, fmt.Errorf("%s is on %s, which is not a track", room, g.SourceName)
	}
	if g.Track == nil {
		return "", nil, fmt.Errorf("nothing is playing in %s", room)
	}
	if g.Track.ID == "" {
		return "", nil, fmt.Errorf("%s is playing in %s, but Spotify has no track by that name", trackText(g.Track), room)
	}
	return room, g.Track, nil
}

func toolFeedback(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Verdict string `json:"verdict"`
		Query   string `json:"query"`
		Room    string `json:"room"`
		Note    string `json:"note"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	room := a.Room
	if a.Query == "" {
		r, t, err := c.currentTrack(ctx, a.Room)
		if err != nil {
			return "", nil, err
		}
		room, a.Query = r, "spotify:track:"+t.ID
	}
	info, err := Feedback(ctx, a.Query, room, a.Verdict, a.Note)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("Noted %s for %s by %s.", a.Verdict, info.Title, info.Artist), nil, nil
}

func toolMark(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Note string `json:"note"`
		Room string `json:"room"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	room, _, err := c.currentTrack(ctx, a.Room)
	if err != nil {
		return "", nil, err
	}
	info, err := Mark(ctx, room, a.Note)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("Marked %s by %s: %s", info.Title, info.Artist, a.Note), nil, nil
}

func toolLike(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		On    *bool  `json:"on"`
		Query string `json:"query"`
		Room  string `json:"room"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if a.Query == "" {
		_, t, err := c.currentTrack(ctx, a.Room)
		if err != nil {
			return "", nil, err
		}
		a.Query = "spotify:track:" + t.ID
	}
	if a.On != nil && !*a.On {
		info, err := Unlike(ctx, a.Query)
		if err != nil {
			return "", nil, err
		}
		return fmt.Sprintf("Took %s by %s out of Liked Songs.", info.Title, info.Artist), nil, nil
	}
	info, err := Like(ctx, a.Query)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("Saved %s by %s to Liked Songs.", info.Title, info.Artist), nil, nil
}

func draftText(d *Draft) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Draft %d **%s** (%d tracks, %s)", d.ID, d.Name, len(d.Tracks), draftSaved(d))
	if d.Why != "" {
		b.WriteString(": " + d.Why)
	}
	b.WriteString("\n")
	for i, t := range d.Tracks {
		fmt.Fprintf(&b, "%d. `spotify:track:%s` %s", i+1, t.ID, trackText(&t.TrackView))
		if t.Reason != "" {
			b.WriteString(": " + t.Reason)
		}
		b.WriteString("\n")
	}
	if len(d.Unresolved) > 0 {
		b.WriteString("Not found: " + strings.Join(d.Unresolved, "; ") + "\n")
	}
	return b.String()
}

func toolDraft(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Action string       `json:"action"`
		Draft  flexWord     `json:"draft"`
		Name   string       `json:"name"`
		Why    string       `json:"why"`
		Tracks []DraftInput `json:"tracks"`
		Track  string       `json:"track"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	ref := string(a.Draft)
	needRef := func() error {
		if ref == "" {
			return errors.New("draft is required: its id or name")
		}
		return nil
	}
	var d *Draft
	var err error
	switch a.Action {
	case "list":
		drafts, err := ListDrafts(ctx)
		if err != nil {
			return "", nil, err
		}
		if len(drafts) == 0 {
			return "There are no drafts.", nil, nil
		}
		var b strings.Builder
		for _, d := range drafts {
			fmt.Fprintf(&b, "- draft %d %s (%d tracks, %s)\n", d.ID, d.Name, len(d.Tracks), draftSaved(d))
		}
		return b.String(), drafts, nil
	case "show":
		if err := needRef(); err != nil {
			return "", nil, err
		}
		d, err = GetDraft(ctx, ref)
	case "new":
		if strings.TrimSpace(a.Name) == "" {
			return "", nil, errors.New("name is required for a new draft")
		}
		d, err = CreateDraft(ctx, a.Name, a.Why, a.Tracks)
	case "add":
		if err := needRef(); err != nil {
			return "", nil, err
		}
		if len(a.Tracks) == 0 {
			return "", nil, errors.New("tracks is required: what to add, each with a reason")
		}
		d, err = DraftAdd(ctx, ref, a.Tracks)
	case "drop":
		if err := needRef(); err != nil {
			return "", nil, err
		}
		if a.Track == "" {
			return "", nil, errors.New("track is required: which one to drop")
		}
		d, err = DraftDrop(ctx, ref, a.Track)
	case "edit":
		if err := needRef(); err != nil {
			return "", nil, err
		}
		d, err = DraftEdit(ctx, ref, a.Name, a.Why)
	case "save":
		if err := needRef(); err != nil {
			return "", nil, err
		}
		if d, err = SaveDraft(ctx, ref); err == nil {
			c.guard.Note(ctx, fmt.Sprintf("Saved the draft %q to Spotify (%d tracks)", d.Name, len(d.Tracks)))
			return fmt.Sprintf("Saved %q to Spotify as a private playlist (%d tracks).", d.Name, len(d.Tracks)), d, nil
		}
	case "delete":
		if err := needRef(); err != nil {
			return "", nil, err
		}
		if d, err = DeleteDraft(ctx, ref); err == nil {
			msg := fmt.Sprintf("Deleted the draft %q.", d.Name)
			if d.PlaylistID != "" {
				msg += " The playlist it was saved as on Spotify is untouched."
			}
			return msg, nil, nil
		}
	default:
		return "", nil, fmt.Errorf("action must be list, show, new, add, drop, edit, save or delete, not %q", a.Action)
	}
	if err != nil {
		return "", nil, err
	}
	return draftText(d), d, nil
}

func toolPlaylist(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Action      string `json:"action"`
		Playlist    string `json:"playlist"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Query       string `json:"query"`
		Confirm     string `json:"confirm"`
		Room        string `json:"room"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	need := func(v, what string) error {
		if strings.TrimSpace(v) == "" {
			return errors.New(what + " is required")
		}
		return nil
	}
	switch a.Action {
	case "create":
		if err := need(a.Name, "name"); err != nil {
			return "", nil, err
		}
		pl, err := CreatePlaylist(ctx, a.Name, a.Description, false)
		if err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("Made the playlist %q", pl.Name))
		return fmt.Sprintf("Made the private playlist %q (`spotify:playlist:%s`).", pl.Name, pl.ID), nil, nil
	case "add", "add_current":
		if err := need(a.Playlist, "playlist"); err != nil {
			return "", nil, err
		}
		if a.Action == "add_current" {
			_, t, err := c.currentTrack(ctx, a.Room)
			if err != nil {
				return "", nil, err
			}
			a.Query = "spotify:track:" + t.ID
		}
		if err := need(a.Query, "query"); err != nil {
			return "", nil, err
		}
		info, pl, err := AddToPlaylist(ctx, a.Playlist, a.Query)
		if err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("Added %s to the playlist %q", info.Title, pl.Name))
		return fmt.Sprintf("Added %s by %s to %q.", info.Title, info.Artist, pl.Name), nil, nil
	case "remove":
		if err := need(a.Playlist, "playlist"); err != nil {
			return "", nil, err
		}
		if err := need(a.Query, "query"); err != nil {
			return "", nil, err
		}
		info, pl, err := RemoveFromPlaylist(ctx, a.Playlist, a.Query)
		if err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("Took %s out of the playlist %q", info.Title, pl.Name))
		return fmt.Sprintf("Took %s by %s out of %q.", info.Title, info.Artist, pl.Name), nil, nil
	case "delete":
		if err := need(a.Playlist, "playlist"); err != nil {
			return "", nil, err
		}
		pl, err := resolvePlaylist(ctx, a.Playlist)
		if err != nil {
			return "", nil, err
		}
		if err := c.guard.DeletePlaylist(ctx, pl.Name, a.Confirm); err != nil {
			return "", nil, err
		}
		name, err := DeletePlaylist(ctx, "spotify:playlist:"+string(pl.ID))
		if err != nil {
			return "", nil, err
		}
		c.guard.Note(ctx, fmt.Sprintf("Deleted the playlist %q, as the owner agreed", name))
		return fmt.Sprintf("Deleted the playlist %q.", name), nil, nil
	}
	return "", nil, fmt.Errorf("action must be create, add, remove, add_current or delete, not %q", a.Action)
}

func toolTick(ctx context.Context, c *pluginCall) (string, any, error) {
	if c.caller.Origin != "timer" && c.caller.Origin != "cli" {
		return "", nil, errors.New("tick is the gateway timer's to call")
	}
	now := c.caller.now()
	if rebuildDue(ctx, now) {
		if err := rebuildLists(ctx, now); err != nil {
			// The rooms still get read; the lists are tried again
			// in half an hour, and the For you tile says why not.
			fmt.Fprintln(os.Stderr, "spot: rebuilding Daily and Fresh:", err)
		} else {
			logAction(ctx, c.caller.Origin, "tick", "done", "Rebuilt Daily and Fresh")
		}
	}
	return "ok", nil, nil
}
