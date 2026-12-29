package spot

import (
	"context"
	"encoding/xml"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rooms: the household as the Sonos app shows it. A group plays one queue,
// held by its coordinator; the other rooms of the group play in sync. A
// stereo pair or a home theatre set is one room.

// Room is one room of the household.
type Room struct {
	Name   string `json:"name"`
	UUID   string `json:"uuid"`
	Host   string `json:"-"` // address of the room's speaker
	Volume int    `json:"volume"`
	Muted  bool   `json:"muted"`
}

// Group is one or more rooms playing the same thing.
type Group struct {
	ID          string `json:"id"`
	Coordinator string `json:"coordinator"` // the room holding the queue
	Rooms       []Room `json:"rooms"`       // coordinator first
	// State is playing, paused or idle.
	State string     `json:"state"`
	Track *TrackView `json:"track,omitempty"`
	// PositionMS is where the track was when the group was read (ReadAt
	// of the household).
	PositionMS int64 `json:"position_ms"`
	QueuePos   int   `json:"queue_pos,omitempty"` // 1-based; 0 when not playing from the queue
	QueueLen   int   `json:"queue_len,omitempty"`
	Volume     int   `json:"volume"` // the group volume
	// Source says what the group is on when that is not a track: "tv",
	// "line-in" or "radio" ("" for a track, or nothing). SourceName is
	// how to say it: "TV", "Line-in", the station's name or "Radio".
	// Track is nil then.
	Source     string `json:"source,omitempty"`
	SourceName string `json:"source_name,omitempty"`
}

// TrackView is a track as shown to a person.
type TrackView struct {
	ID         string `json:"id,omitempty"` // Spotify track id, "" for another source
	Title      string `json:"title"`
	Artist     string `json:"artist,omitempty"`
	Album      string `json:"album,omitempty"`
	ImageURL   string `json:"image_url,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

// Household is every group, and the Spotify Connect devices beside them.
type Household struct {
	Groups  []Group         `json:"groups"`
	Connect []ConnectDevice `json:"connect,omitempty"`
	ReadAt  time.Time       `json:"read_at"`
}

// RoomNames lists every room, sorted.
func (h *Household) RoomNames() []string {
	var out []string
	for _, g := range h.Groups {
		for _, r := range g.Rooms {
			out = append(out, r.Name)
		}
	}
	sort.Strings(out)
	return out
}

// GroupOf returns the group a room is in.
func (h *Household) GroupOf(uuid string) *Group {
	for i := range h.Groups {
		for _, r := range h.Groups[i].Rooms {
			if r.UUID == uuid {
				return &h.Groups[i]
			}
		}
	}
	return nil
}

// FindRoom resolves a name a person or the agent gave: the exact name in
// any case, else the one room whose name contains it.
func (h *Household) FindRoom(name string) (*Room, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	if want == "" {
		return nil, fmt.Errorf("no room named; rooms: %s", strings.Join(h.RoomNames(), ", "))
	}
	var partial []*Room
	for gi := range h.Groups {
		for ri := range h.Groups[gi].Rooms {
			r := &h.Groups[gi].Rooms[ri]
			low := strings.ToLower(r.Name)
			if low == want {
				return r, nil
			}
			if strings.Contains(low, want) {
				partial = append(partial, r)
			}
		}
	}
	switch len(partial) {
	case 1:
		return partial[0], nil
	case 0:
		return nil, fmt.Errorf("no room matching %q; rooms: %s", name, strings.Join(h.RoomNames(), ", "))
	}
	names := make([]string, len(partial))
	for i, r := range partial {
		names[i] = r.Name
	}
	return nil, fmt.Errorf("%q matches several rooms (%s); name one", name, strings.Join(names, ", "))
}

// coordinator returns the group's coordinating room.
func (g *Group) coordinator() *Room { return &g.Rooms[0] }

// has reports whether the room is in the group.
func (g *Group) has(uuid string) bool {
	for _, r := range g.Rooms {
		if r.UUID == uuid {
			return true
		}
	}
	return false
}

// RoomNames lists the group's rooms, coordinator first.
func (g *Group) RoomNames() []string {
	out := make([]string, len(g.Rooms))
	for i, r := range g.Rooms {
		out[i] = r.Name
	}
	return out
}

// loadTopology reads the groups and their rooms, without volumes or what
// plays.
func loadTopology(ctx context.Context) (*Household, error) {
	state, err := loadZoneGroupState(ctx)
	if err != nil {
		return nil, err
	}
	h := &Household{ReadAt: time.Now()}
	for _, zg := range state {
		g := Group{ID: zg.ID, State: "idle"}
		var rest []Room
		for _, m := range zg.Members {
			if m.Invisible == "1" || m.ZoneName == "" {
				continue
			}
			r := Room{Name: m.ZoneName, UUID: m.UUID, Host: ipFromLocation(m.Location)}
			if m.UUID == zg.Coordinator {
				g.Rooms = append([]Room{r}, g.Rooms...)
				g.Coordinator = r.Name
			} else {
				rest = append(rest, r)
			}
		}
		if g.Coordinator == "" {
			continue // a group of hidden speakers only (a sub on its own)
		}
		sort.Slice(rest, func(i, j int) bool { return rest[i].Name < rest[j].Name })
		g.Rooms = append(g.Rooms, rest...)
		h.Groups = append(h.Groups, g)
	}
	sort.Slice(h.Groups, func(i, j int) bool { return h.Groups[i].Coordinator < h.Groups[j].Coordinator })
	return h, nil
}

// LoadHousehold reads the whole household from the speakers: groups, each
// room's volume and mute, and what each group plays. Speakers are asked in
// parallel; one that does not answer keeps zero values rather than failing
// the read.
func LoadHousehold(ctx context.Context) (*Household, error) {
	h, err := loadTopology(ctx)
	if err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	for gi := range h.Groups {
		g := &h.Groups[gi]
		wg.Add(1)
		go func() {
			defer wg.Done()
			readGroupPlayback(ctx, g)
		}()
		for ri := range g.Rooms {
			r := &g.Rooms[ri]
			wg.Add(1)
			go func() {
				defer wg.Done()
				if v, err := roomVolume(ctx, r.Host); err == nil {
					r.Volume = v
				}
				if m, err := roomMute(ctx, r.Host); err == nil {
					r.Muted = m
				}
			}()
		}
	}
	wg.Wait()
	for gi := range h.Groups {
		g := &h.Groups[gi]
		sum := 0
		for _, r := range g.Rooms {
			sum += r.Volume
		}
		g.Volume = (sum + len(g.Rooms)/2) / len(g.Rooms)
	}
	h.ReadAt = time.Now()
	enrichHousehold(ctx, h)
	return h, nil
}

// readGroupPlayback fills in what a group's coordinator is playing.
func readGroupPlayback(ctx context.Context, g *Group) {
	host := g.coordinator().Host
	state, err := getTransportInfo(ctx, host)
	if err != nil {
		return
	}
	pi, err := getPositionInfo(ctx, host)
	if err != nil {
		return
	}
	switch state {
	case "PLAYING", "TRANSITIONING":
		g.State = "playing"
	case "PAUSED_PLAYBACK":
		g.State = "paused"
	default:
		g.State = "idle"
	}
	if pi.URI == "" {
		g.State = "idle"
		return
	}
	var d didlLite
	if pi.Metadata != "" && pi.Metadata != "NOT_IMPLEMENTED" {
		_ = xml.Unmarshal([]byte(pi.Metadata), &d)
	}
	mi, mierr := getMediaInfo(ctx, host)
	if mierr != nil {
		mi = &mediaInfo{}
	}
	g.Source, g.SourceName = sourceOf(pi.URI, mi, &d)
	if g.Source != "tv" && g.Source != "line-in" && g.State != "idle" || g.Source == "" && parseSonosTimeMS(pi.Position) > 0 {
		// The speakers are the household's, the music is somebody's
		// (house.go). What is not this person's goes no further.
		if !mine(pi.URI, func() bool { return connectIs(ctx, g, d.Item.Title, g.State == "playing") }) {
			g.Source, g.SourceName = sourceOther, otherName
			if g.State == "idle" {
				g.State = "paused"
			}
			return
		}
	}
	if g.Source != "" {
		// The television, a line-in or a station: there is no track to
		// show, like or queue after.
		return
	}
	t := &TrackView{ID: extractSpotifyTrackID(pi.URI), DurationMS: parseSonosTimeMS(pi.Duration),
		Title: d.Item.Title, Artist: d.Item.Creator, Album: d.Item.Album,
		// The speaker's own picture, until Spotify's is known.
		ImageURL: speakerArt(host, d.Item.AlbumArtURI)}
	if t.ID == "" && t.Title == "" {
		// Something with no name and no id: nothing to say is playing.
		g.State = "idle"
		return
	}
	g.Track = t
	g.PositionMS = parseSonosTimeMS(pi.Position)
	if mierr == nil {
		g.QueueLen = mi.NrTracks
		if strings.HasPrefix(mi.CurrentURI, "x-rincon-queue:") {
			g.QueuePos = pi.Track
		}
	}
	if g.State == "idle" && g.PositionMS > 0 {
		// Stopped mid-track: to a person that is paused.
		g.State = "paused"
	}
}

// radioURIs are how a speaker names a station it streams.
var radioURIs = []string{"x-sonosapi-stream:", "x-sonosapi-radio:", "x-sonosapi-hls:", "x-rincon-mp3radio:", "hls-radio:", "aac:"}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// sourceOf names what a group is on when that is not a track, from the
// address the speaker plays: the television, a line-in, or a radio
// station (by its name when the speaker knows it). A station that names
// the track it is on (title and artist) is shown as that track.
func sourceOf(trackURI string, mi *mediaInfo, d *didlLite) (kind, name string) {
	for _, u := range []string{trackURI, mi.CurrentURI} {
		switch {
		case strings.HasPrefix(u, "x-sonos-htastream:"):
			return "tv", "TV"
		case strings.HasPrefix(u, "x-rincon-stream:"):
			return "line-in", "Line-in"
		}
	}
	if !hasAnyPrefix(trackURI, radioURIs...) && !hasAnyPrefix(mi.CurrentURI, radioURIs...) {
		return "", ""
	}
	if d.Item.Title != "" && d.Item.Creator != "" {
		return "", ""
	}
	name = "Radio"
	if mi.CurrentURIMetaData != "" && mi.CurrentURIMetaData != "NOT_IMPLEMENTED" {
		var station didlLite
		if err := xml.Unmarshal([]byte(mi.CurrentURIMetaData), &station); err == nil {
			if s := strings.TrimSpace(station.Item.Title); s != "" {
				name = s
			}
		}
	}
	return "radio", name
}

// speakerArt makes the picture address a speaker gives for a track one a
// client can fetch: an absolute address as it is, a path on the speaker
// ("/getaa?...") against the speaker's own address. Whether a gateway may
// fetch from the speaker is the gateway's to decide.
func speakerArt(host, art string) string {
	art = strings.TrimSpace(art)
	switch {
	case strings.HasPrefix(art, "https://"), strings.HasPrefix(art, "http://"):
		return art
	case strings.HasPrefix(art, "/") && host != "":
		return speakerURL(host, art)
	}
	return ""
}

// roomVolume reads one room's volume.
func roomVolume(ctx context.Context, host string) (int, error) {
	raw, err := upnp(ctx, host, svcRendering, "GetVolume", "Channel", "Master")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(soapField(raw, "CurrentVolume")))
}

func roomMute(ctx context.Context, host string) (bool, error) {
	raw, err := upnp(ctx, host, svcRendering, "GetMute", "Channel", "Master")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(soapField(raw, "CurrentMute")) == "1", nil
}

// SetRoomVolume sets one room's volume, 0 to 100.
func SetRoomVolume(ctx context.Context, room string, level int) (*Room, error) {
	h, err := loadTopology(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.FindRoom(room)
	if err != nil {
		return nil, err
	}
	level = clampInt(level, 0, 100)
	if _, err := upnp(ctx, r.Host, svcRendering, "SetVolume", "Channel", "Master", "DesiredVolume", strconv.Itoa(level)); err != nil {
		return nil, err
	}
	r.Volume = level
	logEvent(ctx, EventRow{Kind: "volume", Zone: nullable(r.Name), Source: nullable("volume"),
		Payload: marshalPayload(map[string]any{"level": level})})
	return r, nil
}

// SetMute mutes or unmutes one room.
func SetMute(ctx context.Context, room string, on bool) (*Room, error) {
	h, err := loadTopology(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.FindRoom(room)
	if err != nil {
		return nil, err
	}
	v := "0"
	if on {
		v = "1"
	}
	if _, err := upnp(ctx, r.Host, svcRendering, "SetMute", "Channel", "Master", "DesiredMute", v); err != nil {
		return nil, err
	}
	r.Muted = on
	logEvent(ctx, EventRow{Kind: "mute", Zone: nullable(r.Name), Source: nullable("mute"),
		Payload: marshalPayload(map[string]any{"on": on})})
	return r, nil
}

// SetGroupVolume sets the volume of the group a room is in. The speakers
// keep their balance: the coordinator scales each room around the group's
// level, as the Sonos app's group slider does.
func SetGroupVolume(ctx context.Context, room string, level int) (*Group, error) {
	h, err := loadTopology(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.FindRoom(room)
	if err != nil {
		return nil, err
	}
	g := h.GroupOf(r.UUID)
	host := g.coordinator().Host
	level = clampInt(level, 0, 100)
	// The snapshot fixes the ratios the next SetGroupVolume scales by.
	if _, err := upnp(ctx, host, svcGroupRender, "SnapshotGroupVolume"); err != nil {
		return nil, err
	}
	if _, err := upnp(ctx, host, svcGroupRender, "SetGroupVolume", "DesiredVolume", strconv.Itoa(level)); err != nil {
		return nil, err
	}
	g.Volume = level
	logEvent(ctx, EventRow{Kind: "volume", Zone: nullable(g.Coordinator), Source: nullable("group-volume"),
		Payload: marshalPayload(map[string]any{"level": level, "rooms": g.RoomNames()})})
	return g, nil
}

// Previous goes back one track on the group a room is in.
func Previous(ctx context.Context, room string) error {
	g, err := groupFor(ctx, room)
	if err != nil {
		return err
	}
	if _, err := upnp(ctx, g.coordinator().Host, svcAVTransport, "Previous"); err != nil {
		return err
	}
	logEvent(ctx, EventRow{Kind: "previous", Zone: nullable(g.Coordinator), Source: nullable("previous")})
	return nil
}

// Seek moves to a position in the current track of the group a room is in.
func Seek(ctx context.Context, room string, positionMS int64) error {
	g, err := groupFor(ctx, room)
	if err != nil {
		return err
	}
	if _, err := upnp(ctx, g.coordinator().Host, svcAVTransport, "Seek",
		"Unit", "REL_TIME", "Target", msToSonosTime(positionMS)); err != nil {
		return err
	}
	logEvent(ctx, EventRow{Kind: "seek", Zone: nullable(g.Coordinator), Source: nullable("seek"),
		Payload: marshalPayload(map[string]any{"position_ms": positionMS})})
	return nil
}

// groupFor returns the group of the room a caller named.
func groupFor(ctx context.Context, room string) (*Group, error) {
	h, err := loadTopology(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.FindRoom(room)
	if err != nil {
		return nil, err
	}
	return h.GroupOf(r.UUID), nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
