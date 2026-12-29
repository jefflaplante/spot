package spot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// spot as a plugin of a Conduit gateway (protocol 1): `spot conduit
// manifest|call|view`. One run is one request: read it, do the work,
// print one JSON document. The plugin SDK serves the protocol; this file
// says what spot adds to every call: the agent's limits, the tiles a call
// changed and when the timer should come back.
//
// The tools are the agent's way to the music, and the limits (limits.go)
// are enforced here from the call's context, whatever the agent was told.
// The views are the tiles of the Music page. They never touch the network:
// they draw from a state cache (plugin_state.go) that every write call and
// the timer keep fresh.

// pluginVersion is reported in the manifest.
const pluginVersion = "0.9.0"

// pluginNow is the clock, replaced in tests.
var pluginNow = time.Now

// pluginCall is one call of a tool.
type pluginCall struct {
	call   *plugin.Call
	caller Caller
	guard  *Guard
	cfg    Config
	// house is the household as last read in this call.
	house *Household
}

// toolFunc runs one tool.
type toolFunc func(ctx context.Context, c *pluginCall) (content string, data any, err error)

// decode reads the call's arguments into v, refusing fields v does not
// have, so a model's typo is reported and not dropped.
func (c *pluginCall) decode(v any) error { return c.call.Decode(v) }

// household reads the rooms once per call.
func (c *pluginCall) household(ctx context.Context) (*Household, error) {
	if c.house != nil {
		return c.house, nil
	}
	h, err := LoadEverything(ctx)
	if h == nil {
		return nil, err
	}
	c.house = h
	return h, nil
}

// stale forgets the household after a change.
func (c *pluginCall) stale() { c.house = nil }

// room is the room a call means: the one it names, else where music
// plays, else where it would start (resolveAim).
func (c *pluginCall) room(ctx context.Context, name string) (string, error) {
	if strings.TrimSpace(name) != "" {
		return name, nil
	}
	h, err := c.household(ctx)
	if err != nil {
		return "", err
	}
	if g, _ := pickFocus(h); g != nil {
		return g.Coordinator, nil
	}
	// Nothing plays: the room music would start in.
	if a := resolveAim(h, c.cfg, loadAim(ctx)); a.Room != "" {
		return a.Room, nil
	}
	return "", fmt.Errorf("name a room: nothing is playing, no room was used before and no default room is set (rooms: %s)", strings.Join(h.RoomNames(), ", "))
}

// groupOf is the group a named room is in.
func (c *pluginCall) groupOf(ctx context.Context, room string) (*Group, error) {
	h, err := c.household(ctx)
	if err != nil {
		return nil, err
	}
	r, err := h.FindRoom(room)
	if err != nil {
		return nil, err
	}
	g := h.GroupOf(r.UUID)
	if g == nil {
		return nil, fmt.Errorf("%s is in no group", r.Name)
	}
	return g, nil
}

// capRooms turns the named rooms down to the agent's cap before the agent
// starts music in them. A person's call changes nothing.
func (c *pluginCall) capRooms(ctx context.Context, names []string) []string {
	if !c.caller.Limited() || c.guard.broken != nil {
		return nil
	}
	h, err := c.household(ctx)
	if err != nil {
		return nil
	}
	var capped []string
	for _, name := range names {
		r, err := h.FindRoom(name)
		if err != nil || r.Volume <= c.guard.Limits.MaxVolume {
			continue
		}
		if _, err := SetRoomVolume(ctx, r.Name, c.guard.Limits.MaxVolume); err != nil {
			continue
		}
		logAction(ctx, c.caller.Origin, c.guard.Tool, "capped",
			fmt.Sprintf("volume in %s was %d, set %d before starting music", r.Name, r.Volume, c.guard.Limits.MaxVolume))
		capped = append(capped, r.Name)
	}
	if len(capped) > 0 {
		c.stale()
	}
	return capped
}

func cappedNote(rooms []string, max int) string {
	if len(rooms) == 0 {
		return ""
	}
	return fmt.Sprintf(" Volume in %s was turned down to %d, the loudest the agent may set.", strings.Join(rooms, ", "), max)
}

const pluginGuide = `Music in the house: Spotify played in the Sonos rooms.

- spot_paths says where spot keeps its token, config and database and what chose each place; it is for the owner's checks and shows no secret.
- Look first: spot_now and spot_rooms say what plays where. Rooms are named as spot_rooms lists them.
- You never start music on your own. spot_play, resuming, adding a room and moving music are refused outside a conversation with the owner, and during quiet hours. Offer, and act on a yes.
- The speakers belong to the whole household. "Someone else's music" is another person's: what it is, is not yours to know or guess. Ask before taking a room over, and only on a yes call again with take_over true. Pausing and volume need no asking.
- Something already playing is not replaced unless the owner agreed: then pass replace true.
- Volume you set is capped; a cap or a refusal is reported in the result. Say so plainly, do not retry louder.
- Build playlists as drafts (spot_draft: new, add with a reason per track, drop, edit, show). A draft is local until action save writes it to Spotify. Saving and editing are yours to do.
- Deleting a playlist always needs the owner's yes: ask, then call spot_playlist with action delete and confirm set to the playlist's exact name.
- Tracks are named by words to search for or by spotify:track:<id>; pass ids back as you got them.
- spot_mix, spot_daily, spot_fresh, spot_deeper and spot_rabbithole only suggest. To play a suggestion, pass its track ids to spot_play.
- A phone or computer appears in spot_rooms only while its Spotify app was active recently. spot_rooms_move moves the music to or from one.`

// server is the plugin as one run serves it: the run's context, and the
// plugin, for drawing the tiles before and after a call.
type server struct {
	ctx context.Context
	p   *plugin.Plugin
}

// NewPlugin describes spot to the plugin SDK. ctx bounds everything one
// request does.
func NewPlugin(ctx context.Context) *plugin.Plugin {
	s := &server{ctx: ctx}
	s.p = &plugin.Plugin{
		Name:        "spot",
		Version:     pluginVersion,
		Description: "Music at home: Spotify on the Sonos rooms, with playlists, drafts and listening history.",
		Guide:       pluginGuide,
		Tools:       s.tools(),
		Views:       s.views(),
		Refused:     refused,
		SignIn:      signInTool,
		// The report resolves, copies and creates nothing, so the SDK
		// answers `paths` before anything that would.
		Paths: func() *pathsreport.Report { return PathsReport(pluginVersion) },
	}
	personalize(s.p)
	return s.p
}

// RunPlugin is `spot conduit <verb> [name]`: it writes the one JSON
// document and returns an error only for a protocol failure.
func RunPlugin(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 2 && args[0] == "view" {
		// The first drawing after an install has no cache to draw from:
		// read the rooms once, so the tiles are not empty until the
		// timer's first round.
		if loadPluginState(ctx).Household == nil {
			_, _ = refreshState(ctx)
		}
	}
	return NewPlugin(ctx).Main(args, stdin, stdout)
}

// localFault is a failure of spot's own files (the database, the config
// file): not something the agent or the owner can fix by asking again,
// so it is a protocol failure, not a refusal.
type localFault struct{ err error }

func (e *localFault) Error() string { return e.err.Error() }
func (e *localFault) Unwrap() error { return e.err }

// local marks an error as a local fault.
func local(err error) error {
	if err == nil {
		return nil
	}
	var lf *localFault
	if errors.As(err, &lf) {
		return err
	}
	return &localFault{err: err}
}

// refused says what the caller is told about a failed call. Almost every
// failure is a sentence for the agent or the owner: the speakers or
// Spotify cannot be reached, spot is not signed in, nothing plays, an
// argument is wrong, a limit said no. Only a local fault is not.
func refused(err error) (string, bool) {
	var r *plugin.Refusal
	if errors.As(err, &r) {
		return r.Reason, true
	}
	var lf *localFault
	if errors.As(err, &lf) {
		return "", false
	}
	return err.Error(), true
}

// tool makes one tool of the manifest. A write tool may change any tile.
func (s *server) tool(name string, write bool, desc string, input map[string]any, run toolFunc) plugin.Tool {
	t := plugin.Tool{Name: name, Description: desc, Input: input, Effect: plugin.Read}
	if write {
		t.Effect, t.Changes = plugin.Write, tileViews
	}
	t.Run = func(c *plugin.Call) (*plugin.Result, error) { return s.call(c, name, write, run) }
	return t
}

// call runs one tool: the guard, the tool, then for a write the rooms
// read again, the tiles it changed and when the timer should come back.
// A write that fails still says what it changed, since a call that failed
// half way may have changed something.
func (s *server) call(pc *plugin.Call, tool string, write bool, run toolFunc) (*plugin.Result, error) {
	ctx := s.ctx
	noteOwner()
	interactive := pc.Context.Interactive != nil && *pc.Context.Interactive
	caller := Caller{Origin: pc.Origin(), Interactive: interactive, Now: pluginNow()}
	c := &pluginCall{call: pc, caller: caller, guard: NewGuard(caller, tool)}
	c.cfg, _ = LoadConfig()

	var before map[string]string
	if write {
		before = s.renderTiles()
	}
	content, data, err := run(ctx, c)
	res := &plugin.Result{OK: err == nil, Content: content, Data: data, Changed: []string{}}
	if err != nil {
		reason, ok := refused(err)
		if !ok {
			return nil, err
		}
		res.Error = forPerson(reason)
	}
	if write {
		// Read the rooms again whatever happened: a call that failed
		// half way may still have changed something.
		st, rerr := refreshState(ctx)
		if rerr != nil && err == nil && tool == "tick" {
			// The rooms could not be read: said, never a protocol
			// failure, so the timer keeps its rhythm.
			res.OK, res.Error = false, rerr.Error()
		}
		if changed := changedViews(before, s.renderTiles()); changed != nil {
			res.Changed = changed
		}
		res.NextTickSeconds = nextTick(st, tool != "tick")
	}
	if tool == "find" && err == nil {
		// A search reads Spotify and no speaker, and shows on one tile.
		res.Changed = []string{"find"}
	}
	if tool == "dismiss" && err == nil {
		res.Changed = []string{"foryou"}
	}
	if tool == "target" && err == nil && !hasString(res.Changed, "target_sheet") {
		// A new default shows on the sheet and on no tile.
		res.Changed = append(res.Changed, "target_sheet")
	}
	return res, nil
}

// nextTick says when the timer should next run: a second after the track
// ends, at most 15 seconds while something plays, two minutes when idle.
// After a change it is soon, to read the rooms once they have settled.
func nextTick(st *PluginState, afterChange bool) float64 {
	if st == nil {
		return 0
	}
	next := 120.0
	playing := false
	if st.Household != nil {
		for i := range st.Household.Groups {
			g := &st.Household.Groups[i]
			if g.State != "playing" {
				continue
			}
			playing = true
			if g.Track != nil && g.Track.DurationMS > 0 {
				left := float64(g.Track.DurationMS-g.PositionMS)/1000 + 1
				next = math.Min(next, math.Max(left, 1))
			}
		}
		for _, d := range st.Household.Connect {
			if d.Playing {
				playing = true
			}
		}
	}
	if playing {
		next = math.Min(next, 15)
	}
	if afterChange {
		next = math.Min(next, 5)
	}
	return next
}

// renderTiles draws every tile as a current gateway gets it, for comparing
// before and after a call.
func (s *server) renderTiles() map[string]string {
	out := map[string]string{}
	for _, name := range tileViews {
		res, err := s.p.View(protocol.ViewRequest{Protocol: protocol.Version, View: name, Supports: plugin.AllCapabilities})
		if err != nil {
			out[name] = "error: " + err.Error()
			continue
		}
		b, _ := json.Marshal(res)
		out[name] = string(b)
	}
	return out
}

func hasString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// flexInt is a whole number an argument may carry as a number or as a
// string: a row template fills in strings, a slider gives a number.
type flexInt struct {
	set bool
	v   int
}

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		return nil
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return fmt.Errorf("%q is not a number", s)
	}
	f.set, f.v = true, int(math.Round(n))
	return nil
}

// flexList is a list of names an argument may carry as an array or as one
// string with commas: a button's arguments cannot hold an array.
type flexList []string

func (f *flexList) UnmarshalJSON(b []byte) error {
	var list []string
	if err := json.Unmarshal(b, &list); err == nil {
		*f = nil
		for _, s := range list {
			if s = strings.TrimSpace(s); s != "" {
				*f = append(*f, s)
			}
		}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("must be a name or a list of names")
	}
	*f = nil
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*f = append(*f, p)
		}
	}
	return nil
}
