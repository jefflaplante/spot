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
	// when they were queued one by one, connect on a Spotify device.
	Via string `json:"via"`
	// URI and Image are the playlist's or album's address and cover, kept
	// in the history so the Your music tile can count what is played.
	URI   string `json:"uri,omitempty"`
	Image string `json:"image,omitempty"`
	By    string `json:"by,omitempty"`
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
	return playTracksAs(ctx, room, tracks, &PlayResult{Kind: kind, Name: name}, source)
}

// playTracksAs is PlayTracks for a result that already says what the
// tracks are (a playlist's address and cover).
func playTracksAs(ctx context.Context, room string, tracks []*trackInfo, res *PlayResult, source string) (*PlayResult, error) {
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
	res.Tracks, res.Via = len(tracks), "tracks"
	return started(ctx, t, tracks[0], res, source), nil
}

func started(ctx context.Context, t *playTarget, first *trackInfo, res *PlayResult, source string) *PlayResult {
	res.Rooms = t.group.RoomNames()
	if first != nil {
		_ = CacheTrack(ctx, first, -1)
		res.First = viewOf(first)
	}
	payload := map[string]any{"transport": "sonos", "kind": res.Kind, "name": res.Name,
		"queue_size": res.Tracks, "via": res.Via}
	for k, v := range map[string]string{"uri": res.URI, "image": res.Image, "by": res.By} {
		if v != "" {
			payload[k] = v
		}
	}
	e := EventRow{Kind: "play_started", Zone: nullable(t.zone.Name), Source: nullable(source), Payload: marshalPayload(payload)}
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

// playWhole is playContainer for the owner. A member's list has to carry
// their own account, which only single tracks do.
func playWhole(ctx context.Context, t *playTarget, kind, id, title string) (int, error) {
	if isMember() {
		return 0, errors.New("a member's list is queued track by track")
	}
	return playContainer(ctx, t, kind, id, title)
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
		// Someone else's playlist, found by a search.
		c, err := getClient(ctx)
		if err != nil {
			return nil, err
		}
		full, err := c.GetPlaylist(ctx, sp.ID(id))
		if err != nil {
			return nil, fmt.Errorf("read playlist %s: %w", ref, err)
		}
		return &full.SimplePlaylist, nil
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
	uri, image := "spotify:playlist:"+string(pl.ID), pickCover(pl.Images)
	// A list handed over whole names no account, so the speaker would play
	// it with the household's first one: a member's goes track by track.
	if n, err := playWhole(ctx, t, "playlist", string(pl.ID), pl.Name); err == nil {
		return started(ctx, t, nil, &PlayResult{Kind: "playlist", Name: pl.Name, Tracks: n, Via: "container", URI: uri, Image: image}, "playlist"), nil
	}
	tracks, err := playlistTracks(ctx, pl.ID)
	if err != nil {
		return nil, err
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("playlist %q has no tracks", pl.Name)
	}
	return playTracksAs(ctx, room, tracks, &PlayResult{Kind: "playlist", Name: pl.Name, URI: uri, Image: image}, "playlist")
}

// PlayAlbum plays an album in a room. ref is a spotify:album: URI or
// words to search for.
func PlayAlbum(ctx context.Context, room, ref string) (*PlayResult, error) {
	full, err := resolveAlbum(ctx, ref)
	if err != nil {
		return nil, err
	}
	id := full.ID
	res := albumResult(full)
	t, err := targetFor(ctx, room)
	if err != nil {
		return nil, err
	}
	if n, err := playWhole(ctx, t, "album", string(id), full.Name); err == nil {
		res.Tracks, res.Via = n, "container"
		return started(ctx, t, nil, res, "album"), nil
	}
	return playTracksAs(ctx, room, albumTracks(full), res, "album")
}

// albumResult names an album for a play: "Slow Harbor by Paper Lanterns".
func albumResult(full *sp.FullAlbum) *PlayResult {
	res := &PlayResult{Kind: "album", Name: full.Name, URI: "spotify:album:" + string(full.ID), Image: pickCover(full.Images)}
	if len(full.Artists) > 0 {
		res.By = full.Artists[0].Name
		res.Name += " by " + res.By
	}
	return res
}

// albumTracks are an album's tracks with its cover.
func albumTracks(full *sp.FullAlbum) []*trackInfo {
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
	return tracks
}

// resolveAlbum finds an album by its spotify:album: address, else by a
// search for its name.
func resolveAlbum(ctx context.Context, ref string) (*sp.FullAlbum, error) {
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
	return full, nil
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

// PlayOnDevice plays tracks on a Spotify Connect device (a phone, a
// computer) from the first. res says what they are.
func PlayOnDevice(ctx context.Context, device string, tracks []*trackInfo, res *PlayResult, source string) (*PlayResult, error) {
	if len(tracks) == 0 {
		return nil, errors.New("no tracks to play")
	}
	if len(tracks) > playMax {
		tracks = tracks[:playMax]
	}
	d, c, err := connectTarget(ctx, device)
	if err != nil {
		return nil, err
	}
	id := sp.ID(d.ID)
	if !d.Active {
		if err := c.TransferPlayback(ctx, id, false); err != nil {
			return nil, fmt.Errorf("wake %s: %w", d.Name, err)
		}
	}
	uris := make([]sp.URI, len(tracks))
	for i, t := range tracks {
		uris[i] = sp.URI("spotify:track:" + t.TrackID)
	}
	if err := c.PlayOpt(ctx, &sp.PlayOptions{DeviceID: &id, URIs: uris}); err != nil {
		return nil, fmt.Errorf("play on %s: %w", d.Name, err)
	}
	res.Rooms, res.Tracks, res.Via = []string{d.Name}, len(tracks), "connect"
	_ = CacheTrack(ctx, tracks[0], -1)
	res.First = viewOf(tracks[0])
	payload := map[string]any{"transport": "connect", "kind": res.Kind, "name": res.Name, "queue_size": res.Tracks, "via": res.Via}
	for k, v := range map[string]string{"uri": res.URI, "image": res.Image, "by": res.By} {
		if v != "" {
			payload[k] = v
		}
	}
	logEvent(ctx, EventRow{Kind: "play_started", TrackID: nullable(tracks[0].TrackID), ArtistID: nullable(tracks[0].ArtistID),
		Zone: nullable(d.Name), Source: nullable(source), Payload: marshalPayload(payload)})
	return res, nil
}

// QueueContainer adds a whole playlist or album to the queue of a room's
// group: at its end, or with next right after the track playing. It
// returns how many tracks were added and the rooms.
func QueueContainer(ctx context.Context, room, kind, id, title string, tracks func() ([]*trackInfo, error), next bool) (int, []string, error) {
	t, err := targetFor(ctx, room)
	if err != nil {
		return 0, nil, err
	}
	host := t.zone.CoordinatorIP
	rooms := t.group.RoomNames()
	asNext := "0"
	if next {
		asNext = "1"
	}
	prefix, key, class := "1006206c", "1006206c", "object.container.playlistContainer"
	if kind == "album" {
		prefix, key, class = "1004206c", "00040000", "object.container.album.musicAlbum"
	}
	encoded := "spotify%3a" + kind + "%3a" + id
	meta := fmt.Sprintf(
		`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:r="urn:schemas-rinconnetworks-com:metadata-1-0/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/"><item id="%s%s" parentID="-1" restricted="true"><dc:title>%s</dc:title><upnp:class>%s</upnp:class><desc id="cdudn" nameSpace="urn:schemas-rinconnetworks-com:metadata-1-0/">SA_RINCON%d_X_#Svc%d-0-Token</desc></item></DIDL-Lite>`,
		key, encoded, escapeXML(title), class, t.cfg.typ, t.cfg.typ)
	added := 0
	if !isMember() { // see playWhole
		if raw, err := upnp(ctx, host, svcAVTransport, "AddURIToQueue",
			"EnqueuedURI", "x-rincon-cpcontainer:"+prefix+encoded, "EnqueuedURIMetaData", meta,
			"DesiredFirstTrackNumberEnqueued", "0", "EnqueueAsNext", asNext); err == nil {
			added, _ = strconv.Atoi(strings.TrimSpace(soapField(raw, "NumTracksAdded")))
		}
	}
	if added == 0 {
		// The speaker would not take it as one item: add its tracks.
		list, err := tracks()
		if err != nil {
			return 0, nil, err
		}
		if len(list) > playMax {
			list = list[:playMax]
		}
		if next {
			// Each goes right after the one playing, so the last first.
			for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
				list[i], list[j] = list[j], list[i]
			}
		}
		for _, info := range list {
			if err := queueTrack(ctx, host, info, t.cfg, next); err != nil {
				if added == 0 {
					return 0, nil, err
				}
				break
			}
			added++
		}
	}
	logEvent(ctx, EventRow{Kind: "enqueue", Zone: nullable(t.zone.Name), Source: nullable("enqueue"),
		Payload: marshalPayload(map[string]any{"kind": kind, "name": title, "added": added, "next": next})})
	return added, rooms, nil
}

// QueueTracks adds tracks to the queue of a room's group, at its end or
// with next right after the track playing, in the order given.
func QueueTracks(ctx context.Context, room string, list []*trackInfo, next bool) (int, []string, error) {
	t, err := targetFor(ctx, room)
	if err != nil {
		return 0, nil, err
	}
	list = append([]*trackInfo(nil), list...)
	if next {
		for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
			list[i], list[j] = list[j], list[i]
		}
	}
	added := 0
	for _, info := range list {
		if err := queueTrack(ctx, t.zone.CoordinatorIP, info, t.cfg, next); err != nil {
			if added == 0 {
				return 0, nil, err
			}
			break
		}
		_ = CacheTrack(ctx, info, -1)
		added++
	}
	logEvent(ctx, EventRow{Kind: "enqueue", TrackID: nullable(list[0].TrackID), Zone: nullable(t.zone.Name), Source: nullable("enqueue"),
		Payload: marshalPayload(map[string]any{"added": added, "next": next})})
	return added, t.group.RoomNames(), nil
}

// queueTrack adds one track to a speaker's queue, at its end or right
// after the track playing.
func queueTrack(ctx context.Context, host string, info *trackInfo, cfg *spotifyOnSonos, next bool) error {
	asNext := "0"
	if next {
		asNext = "1"
	}
	_, err := upnp(ctx, host, svcAVTransport, "AddURIToQueue",
		"EnqueuedURI", spotifySonosURI(info.TrackID, cfg), "EnqueuedURIMetaData", spotifySonosMetadata(info, cfg),
		"DesiredFirstTrackNumberEnqueued", "0", "EnqueueAsNext", asNext)
	return err
}
