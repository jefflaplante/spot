package spot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	jsonschema "github.com/jefflaplante/aegis-plugin-sdk/schema"
	sp "github.com/zmb3/spotify/v2"
)

// The plugin's tools. A read tool only reports. A write tool changes
// something, and everything that starts or raises sound goes through the
// call's Guard first.

// tileViews are the views shown as tiles; a write call may change any.
var tileViews = []string{"now", "now_compact", "music", "find", "rooms", "next", "foryou", "recent", "limits"}

// propString, propInt, propNumber and propBool are bare properties: a type and no
// description, where the name says enough.
func propString(kv ...any) map[string]any {
	return jsonschema.With(map[string]any{"type": "string"}, kv...)
}
func propInt(kv ...any) map[string]any {
	return jsonschema.With(map[string]any{"type": "integer"}, kv...)
}
func propNumber() map[string]any { return map[string]any{"type": "number"} }
func propBool() map[string]any   { return map[string]any{"type": "boolean"} }

// propNames is a list of names, or one string with commas (flexList).
func propNames(desc string) map[string]any {
	return map[string]any{"description": desc,
		"anyOf": []any{map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, map[string]any{"type": "string"}}}
}

func (s *server) tools() []plugin.Tool {
	roomProp := jsonschema.String("A room name. Left out: where music plays now.")
	startProp := jsonschema.String("A room name. Left out: where spot_target says music starts (the room in use, else the one last used, else the default room).")
	deviceProp := jsonschema.String("A Spotify Connect device, in place of a room.")
	uriProp := "A spotify:playlist:, spotify:album:, spotify:artist: or spotify:track: address."
	none := jsonschema.None()
	const read, write = false, true
	overProp := jsonschema.Boolean("Take the rooms over from someone else's music. Only after the person was told and said yes.")
	signIn := s.tool(signInTool, write, "Sign in to Spotify from the person's own chat, with "+signInCommand+".",
		jsonschema.Object(map[string]any{"text": jsonschema.String("Empty to begin, the address of the last page to finish, or speakers and a room.")}), toolSignIn)
	signIn.Origins = plugin.CLIOnly
	tick := s.tool("tick", write, "Read the rooms and bring the tiles up to date. Called by the gateway's timer.", none, toolTick)
	// The timer's own round, and the command line to try it.
	tick.Origins = plugin.TimerOnly
	return []plugin.Tool{
		s.tool("now", read, "What is playing in every room and on every Spotify device, with position and queue place.", none, toolNow),
		s.tool("rooms", read, "Every room with its group, volume and state, and the Spotify Connect devices in reach.", none, toolNow),
		s.tool("find", read, "Search Spotify for artists, albums, playlists and tracks at once, and show the answer on the Music page's Find music tile. Returns spotify: addresses to pass to spot_play as uri. clear true empties the tile.",
			jsonschema.Object(map[string]any{"q": jsonschema.String("Words to search for."), "clear": propBool()}), toolFind),
		s.tool("dismiss", read, "Put away the For you tile's note on why today's lists could not be made (what: lists_note), until they fail for another reason.",
			jsonschema.Object(map[string]any{"what": propString("enum", []string{"lists_note"})}, "what"), toolDismiss),
		s.tool("search", read, "Search Spotify for tracks. Returns ids to pass to other tools.",
			jsonschema.Object(map[string]any{"query": propString(), "limit": propInt("minimum", 1, "maximum", 20)}, "query"), toolSearch),
		s.tool("history", read, "What was played here, newest first, from spot's own log.",
			jsonschema.Object(map[string]any{"hours": jsonschema.Integer("How far back; default 24."), "limit": propInt(), "room": propString(), "artist": propString()}), toolHistory),
		s.tool("stats", read, "Most played tracks and artists (top, recent) or most skipped (skipped), from spot's own log.",
			jsonschema.Object(map[string]any{"mode": propString("enum", []string{"top", "recent", "skipped"}), "limit": propInt()}), toolStats),
		s.tool("top", read, "The owner's top tracks or artists on Spotify over a short, medium or long range.",
			jsonschema.Object(map[string]any{"kind": propString("enum", []string{"tracks", "artists"}), "range": propString("enum", []string{"short", "medium", "long"}), "limit": propInt()}), toolTop),
		s.tool("recent", read, "What the owner's Spotify account played recently, on any device.",
			jsonschema.Object(map[string]any{"hours": propInt(), "limit": propInt()}), toolRecent),
		s.tool("playlists", read, "The owner's Spotify playlists and spot's drafts.", none, toolPlaylists),
		s.tool("mix", read, "Suggest a mix from the owner's taste, or around a seed track or artist. Suggests only.",
			jsonschema.Object(map[string]any{"seed": propString(), "length": propInt()}), toolMix),
		s.tool("daily", read, "Suggest today's list: long-time favourites not played lately. Suggests only.",
			jsonschema.Object(map[string]any{"length": propInt()}), toolDaily),
		s.tool("fresh", read, "New releases by artists the owner follows. Suggests only.",
			jsonschema.Object(map[string]any{"days": propInt(), "limit": propInt()}), toolFresh),
		s.tool("deeper", read, "Album cuts by one artist, past the singles. Suggests only.",
			jsonschema.Object(map[string]any{"artist": propString(), "per_album": propInt()}, "artist"), toolDeeper),
		s.tool("rabbithole", read, "Walk from a seed artist to related artists the owner likes. Suggests only.",
			jsonschema.Object(map[string]any{"seed": propString(), "length": propInt()}), toolRabbithole),

		s.tool("play", write, "Start music: words to search for (query), a playlist, an album, a draft, a list of track ids, a spotify: address (uri: a playlist, album, artist or track), or what: daily, fresh, mix (around seed when given), or for the artist in seed: artist (top tracks), deeper (album cuts) or rabbithole (a walk to related artists). Give exactly one. It plays in room, or on a Spotify device (a phone, a computer), or where spot_target says when neither is given. Refused outside a conversation with the owner and in quiet hours. Replaces a playing queue only with replace true.",
			jsonschema.Object(map[string]any{"room": startProp, "device": deviceProp, "query": propString(), "playlist": propString(), "album": propString(), "draft": propString(),
				"what":    propString("enum", []string{"daily", "fresh", "mix", "artist", "deeper", "rabbithole"}),
				"seed":    jsonschema.String("An artist's name or spotify:artist: address (for mix, a track's too)."),
				"uri":     jsonschema.String(uriProp),
				"tracks":  jsonschema.Strings("Track ids or spotify:track: URIs, in order."),
				"name":    jsonschema.String("What to call a list of tracks."),
				"replace": propBool(), "take_over": overProp}), toolPlay),
		s.tool("target", write, "Where music starts when a play names no room. With no arguments it says where. room or device picks it, as the owner does on the Music page. default true also writes that room into spot's config as the default room; only the owner may do that.",
			jsonschema.Object(map[string]any{"room": propString(), "device": jsonschema.String("A Spotify Connect device in reach."), "default": propBool()}), toolTarget),
		s.tool("transport", write, "pause, resume, stop, next or previous, in a room's group or on a Spotify device. resume starts music, so it is limited like play.",
			jsonschema.Object(map[string]any{"action": propString("enum", []string{"pause", "resume", "stop", "next", "previous"}), "room": roomProp, "device": deviceProp, "take_over": overProp}, "action"), toolTransport),
		s.tool("volume", write, "Set the volume (level 0 to 100, or change by a step) of a room, of a room's whole group (group true) or of a Spotify device, or mute and unmute. The agent's level is capped.",
			jsonschema.Object(map[string]any{"room": roomProp, "group": propBool(), "device": propString(), "level": propNumber(),
				"change": jsonschema.Number("Steps up (positive) or down (negative) from the current level."), "mute": propBool()}), toolVolume),
		s.tool("rooms_set", write, "Choose the rooms the music plays in: play_in lists exactly the rooms that should play. Adding a room starts music there, so it is limited like play.",
			jsonschema.Object(map[string]any{"play_in": propNames("Room names: a list, or one string with commas."),
				"from":      jsonschema.String("A room of the group to change, when more than one group plays."),
				"toggle":    jsonschema.String("Add this room to the music, or take it out."),
				"take_over": overProp}), toolRoomsSet),
		s.tool("rooms_move", write, "Move the music: to other rooms, or between the rooms and a Spotify device (a phone, a computer), keeping the track, the place in it and the queue. Limited like play.",
			jsonschema.Object(map[string]any{"to": propNames("Room names (a list or one string with commas) or one device name."), "from": propString(), "take_over": overProp}, "to"), toolRoomsMove),
		s.tool("queue", write, "The queue of a room's group: show it, add to it (tracks, words to search for, or uri: a whole playlist or album, an artist's top tracks or a track; at its end, or with next true right after the track playing), or by position remove one, play one next, or jump to one.",
			jsonschema.Object(map[string]any{"action": propString("enum", []string{"show", "add", "remove", "play_next", "jump"}), "room": startProp, "query": propString(),
				"tracks":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"uri":      jsonschema.String("For add: a spotify:playlist:, spotify:album:, spotify:artist: or spotify:track: address."),
				"next":     jsonschema.Boolean("For add with uri: put it right after the track playing."),
				"position": map[string]any{"type": []string{"integer", "string"}, "description": "1-based place in the queue."},
				"at":       jsonschema.String("position:trackid, as a row gives it.")}, "action"), toolQueue),
		s.tool("feedback", write, "Record the owner's verdict on a track (love, hate, skip-forever): the one playing, or one named by query.",
			jsonschema.Object(map[string]any{"verdict": propString("enum", []string{"love", "hate", "skip-forever"}), "query": propString(), "room": roomProp, "note": propString()}, "verdict"), toolFeedback),
		s.tool("mark", write, "Keep a note on the track playing now.",
			jsonschema.Object(map[string]any{"note": propString(), "room": roomProp}, "note"), toolMark),
		s.tool("like", write, "Save a track to the owner's Liked Songs, or with on false take it out: the one playing, or one named by query.",
			jsonschema.Object(map[string]any{"on": propBool(), "query": propString(), "room": roomProp}), toolLike),
		s.tool("draft", write, "Playlist drafts, kept by spot until saved: list, show, new (name, why, tracks), add (tracks with reasons), drop (one track), edit (name, why), save (write it to Spotify as a private playlist), delete (the draft only).",
			jsonschema.Object(map[string]any{"action": propString("enum", []string{"list", "show", "new", "add", "drop", "edit", "save", "delete"}),
				"draft": map[string]any{"type": []string{"string", "integer"}, "description": "A draft's id or name."},
				"name":  propString(), "why": propString(),
				// Each track is a query and a reason; the items are as the
				// tool has always declared them.
				"tracks": map[string]any{"type": "array", "items": map[string]any{"type": "object",
					"properties": map[string]any{"query": propString(), "reason": propString()}, "required": []string{"query"}}},
				"track": jsonschema.String("For drop: the track's id, or words of its title.")}, "action"), toolDraft),
		s.tool("playlist", write, "The owner's Spotify playlists: create, add or remove a track, add_current (the track playing), or delete. delete needs the owner's yes: pass confirm with the playlist's exact name.",
			jsonschema.Object(map[string]any{"action": propString("enum", []string{"create", "add", "remove", "add_current", "delete"}),
				"playlist": propString(), "name": propString(), "description": propString(), "query": propString(), "confirm": propString(), "room": roomProp}, "action"), toolPlaylist),
		tick,
		signIn,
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
		if g.Source == sourceOther {
			b.WriteString(", someone else's music (ask before taking this over)")
		} else if g.Source != "" {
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

// playArgs are what a play names: exactly one of the things to play, and
// optionally where.
type playArgs struct {
	Room     string   `json:"room"`
	Device   string   `json:"device"`
	Query    string   `json:"query"`
	Playlist string   `json:"playlist"`
	Album    string   `json:"album"`
	Draft    flexWord `json:"draft"`
	What     string   `json:"what"`
	Seed     string   `json:"seed"`
	URI      string   `json:"uri"`
	Tracks   []string `json:"tracks"`
	Name     string   `json:"name"`
	Replace  bool     `json:"replace"`
	TakeOver bool     `json:"take_over"`
}

// one checks that a play names exactly one thing and turns a spotify:
// address into the argument it stands for.
func (a *playArgs) one() error {
	given := 0
	for _, s := range []string{a.Query, a.Playlist, a.Album, string(a.Draft), a.What, a.URI} {
		if strings.TrimSpace(s) != "" {
			given++
		}
	}
	if len(a.Tracks) > 0 {
		given++
	}
	if given != 1 {
		return errors.New("give exactly one of query, playlist, album, draft, tracks, uri or what")
	}
	if a.URI == "" {
		return nil
	}
	uri := strings.TrimSpace(a.URI)
	switch kind, _ := uriKind(uri); kind {
	case "playlist":
		a.Playlist = uri
	case "album":
		a.Album = uri
	case "track":
		a.Query = uri
	case "artist":
		a.What, a.Seed = "artist", uri
	default:
		return fmt.Errorf("uri must be a spotify:playlist:, spotify:album:, spotify:artist: or spotify:track: address, not %q", a.URI)
	}
	a.URI = ""
	return nil
}

func toolPlay(ctx context.Context, c *pluginCall) (string, any, error) {
	var a playArgs
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if err := a.one(); err != nil {
		return "", nil, err
	}
	where, err := c.playWhere(ctx, a.Room, a.Device)
	if err != nil {
		return "", nil, err
	}
	if where.Device != "" {
		return c.playOnDevice(ctx, where.Device, &a)
	}
	room := where.Room
	g, err := c.groupOf(ctx, room)
	if err != nil {
		return "", nil, err
	}
	rooms, coordinator := g.RoomNames(), g.Coordinator
	if err := c.guard.Start(ctx, rooms, "play"); err != nil {
		return "", nil, err
	}
	if err := takeOver(g, a.TakeOver); err != nil {
		return "", nil, err
	}
	if err := c.guard.Takeover(ctx, g, a.Replace || g.taken()); err != nil {
		return "", nil, err
	}
	note := cappedNote(c.capRooms(ctx, rooms), c.guard.Limits.MaxVolume)

	var res *PlayResult
	var tracks []*trackInfo
	var reasons map[string]string
	switch {
	case a.Query != "":
		if err := PlayViaSonos(ctx, a.Query, room, WithContinue()); err != nil {
			return "", nil, err
		}
		what := strconv.Quote(a.Query)
		if kind, _ := uriKind(a.Query); kind == "track" {
			what = seedName(ctx, a.Query)
		}
		c.guard.Note(ctx, fmt.Sprintf("Played %s in %s", what, strings.Join(rooms, ", ")))
		_ = SaveState(ctx, sourceKey, playSource{})
		rememberAim(ctx, room, "", false)
		return "Playing " + what + " in " + strings.Join(rooms, ", ") + "." + note, nil, nil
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
		var label string
		if tracks, label, err = c.listFor(ctx, a.What, a.Seed); err == nil {
			res, err = PlayTracks(ctx, room, tracks, a.What, label, "plugin-"+a.What)
		}
	default:
		var label string
		if tracks, label, err = c.namedTracks(ctx, a.Tracks, a.Name); err == nil {
			res, err = PlayTracks(ctx, room, tracks, "tracks", label, "plugin-tracks")
		}
	}
	if err != nil {
		return "", nil, err
	}
	rememberSource(ctx, coordinator, res.Name, c.caller.Origin, tracks, reasons)
	rememberAim(ctx, room, "", false)
	c.guard.Note(ctx, fmt.Sprintf("Played %s in %s", res.Name, strings.Join(res.Rooms, ", ")))
	return res.Summary() + note, res, nil
}

// namedTracks reads the tracks a call lists by id.
func (c *pluginCall) namedTracks(ctx context.Context, ids []string, name string) ([]*trackInfo, string, error) {
	var bare []string
	for _, id := range ids {
		bare = append(bare, strings.TrimPrefix(trackURI(id), "spotify:track:"))
	}
	byID := tracksByID(ctx, bare)
	var tracks []*trackInfo
	for _, id := range bare {
		if t := byID[id]; t != nil {
			tracks = append(tracks, t)
		}
	}
	if len(tracks) == 0 {
		return nil, "", errors.New("none of those track ids were found")
	}
	if name == "" {
		name = fmt.Sprintf("%d tracks", len(tracks))
	}
	return tracks, name, nil
}

// playOnDevice starts what a play names on a Spotify Connect device (a
// phone, a computer): the tracks are handed to Spotify, which plays them
// there.
func (c *pluginCall) playOnDevice(ctx context.Context, device string, a *playArgs) (string, any, error) {
	if err := c.guard.Start(ctx, nil, "play on "+device); err != nil {
		return "", nil, err
	}
	var tracks []*trackInfo
	var err error
	res := &PlayResult{}
	source := "plugin-tracks"
	switch {
	case a.Query != "":
		if err := Play(ctx, a.Query, device, WithContinue()); err != nil {
			return "", nil, err
		}
		what := strconv.Quote(a.Query)
		if kind, _ := uriKind(a.Query); kind == "track" {
			what = seedName(ctx, a.Query)
		}
		rememberAim(ctx, "", device, false)
		c.guard.Note(ctx, fmt.Sprintf("Played %s on %s", what, device))
		return "Playing " + what + " on " + device + ".", nil, nil
	case a.Playlist != "":
		var pl *sp.SimplePlaylist
		if pl, err = resolvePlaylist(ctx, a.Playlist); err == nil {
			res = &PlayResult{Kind: "playlist", Name: pl.Name, URI: "spotify:playlist:" + string(pl.ID), Image: pickCover(pl.Images)}
			source = "playlist"
			tracks, err = playlistTracks(ctx, pl.ID)
		}
	case a.Album != "":
		var full *sp.FullAlbum
		if full, err = resolveAlbum(ctx, a.Album); err == nil {
			res, source, tracks = albumResult(full), "album", albumTracks(full)
		}
	case a.Draft != "":
		var d *Draft
		if d, err = GetDraft(ctx, string(a.Draft)); err == nil {
			res, source = &PlayResult{Kind: "draft", Name: d.Name}, "draft"
			for _, t := range d.Tracks {
				tracks = append(tracks, &trackInfo{TrackID: t.ID, Title: t.Title, Artist: t.Artist, Album: t.Album,
					ImageURL: t.ImageURL, DurationMS: t.DurationMS})
			}
		}
	case a.What != "":
		res.Kind, source = a.What, "plugin-"+a.What
		tracks, res.Name, err = c.listFor(ctx, a.What, a.Seed)
	default:
		res.Kind = "tracks"
		tracks, res.Name, err = c.namedTracks(ctx, a.Tracks, a.Name)
	}
	if err != nil {
		return "", nil, err
	}
	if res, err = PlayOnDevice(ctx, device, tracks, res, source); err != nil {
		return "", nil, err
	}
	rememberAim(ctx, "", device, false)
	c.guard.Note(ctx, fmt.Sprintf("Played %s on %s", res.Name, device))
	n := ""
	if res.Tracks > 0 {
		n = " (" + strconv.Itoa(res.Tracks) + " tracks)"
	}
	return "Playing " + res.Name + n + " on " + device + ".", res, nil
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
		Over   bool   `json:"take_over"`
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
	if a.Action != "pause" {
		g, err := c.groupOf(ctx, room)
		if err != nil {
			return "", nil, err
		}
		if err := takeOver(g, a.Over); err != nil {
			return "", nil, err
		}
		if g.Source == sourceOther && !a.Over {
			return "", nil, &Refusal{Reason: "What is paused in " + strings.Join(g.RoomNames(), ", ") + " is someone else's music. Play something there instead."}
		}
	}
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
		Over   bool     `json:"take_over"`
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
	if err := takeOver(source, a.Over); err != nil {
		return "", nil, err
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
			if err := takeOver(h.GroupOf(r.UUID), a.Over); err != nil {
				return "", nil, err
			}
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
		Over bool     `json:"take_over"`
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
			if err := takeOver(h.GroupOf(r.UUID), a.Over); err != nil {
				return "", nil, err
			}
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
	// The music is there now, so the next play goes there too.
	if len(rooms) > 0 {
		rememberAim(ctx, rooms[0], "", false)
	} else {
		rememberAim(ctx, "", a.To[0], false)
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
		URI      string   `json:"uri"`
		Next     bool     `json:"next"`
		Position flexInt  `json:"position"`
		At       string   `json:"at"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	where, err := c.playWhere(ctx, a.Room, "")
	if err != nil {
		return "", nil, err
	}
	if where.Device != "" {
		return "", nil, fmt.Errorf("the queue on %s is Spotify's to change; name a room", where.Device)
	}
	room := where.Room
	if g, err := c.groupOf(ctx, room); err != nil {
		return "", nil, err
	} else if err := othersQueue(g); err != nil {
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
		if strings.TrimSpace(a.URI) != "" {
			if a.Query != "" || len(a.Tracks) > 0 {
				return "", nil, errors.New("give uri, or query and tracks, not both")
			}
			return c.queueURI(ctx, room, strings.TrimSpace(a.URI), a.Next)
		}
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
	if g.Source == sourceOther {
		return "", nil, fmt.Errorf("what plays in %s is someone else's music", room)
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
	if shelfDue(loadShelf(ctx), now) {
		if err := rebuildShelf(ctx, now); err != nil {
			fmt.Fprintln(os.Stderr, "spot: reading the library for Your music:", err)
		}
	}
	return "ok", nil, nil
}

// queueURI adds an album, a playlist, an artist's top tracks or one track
// to a room's queue: at its end, or with next right after the track
// playing.
func (c *pluginCall) queueURI(ctx context.Context, room, uri string, next bool) (string, any, error) {
	kind, id := uriKind(uri)
	var added int
	var rooms []string
	var name string
	var err error
	switch kind {
	case "playlist":
		var pl *sp.SimplePlaylist
		if pl, err = resolvePlaylist(ctx, uri); err != nil {
			return "", nil, err
		}
		name = pl.Name
		added, rooms, err = QueueContainer(ctx, room, "playlist", id, pl.Name,
			func() ([]*trackInfo, error) { return playlistTracks(ctx, pl.ID) }, next)
	case "album":
		var full *sp.FullAlbum
		if full, err = resolveAlbum(ctx, uri); err != nil {
			return "", nil, err
		}
		name = full.Name
		added, rooms, err = QueueContainer(ctx, room, "album", id, full.Name,
			func() ([]*trackInfo, error) { return albumTracks(full), nil }, next)
	case "artist", "track":
		var tracks []*trackInfo
		if kind == "artist" {
			tracks, name, err = c.listFor(ctx, "artist", uri)
		} else if t := tracksByID(ctx, []string{id})[id]; t != nil {
			tracks, name = []*trackInfo{t}, t.Title
		} else {
			err = fmt.Errorf("track %s was not found", uri)
		}
		if err != nil {
			return "", nil, err
		}
		added, rooms, err = QueueTracks(ctx, room, tracks, next)
	default:
		return "", nil, fmt.Errorf("uri must be a spotify:playlist:, spotify:album:, spotify:artist: or spotify:track: address, not %q", uri)
	}
	if err != nil {
		return "", nil, err
	}
	place := "to the end of the queue"
	if next {
		place = "to play next"
	}
	c.guard.Note(ctx, fmt.Sprintf("Queued %s in %s", name, strings.Join(rooms, ", ")))
	return fmt.Sprintf("Added %s (%s) %s in %s.", name, countWord(added, "track"), place, strings.Join(rooms, ", ")), nil, nil
}
