package spot

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Grouping: one verb per result. SetRooms makes the music play in exactly
// the rooms named; MoveMusic takes it somewhere else. Both read the
// topology first and work out the joins, the hand-over of the queue and
// the drops, so the Sonos app and spot can both change the household and
// the last writer wins visibly.

// RegroupResult says what a regroup did.
type RegroupResult struct {
	Group   *Group   `json:"group"`             // the group after the change
	Joined  []string `json:"joined,omitempty"`  // rooms added
	Dropped []string `json:"dropped,omitempty"` // rooms taken out
	// Delegated is set when the queue moved to a new coordinator.
	Delegated string `json:"delegated,omitempty"`
}

// Summary is one line for a person.
func (r *RegroupResult) Summary() string {
	var parts []string
	if len(r.Joined) > 0 {
		parts = append(parts, "added "+strings.Join(r.Joined, ", "))
	}
	if len(r.Dropped) > 0 {
		parts = append(parts, "dropped "+strings.Join(r.Dropped, ", "))
	}
	if len(parts) == 0 {
		return "Already playing in " + strings.Join(r.Group.RoomNames(), ", ") + "."
	}
	return "Now in " + strings.Join(r.Group.RoomNames(), ", ") + " (" + strings.Join(parts, "; ") + ")."
}

// SetRooms makes the music play in exactly the rooms named: rooms not yet
// in the group join it, rooms of the group that are not named are dropped.
// from names a room of the group to change; "" picks the group that is
// playing (see pickSource).
func SetRooms(ctx context.Context, playIn []string, from string) (*RegroupResult, error) {
	h, err := LoadHousehold(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := resolveRooms(h, playIn)
	if err != nil {
		return nil, err
	}
	source, err := pickSource(h, from, targets)
	if err != nil {
		return nil, err
	}
	res, err := regroup(ctx, h, source, targets)
	if err != nil {
		return nil, err
	}
	logEvent(ctx, EventRow{Kind: "rooms_set", Zone: nullable(res.Group.Coordinator), Source: nullable("rooms"),
		Payload: marshalPayload(map[string]any{"rooms": res.Group.RoomNames(), "joined": res.Joined, "dropped": res.Dropped})})
	return res, nil
}

// resolveRooms turns names into rooms, without duplicates, in the order
// given.
func resolveRooms(h *Household, names []string) ([]Room, error) {
	var out []Room
	seen := map[string]bool{}
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			continue
		}
		r, err := h.FindRoom(n)
		if err != nil {
			return nil, err
		}
		if !seen[r.UUID] {
			seen[r.UUID] = true
			out = append(out, *r)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("name at least one room; rooms: %s", strings.Join(h.RoomNames(), ", "))
	}
	return out, nil
}

// pickSource chooses the group whose music a regroup is about: the group
// of the room named in from; else the one group that is playing; else,
// with several playing, the one that already holds a target room, then the
// first; else a paused group holding a target room; else the first
// target's own group.
func pickSource(h *Household, from string, targets []Room) (*Group, error) {
	if strings.TrimSpace(from) != "" {
		r, err := h.FindRoom(from)
		if err != nil {
			return nil, err
		}
		return h.GroupOf(r.UUID), nil
	}
	holdsTarget := func(g *Group) bool {
		for _, t := range targets {
			if g.has(t.UUID) {
				return true
			}
		}
		return false
	}
	var playing []*Group
	for i := range h.Groups {
		if h.Groups[i].State == "playing" && h.Groups[i].Source != sourceOther {
			playing = append(playing, &h.Groups[i])
		}
	}
	for _, g := range playing {
		if holdsTarget(g) {
			return g, nil
		}
	}
	if len(playing) > 0 {
		return playing[0], nil
	}
	for i := range h.Groups {
		if h.Groups[i].State == "paused" && holdsTarget(&h.Groups[i]) {
			return &h.Groups[i], nil
		}
	}
	return h.GroupOf(targets[0].UUID), nil
}

// regroup makes source's music play in exactly targets.
func regroup(ctx context.Context, h *Household, source *Group, targets []Room) (*RegroupResult, error) {
	res := &RegroupResult{}
	inTarget := map[string]bool{}
	for _, t := range targets {
		inTarget[t.UUID] = true
	}
	coord := *source.coordinator()
	members := map[string]bool{}
	for _, r := range source.Rooms {
		members[r.UUID] = true
	}

	if !inTarget[coord.UUID] {
		// The room holding the queue is leaving: hand the queue to the
		// first target, which has to be in the group to take it.
		next := targets[0]
		if !members[next.UUID] {
			if err := joinRoom(ctx, next.Host, coord.UUID); err != nil {
				return nil, fmt.Errorf("join %s: %w", next.Name, err)
			}
			members[next.UUID] = true
			res.Joined = append(res.Joined, next.Name)
		}
		if _, err := upnp(ctx, coord.Host, svcAVTransport, "DelegateGroupCoordinationTo",
			"NewCoordinator", next.UUID, "RejoinGroup", "0"); err != nil {
			return nil, fmt.Errorf("hand the queue from %s to %s: %w", coord.Name, next.Name, err)
		}
		res.Delegated = next.Name
		res.Dropped = append(res.Dropped, coord.Name)
		delete(members, coord.UUID)
		coord = next
	}
	for _, t := range targets {
		if t.UUID == coord.UUID || members[t.UUID] {
			continue
		}
		if err := joinRoom(ctx, t.Host, coord.UUID); err != nil {
			return nil, fmt.Errorf("join %s: %w", t.Name, err)
		}
		members[t.UUID] = true
		res.Joined = append(res.Joined, t.Name)
	}
	for _, r := range source.Rooms {
		if inTarget[r.UUID] || !members[r.UUID] {
			continue
		}
		if _, err := upnp(ctx, r.Host, svcAVTransport, "BecomeCoordinatorOfStandaloneGroup"); err != nil {
			return nil, fmt.Errorf("drop %s: %w", r.Name, err)
		}
		res.Dropped = append(res.Dropped, r.Name)
	}

	// Read the result back rather than assume it. The topology settles a
	// moment after the last call.
	after, err := settledGroup(ctx, coord.UUID, inTarget)
	if err != nil {
		return nil, err
	}
	res.Group = after
	return res, nil
}

// joinRoom makes the speaker at host play what the coordinator plays.
func joinRoom(ctx context.Context, host, coordinatorUUID string) error {
	_, err := upnp(ctx, host, svcAVTransport, "SetAVTransportURI",
		"CurrentURI", "x-rincon:"+coordinatorUUID, "CurrentURIMetaData", "")
	return err
}

// settledGroup reads the household until the group of the coordinator
// holds exactly the wanted rooms, for up to two seconds, and returns that
// group as last read.
func settledGroup(ctx context.Context, coordinatorUUID string, want map[string]bool) (*Group, error) {
	var last *Group
	for attempt := 0; attempt < 5; attempt++ {
		h, err := LoadHousehold(ctx)
		if err != nil {
			return nil, err
		}
		g := h.GroupOf(coordinatorUUID)
		if g == nil {
			return nil, fmt.Errorf("the group is gone after the change; run `spot rooms` to see the household")
		}
		last = g
		same := len(g.Rooms) == len(want)
		for _, r := range g.Rooms {
			if !want[r.UUID] {
				same = false
			}
		}
		if same {
			return g, nil
		}
		select {
		case <-ctx.Done():
			return last, nil
		case <-time.After(settleDelay):
		}
	}
	return last, nil
}

// settleDelay is how long to wait between reads of a topology that has
// not settled. A variable so tests do not wait.
var settleDelay = 400 * time.Millisecond

// Transport runs pause, resume, stop, next or previous on the group a room
// is in. Unlike the older Pause/Resume/Next it takes any room of a group,
// not only the coordinator.
func Transport(ctx context.Context, room, action string) (*Group, error) {
	g, err := groupFor(ctx, room)
	if err != nil {
		return nil, err
	}
	host := g.coordinator().Host
	switch action {
	case "pause":
		_, err = upnp(ctx, host, svcAVTransport, "Pause")
	case "resume", "play":
		action = "resume"
		_, err = upnp(ctx, host, svcAVTransport, "Play", "Speed", "1")
	case "stop":
		_, err = upnp(ctx, host, svcAVTransport, "Stop")
	case "next":
		_, err = upnp(ctx, host, svcAVTransport, "Next")
	case "previous":
		_, err = upnp(ctx, host, svcAVTransport, "Previous")
	default:
		return nil, fmt.Errorf("unknown action %q (pause, resume, stop, next, previous)", action)
	}
	if err != nil {
		return nil, err
	}
	logEvent(ctx, EventRow{Kind: action, Zone: nullable(g.Coordinator), Source: nullable("transport")})
	return g, nil
}
