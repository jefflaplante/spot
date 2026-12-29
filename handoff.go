package spot

import (
	"context"
	"fmt"
	"strings"
	"time"

	sp "github.com/zmb3/spotify/v2"
)

// Move music: take what plays somewhere and carry on with it somewhere
// else. Between rooms that is a regroup (the queue never stops). Between
// the rooms and a Spotify Connect device (the phone on the way out of the
// door, the Mac) it is a hand-off: the target starts the same track at the
// same place with the rest of the queue behind it, and only once the
// target is heard to play is the source stopped. If the target never
// confirms, the source keeps playing and the move is reported as failed.

// MoveResult says what a move did.
type MoveResult struct {
	// Kind is rooms (between rooms), to-device or to-rooms.
	Kind string `json:"kind"`
	From string `json:"from"`
	To   string `json:"to"`
	// Track and PositionMS are where the music was picked up.
	Track      *TrackView `json:"track,omitempty"`
	PositionMS int64      `json:"position_ms,omitempty"`
	// Carried counts the tracks handed over, the current one included.
	Carried int    `json:"carried,omitempty"`
	Group   *Group `json:"group,omitempty"` // the rooms now playing, for a move to rooms
	// Note carries a caveat a person should hear, "" when there is none.
	Note string `json:"note,omitempty"`
}

// Summary is one line for a person.
func (m *MoveResult) Summary() string {
	s := "Moved the music from " + m.From + " to " + m.To + "."
	if m.Note != "" {
		s += " " + m.Note
	}
	return s
}

// handoffMax is the most tracks a hand-off carries.
const handoffMax = 100

// confirmWait and confirmTries bound how long a hand-off waits to hear
// the target play. Variables so tests do not wait.
var (
	confirmWait  = 500 * time.Millisecond
	confirmTries = 12
)

// MoveMusic moves what is playing to the rooms or the one Connect device
// named in to. from names the room or device to move from; "" means
// whatever is playing.
func MoveMusic(ctx context.Context, to []string, from string) (*MoveResult, error) {
	h, cerr := LoadEverything(ctx)
	if h == nil {
		return nil, cerr
	}
	var names []string
	for _, n := range to {
		if strings.TrimSpace(n) != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("name where to move the music; rooms: %s", strings.Join(h.RoomNames(), ", "))
	}

	// Where to: rooms first, a Connect device when no room has the name.
	targets, rerr := resolveRooms(h, names)
	var device *ConnectDevice
	if rerr != nil {
		if len(names) != 1 {
			return nil, rerr
		}
		if cerr != nil {
			return nil, fmt.Errorf("%v (and the Spotify devices could not be listed: %v)", rerr, cerr)
		}
		d, derr := h.FindConnect(names[0])
		if derr != nil {
			return nil, fmt.Errorf("%v; %v", rerr, derr)
		}
		device = d
	}

	// Where from.
	var srcGroup *Group
	var srcDevice *ConnectDevice
	if strings.TrimSpace(from) != "" {
		if r, err := h.FindRoom(from); err == nil {
			srcGroup = h.GroupOf(r.UUID)
			if srcGroup.Source == sourceOther {
				return nil, fmt.Errorf("%s is playing someone else's music, which is theirs to move", srcGroup.Coordinator)
			}
		} else if d, derr := h.FindConnect(from); derr == nil {
			srcDevice = d
		} else {
			return nil, fmt.Errorf("%v; %v", err, derr)
		}
	} else {
		srcGroup, srcDevice = pickMoveSource(h, targets, device)
	}

	switch {
	case device != nil && srcGroup != nil:
		return handToDevice(ctx, srcGroup, device)
	case device != nil && srcDevice != nil:
		if srcDevice.ID == device.ID {
			return nil, fmt.Errorf("the music is already on %s", device.Name)
		}
		return nil, fmt.Errorf("moving between two Spotify devices is not something spot does; pick %s in the Spotify app", device.Name)
	case device != nil:
		return nil, fmt.Errorf("nothing is playing to move to %s", device.Name)
	case srcDevice != nil:
		return handToRooms(ctx, h, srcDevice, targets)
	case srcGroup != nil:
		if srcGroup.Track == nil {
			return nil, fmt.Errorf("nothing is loaded in %s to move", srcGroup.Coordinator)
		}
		fromNames := strings.Join(srcGroup.RoomNames(), ", ")
		res, err := regroup(ctx, h, srcGroup, targets)
		if err != nil {
			return nil, err
		}
		logEvent(ctx, EventRow{Kind: "rooms_move", Zone: nullable(res.Group.Coordinator), Source: nullable("rooms"),
			Payload: marshalPayload(map[string]any{"from": fromNames, "rooms": res.Group.RoomNames()})})
		return &MoveResult{Kind: "rooms", From: fromNames, To: strings.Join(res.Group.RoomNames(), ", "),
			Track: res.Group.Track, PositionMS: res.Group.PositionMS, Group: res.Group}, nil
	}
	return nil, fmt.Errorf("nothing is playing to move")
}

// pickMoveSource chooses what to move when the caller did not say: a
// playing group that is not already exactly the target rooms, else a
// Connect device that is playing, else a paused group with a track that
// is not the target.
func pickMoveSource(h *Household, targets []Room, device *ConnectDevice) (*Group, *ConnectDevice) {
	isTarget := func(g *Group) bool {
		if device != nil || len(g.Rooms) != len(targets) {
			return false
		}
		for _, t := range targets {
			if !g.has(t.UUID) {
				return false
			}
		}
		return true
	}
	for i := range h.Groups {
		if g := &h.Groups[i]; g.State == "playing" && g.Source != sourceOther && !isTarget(g) {
			return g, nil
		}
	}
	for i := range h.Connect {
		if d := &h.Connect[i]; d.Playing && d.Track != nil && (device == nil || d.ID != device.ID) {
			return nil, d
		}
	}
	for i := range h.Groups {
		if g := &h.Groups[i]; g.State == "paused" && g.Track != nil && !isTarget(g) {
			return g, nil
		}
	}
	return nil, nil
}

// handToDevice carries a group's music over to a Connect device.
func handToDevice(ctx context.Context, g *Group, d *ConnectDevice) (*MoveResult, error) {
	if g.Track == nil || g.Track.ID == "" {
		return nil, fmt.Errorf("%s is not playing a Spotify track, so there is nothing Spotify can pick up on %s", g.Coordinator, d.Name)
	}
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	host := g.coordinator().Host

	// The current track, then what is left of the queue.
	ids := []string{g.Track.ID}
	if g.QueuePos > 0 {
		if q, err := browseQueue(ctx, host); err == nil {
			for _, t := range q[min(g.QueuePos, len(q)):] {
				if id := extractSpotifyTrackID(t.URI); id != "" && len(ids) < handoffMax {
					ids = append(ids, id)
				}
			}
		}
	}
	uris := make([]sp.URI, len(ids))
	for i, id := range ids {
		uris[i] = sp.URI("spotify:track:" + id)
	}

	// Read the position as late as possible: the speakers keep playing
	// until the device is heard.
	pos := g.PositionMS
	if pi, err := getPositionInfo(ctx, host); err == nil && extractSpotifyTrackID(pi.URI) == g.Track.ID {
		pos = parseSonosTimeMS(pi.Position)
	}
	devID := sp.ID(d.ID)
	play := &sp.PlayOptions{DeviceID: &devID, URIs: uris, PositionMs: sp.Numeric(pos)}
	if err := c.PlayOpt(ctx, play); err != nil {
		// A device that is listed but asleep takes a transfer first.
		if terr := c.TransferPlayback(ctx, devID, false); terr != nil {
			return nil, fmt.Errorf("start on %s: %w; the music is still playing in %s", d.Name, err, g.Coordinator)
		}
		if err := c.PlayOpt(ctx, play); err != nil {
			return nil, fmt.Errorf("start on %s: %w; the music is still playing in %s", d.Name, err, g.Coordinator)
		}
	}
	if !confirm(ctx, func() bool {
		st, err := c.PlayerState(ctx)
		return err == nil && st != nil && st.Playing && string(st.Device.ID) == d.ID &&
			st.Item != nil && string(st.Item.ID) == g.Track.ID
	}) {
		return nil, fmt.Errorf("%s did not start playing; the music is still playing in %s. Open Spotify on it and try again", d.Name, g.Coordinator)
	}
	// The device plays: now the speakers stop.
	if _, err := upnp(ctx, host, svcAVTransport, "Pause"); err != nil {
		if _, serr := upnp(ctx, host, svcAVTransport, "Stop"); serr != nil {
			return nil, fmt.Errorf("%s is playing, but %s could not be stopped: %w", d.Name, g.Coordinator, err)
		}
	}
	logEvent(ctx, EventRow{Kind: "handoff", TrackID: nullable(g.Track.ID), Zone: nullable(d.Name), Source: nullable("move"),
		Payload: marshalPayload(map[string]any{"from": g.RoomNames(), "to": d.Name, "position_ms": pos, "carried": len(ids)})})
	return &MoveResult{Kind: "to-device", From: strings.Join(g.RoomNames(), ", "), To: d.Name,
		Track: g.Track, PositionMS: pos, Carried: len(ids)}, nil
}

// handToRooms carries a Connect device's music over to rooms.
func handToRooms(ctx context.Context, h *Household, d *ConnectDevice, targets []Room) (*MoveResult, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	st, err := c.PlayerState(ctx)
	if err != nil {
		return nil, fmt.Errorf("read what %s plays: %w", d.Name, err)
	}
	if st == nil || st.Item == nil || string(st.Device.ID) != d.ID {
		return nil, fmt.Errorf("%s is not playing a track to move", d.Name)
	}
	tracks := []*trackInfo{makeTrackInfo(st.Item)}
	note := ""
	if q, err := c.GetQueue(ctx); err == nil && q != nil {
		for i := range q.Items {
			if q.Items[i].ID != "" && len(tracks) < handoffMax {
				tracks = append(tracks, makeTrackInfo(&q.Items[i]))
			}
		}
	} else {
		note = "Spotify would not list what was queued on " + d.Name + ", so only the current track came over."
	}
	for _, t := range tracks {
		_ = CacheTrack(ctx, t, -1)
	}

	// The first room named takes the queue. It plays alone first, so the
	// music starts in one room at once; the others join after.
	first := targets[0]
	if g := h.GroupOf(first.UUID); g.coordinator().UUID != first.UUID {
		if _, err := upnp(ctx, first.Host, svcAVTransport, "BecomeCoordinatorOfStandaloneGroup"); err != nil {
			return nil, fmt.Errorf("free %s from its group: %w", first.Name, err)
		}
	}
	cfg, err := lookupSpotifyService(ctx, first.Host)
	if err != nil {
		return nil, err
	}
	zone := &Zone{Name: first.Name, CoordinatorIP: first.Host, UUID: first.UUID}
	if err := playQueueOnSonos(ctx, zone, tracks, cfg); err != nil {
		return nil, fmt.Errorf("start in %s: %w; the music is still playing on %s", first.Name, err, d.Name)
	}
	// Pick up where the device is now, not where it was when read.
	pos := int64(st.Progress)
	if now, err := c.PlayerState(ctx); err == nil && now != nil && now.Item != nil && now.Item.ID == st.Item.ID {
		pos = int64(now.Progress)
	}
	if pos > 2000 {
		// Best-effort: a seek the speaker refuses leaves the track at
		// its start, which beats not moving at all.
		_, _ = upnp(ctx, first.Host, svcAVTransport, "Seek", "Unit", "REL_TIME", "Target", msToSonosTime(pos))
	}
	want := tracks[0].TrackID
	if !confirm(ctx, func() bool {
		state, err := getTransportInfo(ctx, first.Host)
		if err != nil || (state != "PLAYING" && state != "TRANSITIONING") {
			return false
		}
		pi, err := getPositionInfo(ctx, first.Host)
		return err == nil && extractSpotifyTrackID(pi.URI) == want
	}) {
		return nil, fmt.Errorf("%s did not start playing; the music is still playing on %s", first.Name, d.Name)
	}
	devID := sp.ID(d.ID)
	if err := c.PauseOpt(ctx, &sp.PlayOptions{DeviceID: &devID}); err != nil {
		note = strings.TrimSpace(note + " " + d.Name + " could not be paused; it may still be playing.")
	}

	res := &MoveResult{Kind: "to-rooms", From: d.Name, Track: viewOf(tracks[0]), PositionMS: pos, Carried: len(tracks), Note: note}
	// Now the rest of the rooms.
	after, err := LoadHousehold(ctx)
	if err == nil {
		if g := after.GroupOf(first.UUID); g != nil {
			res.Group = g
			if len(targets) > 1 || len(g.Rooms) > 1 {
				if rr, rerr := regroup(ctx, after, g, targets); rerr == nil {
					res.Group = rr.Group
				} else {
					res.Note = strings.TrimSpace(res.Note + " The other rooms could not be added: " + rerr.Error())
				}
			}
		}
	}
	res.To = first.Name
	if res.Group != nil {
		res.To = strings.Join(res.Group.RoomNames(), ", ")
	}
	logEvent(ctx, EventRow{Kind: "handoff", TrackID: nullable(want), ArtistID: nullable(tracks[0].ArtistID),
		Zone: nullable(first.Name), Source: nullable("move"),
		Payload: marshalPayload(map[string]any{"from": d.Name, "to": res.To, "position_ms": pos, "carried": len(tracks)})})
	return res, nil
}

// confirm asks ok up to confirmTries times, confirmWait apart, and
// reports whether it ever said yes.
func confirm(ctx context.Context, ok func() bool) bool {
	for i := 0; i < confirmTries; i++ {
		if ok() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(confirmWait):
		}
	}
	return false
}
