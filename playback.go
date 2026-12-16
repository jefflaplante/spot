package spot

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	sp "github.com/zmb3/spotify/v2"
)

// Playing a whole playlist, album or draft in a room. A playlist or an
// album is first handed to the speaker as one container, which loads
// however many tracks it has in a single call; if the speaker refuses the
// container, the tracks are queued one by one instead.

// playMax is the most tracks queued one by one.
const playMax = 300

// PlayResult says what was started.
type PlayResult struct {
	Kind   string     `json:"kind"` // playlist, album, draft, tracks
	Name   string     `json:"name"`
	Rooms  []string   `json:"rooms"`
	Tracks int        `json:"tracks"`
	First  *TrackView `json:"first,omitempty"`
	// Via is container when the speaker loaded the list itself, tracks
	// when they were queued one by one.
	Via string `json:"via"`
}

// Summary is one line for a person.
func (p *PlayResult) Summary() string {
	n := ""
	if p.Tracks > 0 {
		n = " (" + strconv.Itoa(p.Tracks) + " tracks)"
	}
	return "Playing " + p.Name + n + " in " + strings.Join(p.Rooms, ", ") + "."
}

// playTarget is the group a named room is in, with what queueing on its
// coordinator needs.
type playTarget struct {
	group *Group
	zone  *Zone
	cfg   *spotifyOnSonos
}

func targetFor(ctx context.Context, room string) (*playTarget, error) {
	g, err := groupFor(ctx, room)
	if err != nil {
		return nil, err
	}
	c := g.coordinator()
	cfg, err := lookupSpotifyService(ctx, c.Host)
	if err != nil {
		return nil, err
	}
	return &playTarget{group: g, zone: &Zone{Name: c.Name, CoordinatorIP: c.Host, UUID: c.UUID}, cfg: cfg}, nil
}

// PlayTracks replaces the queue of a room's group with tracks and plays
// from the first. source says where they came from, for the history.
func PlayTracks(ctx context.Context, room string, tracks []*trackInfo, kind, name, source string) (*PlayResult, error) {
	if len(tracks) == 0 {
		return nil, errors.New("no tracks to play")
	}
	if len(tracks) > playMax {
		tracks = tracks[:playMax]
	}
	t, err := targetFor(ctx, room)
	if err != nil {
		return nil, err
	}
	if err := playQueueOnSonos(ctx, t.zone, tracks, t.cfg); err != nil {
		return nil, err
	}
	return started(ctx, t, tracks[0], &PlayResult{Kind: kind, Name: name, Tracks: len(tracks), Via: "tracks"}, source), nil
}

func started(ctx context.Context, t *playTarget, first *trackInfo, res *PlayResult, source string) *PlayResult {
	res.Rooms = t.group.RoomNames()
	if first != nil {
		_ = CacheTrack(ctx, first, -1)
		res.First = viewOf(first)
	}
	e := EventRow{Kind: "play_started", Zone: nullable(t.zone.Name), Source: nullable(source),
		Payload: marshalPayload(map[string]any{"transport": "sonos", "kind": res.Kind, "name": res.Name,
			"queue_size": res.Tracks, "via": res.Via})}
	if first != nil {
		e.TrackID, e.ArtistID = nullable(first.TrackID), nullable(first.ArtistID)
	}
	logEvent(ctx, e)
	return res
}

// playContainer hands a playlist or album to the speaker as one item.
// It returns how many tracks the speaker loaded.
func playContainer(ctx context.Context, t *playTarget, kind, id, title string) (int, error) {
	prefix, key, class := "1006206c", "1006206c", "object.container.playlistContainer"
	if kind == "album" {
		prefix, key, class = "1004206c", "00040000", "object.container.album.musicAlbum"
	}
	encoded := "spotify%3a" + kind + "%3a" + id
	uri := "x-rincon-cpcontainer:" + prefix + encoded
	meta := fmt.Sprintf(
		`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/"><item id="%s%s" parentID="-1" restricted="true"><dc:title>%s</dc:title><upnp:class>%s</upnp:class><desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON%d_X_#Svc%d-0-Token</desc></item></DIDL-Lite>`,
		key, encoded, escapeXML(title), class, t.cfg.typ, t.cfg.typ)

	host := t.zone.CoordinatorIP
	_ = stopAVT(ctx, host) // an idle speaker refuses Stop; that is fine
	if err := clearQueue(ctx, host); err != nil {
		return 0, fmt.Errorf("clear queue: %w", err)
	}
	raw, err := upnp(ctx, host, svcAVTransport, "AddURIToQueue",
		"EnqueuedURI", uri, "EnqueuedURIMetaData", meta,
		"DesiredFirstTrackNumberEnqueued", "0", "EnqueueAsNext", "0")
	if err != nil {
		return 0, err
	}
	n, _ := strconv.Atoi(strings.TrimSpace(soapField(raw, "NewQueueLength")))
	if n == 0 {
		return 0, errors.New("the speaker loaded no tracks")
	}
	if _, err := upnp(ctx, host, svcAVTransport, "SetAVTransportURI",
		"CurrentURI", "x-rincon-queue:"+t.zone.UUID+"#0", "CurrentURIMetaData", ""); err != nil {
		return 0, err
	}
	if _, err := upnp(ctx, host, svcAVTransport, "Play", "Speed", "1"); err != nil {
		return 0, err
	}
	return n, nil
}

// resolvePlaylist finds one of the user's playlists: by spotify:playlist:
// URI, else by its exact name in any case, else by the one name that
// contains ref.
func resolvePlaylist(ctx context.Context, ref string) (*sp.SimplePlaylist, error) {
	ref = strings.TrimSpace(ref)
	pls, err := myPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	id := strings.TrimPrefix(ref, "spotify:playlist:")
	for i := range pls {
		if string(pls[i].ID) == id || strings.EqualFold(pls[i].Name, ref) {
			return &pls[i], nil
		}
	}
	if strings.HasPrefix(ref, "spotify:playlist:") {
		return nil, fmt.Errorf("playlist %s is not one of yours", ref)
	}
	return findPlaylist(ctx, ref)
}

// playlistTracks reads a playlist's tracks, up to playMax.
func playlistTracks(ctx context.Context, id sp.ID) ([]*trackInfo, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	var out []*trackInfo
	for offset := 0; len(out) < playMax; offset += 100 {
		page, err := c.GetPlaylistItems(ctx, id, sp.Limit(100), sp.Offset(offset))
		if err != nil {
			return nil, fmt.Errorf("read playlist: %w", err)
		}
		for _, it := range page.Items {
			if it.Track.Track != nil && it.Track.Track.ID != "" {
				out = append(out, makeTrackInfo(it.Track.Track))
			}
		}
		if len(page.Items) < 100 {
			break
		}
	}
	return out, nil
}

// PlayPlaylist plays one of the user's playlists in a room.
func PlayPlaylist(ctx context.Context, room, ref string) (*PlayResult, error) {
	pl, err := resolvePlaylist(ctx, ref)
	if err != nil {
		return nil, err
	}
	t, err := targetFor(ctx, room)
	if err != nil {
		return nil, err
	}
	if n, err := playContainer(ctx, t, "playlist", string(pl.ID), pl.Name); err == nil {
		return started(ctx, t, nil, &PlayResult{Kind: "playlist", Name: pl.Name, Tracks: n, Via: "container"}, "playlist"), nil
	}
	tracks, err := playlistTracks(ctx, pl.ID)
	if err != nil {
		return nil, err
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("playlist %q has no tracks", pl.Name)
	}
	return PlayTracks(ctx, room, tracks, "playlist", pl.Name, "playlist")
}

// PlayAlbum plays an album in a room. ref is a spotify:album: URI or
// words to search for.
func PlayAlbum(ctx context.Context, room, ref string) (*PlayResult, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	var id sp.ID
	if strings.HasPrefix(ref, "spotify:album:") {
		id = sp.ID(strings.TrimPrefix(ref, "spotify:album:"))
	} else {
		res, err := c.Search(ctx, ref, sp.SearchTypeAlbum, sp.Limit(1))
		if err != nil {
			return nil, fmt.Errorf("search %q: %w", ref, err)
		}
		if res.Albums == nil || len(res.Albums.Albums) == 0 {
			return nil, fmt.Errorf("no album found for %q", ref)
		}
		id = res.Albums.Albums[0].ID
	}
	full, err := c.GetAlbum(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read album: %w", err)
	}
	name := full.Name
	if len(full.Artists) > 0 {
		name += " by " + full.Artists[0].Name
	}
	t, err := targetFor(ctx, room)
	if err != nil {
		return nil, err
	}
	if n, err := playContainer(ctx, t, "album", string(id), full.Name); err == nil {
		return started(ctx, t, nil, &PlayResult{Kind: "album", Name: name, Tracks: n, Via: "container"}, "album"), nil
	}
	cover := pickCover(full.Images)
	var tracks []*trackInfo
	for _, tr := range full.Tracks.Tracks {
		info := &trackInfo{TrackID: string(tr.ID), Title: tr.Name, Album: full.Name, ImageURL: cover, DurationMS: int64(tr.Duration)}
		if len(tr.Artists) > 0 {
			info.ArtistID, info.Artist = string(tr.Artists[0].ID), tr.Artists[0].Name
		}
		if info.TrackID != "" {
			tracks = append(tracks, info)
		}
	}
	return PlayTracks(ctx, room, tracks, "album", name, "album")
}

// QueueRemove takes the track at a 1-based place out of the queue of a
// room's group.
func QueueRemove(ctx context.Context, room string, position int) error {
	g, err := groupFor(ctx, room)
	if err != nil {
		return err
	}
	if position < 1 {
		return fmt.Errorf("queue places start at 1")
	}
	if _, err := upnp(ctx, g.coordinator().Host, svcAVTransport, "RemoveTrackFromQueue",
		"ObjectID", "Q:0/"+strconv.Itoa(position), "UpdateID", "0"); err != nil {
		return err
	}
	logEvent(ctx, EventRow{Kind: "queue_remove", Zone: nullable(g.Coordinator), Source: nullable("queue"),
		Payload: marshalPayload(map[string]any{"position": position})})
	return nil
}

// QueuePlayNext moves the track at a 1-based place to right after the one
// playing.
func QueuePlayNext(ctx context.Context, room string, position int) error {
	g, err := groupFor(ctx, room)
	if err != nil {
		return err
	}
	host := g.coordinator().Host
	pi, err := getPositionInfo(ctx, host)
	if err != nil {
		return err
	}
	if position < 1 || position == pi.Track {
		return fmt.Errorf("that track is the one playing")
	}
	before := pi.Track + 1
	if position == before {
		return nil // already next
	}
	if _, err := upnp(ctx, host, svcAVTransport, "ReorderTracksInQueue",
		"StartingIndex", strconv.Itoa(position), "NumberOfTracks", "1",
		"InsertBefore", strconv.Itoa(before), "UpdateID", "0"); err != nil {
		return err
	}
	logEvent(ctx, EventRow{Kind: "queue_next", Zone: nullable(g.Coordinator), Source: nullable("queue"),
		Payload: marshalPayload(map[string]any{"position": position})})
	return nil
}

// QueueJump plays the track at a 1-based place in the queue now.
func QueueJump(ctx context.Context, room string, position int) error {
	g, err := groupFor(ctx, room)
	if err != nil {
		return err
	}
	host := g.coordinator().Host
	if _, err := upnp(ctx, host, svcAVTransport, "Seek", "Unit", "TRACK_NR", "Target", strconv.Itoa(position)); err != nil {
		return err
	}
	_, err = upnp(ctx, host, svcAVTransport, "Play", "Speed", "1")
	return err
}

// QueueView is the queue of a room's group as shown to a person.
type QueueView struct {
	Rooms    []string    `json:"rooms"`
	Position int         `json:"position"` // 1-based place of the track playing; 0 when the queue is not what plays
	Tracks   []TrackView `json:"tracks"`
}

// LoadQueue reads the queue of a room's group with titles, covers and
// lengths filled in.
func LoadQueue(ctx context.Context, room string) (*QueueView, error) {
	g, err := groupFor(ctx, room)
	if err != nil {
		return nil, err
	}
	return loadQueueOf(ctx, g)
}

func loadQueueOf(ctx context.Context, g *Group) (*QueueView, error) {
	host := g.coordinator().Host
	raw, err := browseQueue(ctx, host)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(raw))
	for i, t := range raw {
		ids[i] = extractSpotifyTrackID(t.URI)
	}
	known := tracksByID(ctx, ids)
	q := &QueueView{Rooms: g.RoomNames(), Tracks: make([]TrackView, len(raw))}
	for i, t := range raw {
		v := TrackView{ID: ids[i], Title: t.Title, Artist: t.Artist, Album: t.Album}
		if k := known[ids[i]]; k != nil {
			v = *viewOf(k)
		}
		q.Tracks[i] = v
	}
	if mi, err := getMediaInfo(ctx, host); err == nil && strings.HasPrefix(mi.CurrentURI, "x-rincon-queue:") {
		if pi, err := getPositionInfo(ctx, host); err == nil {
			q.Position = pi.Track
		}
	}
	return q, nil
}
