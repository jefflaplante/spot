package spot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// spot as a plugin of a Conduit gateway (protocol 1): `spot conduit
// manifest|call|view`. One run is one request: read it, do the work,
// print one JSON document.
//
// The tools are the agent's way to the music, and the limits (limits.go)
// are enforced here from the call's context, whatever the agent was told.
// The views are the tiles of the Music page. They never touch the network:
// they draw from a state cache (plugin_state.go) that every write call and
// the timer keep fresh.

// PluginProtocol is the protocol version spot speaks.
const PluginProtocol = 1

// pluginVersion is reported in the manifest.
const pluginVersion = "0.7.0"

// pluginNow is the clock, replaced in tests.
var pluginNow = time.Now

type pluginContext struct {
	Origin      string `json:"origin"`
	Principal   string `json:"principal"`
	Interactive bool   `json:"interactive"`
}

type pluginRequest struct {
	Protocol int             `json:"protocol"`
	Tool     string          `json:"tool"`
	View     string          `json:"view"`
	Args     json.RawMessage `json:"args"`
	Context  pluginContext   `json:"context"`
	Supports []string        `json:"supports"`
}

// PluginResult is the answer to `call`.
type PluginResult struct {
	OK              bool     `json:"ok"`
	Content         string   `json:"content,omitempty"`
	Data            any      `json:"data,omitempty"`
	Error           string   `json:"error,omitempty"`
	Changed         []string `json:"changed,omitempty"`
	NextTickSeconds float64  `json:"next_tick_seconds,omitempty"`
}

// pluginCall is one call of a tool.
type pluginCall struct {
	caller Caller
	guard  *Guard
	args   json.RawMessage
	cfg    Config
	// house is the household as last read in this call.
	house *Household
}

// pluginTool is one tool of the manifest.
type pluginTool struct {
	name   string
	desc   string
	write  bool
	schema string // the JSON Schema's "properties" object, and optionally more keys
	run    func(ctx context.Context, c *pluginCall) (content string, data any, err error)
}

func parseRequest(stdin []byte) (pluginRequest, error) {
	var req pluginRequest
	if len(bytes.TrimSpace(stdin)) == 0 {
		req.Context.Origin = "cli"
		return req, nil
	}
	if err := json.Unmarshal(stdin, &req); err != nil {
		return req, fmt.Errorf("the request is not JSON: %w", err)
	}
	return req, nil
}

// args decodes the call's arguments into v, refusing fields v does not
// have, so a model's typo is reported and not dropped.
func (c *pluginCall) decode(v any) error {
	raw := bytes.TrimSpace(c.args)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad arguments: %s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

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

// PluginManifest is the answer to `manifest`.
func PluginManifest() map[string]any {
	var tools []map[string]any
	for _, t := range pluginTools() {
		effect := "read"
		if t.write {
			effect = "write"
		}
		schema := json.RawMessage(`{"type":"object","additionalProperties":false,` + t.schema + `}`)
		m := map[string]any{"name": t.name, "description": t.desc, "input_schema": schema, "effect": effect}
		if t.write {
			m["changes"] = tileViews
		}
		tools = append(tools, m)
	}
	var views []map[string]any
	for _, v := range pluginViews {
		m := map[string]any{"name": v.name, "title": v.title, "description": v.desc}
		if v.sheet {
			m["sheet"] = true
		}
		views = append(views, m)
	}
	return map[string]any{
		"protocol":    PluginProtocol,
		"name":        "spot",
		"version":     pluginVersion,
		"description": "Music at home: Spotify on the Sonos rooms, with playlists, drafts and listening history.",
		"guide":       pluginGuide,
		"tools":       tools,
		"views":       views,
	}
}

const pluginGuide = `Music in the house: Spotify played in the Sonos rooms.

- spot_paths says where spot keeps its token, config and database and what chose each place; it is for the owner's checks and shows no secret.
- Look first: spot_now and spot_rooms say what plays where. Rooms are named as spot_rooms lists them.
- You never start music on your own. spot_play, resuming, adding a room and moving music are refused outside a conversation with the owner, and during quiet hours. Offer, and act on a yes.
- Something already playing is not replaced unless the owner agreed: then pass replace true.
- Volume you set is capped; a cap or a refusal is reported in the result. Say so plainly, do not retry louder.
- Build playlists as drafts (spot_draft: new, add with a reason per track, drop, edit, show). A draft is local until action save writes it to Spotify. Saving and editing are yours to do.
- Deleting a playlist always needs the owner's yes: ask, then call spot_playlist with action delete and confirm set to the playlist's exact name.
- Tracks are named by words to search for or by spotify:track:<id>; pass ids back as you got them.
- spot_mix, spot_daily, spot_fresh, spot_deeper and spot_rabbithole only suggest. To play a suggestion, pass its track ids to spot_play.
- A phone or computer appears in spot_rooms only while its Spotify app was active recently. spot_rooms_move moves the music to or from one.`

// PluginCall runs one tool and returns its answer. It never returns an
// error: a failure is an answer with ok false.
func PluginCall(ctx context.Context, tool string, stdin []byte) PluginResult {
	req, err := parseRequest(stdin)
	if err != nil {
		return PluginResult{Error: err.Error()}
	}
	var t *pluginTool
	for _, cand := range pluginTools() {
		if cand.name == tool {
			cand := cand
			t = &cand
		}
	}
	if t == nil {
		return PluginResult{Error: "spot has no tool named " + tool}
	}
	if tool == "paths" {
		// The report resolves, copies and creates nothing, so it runs
		// before anything that would.
		r := PathsReport(pluginVersion)
		return PluginResult{OK: true, Content: r.Text(), Data: r}
	}
	caller := Caller{Origin: req.Context.Origin, Interactive: req.Context.Interactive, Now: pluginNow()}
	c := &pluginCall{caller: caller, guard: NewGuard(caller, tool), args: req.Args}
	c.cfg, _ = LoadConfig()

	var before map[string]string
	if t.write {
		before = renderTiles(ctx)
	}
	content, data, err := t.run(ctx, c)
	res := PluginResult{OK: err == nil, Content: content, Data: data}
	if err != nil {
		res.Error = err.Error()
	}
	if t.write {
		// Read the rooms again whatever happened: a call that failed
		// half way may still have changed something.
		st, rerr := refreshState(ctx)
		if rerr != nil && err == nil && tool == "tick" {
			res.OK, res.Error = false, rerr.Error()
		}
		res.Changed = changedViews(before, renderTiles(ctx))
		res.NextTickSeconds = nextTick(st, tool != "tick")
	}
	if tool == "find" && err == nil {
		// A search reads Spotify and no speaker, and shows on one tile.
		res.Changed = []string{"find"}
	}
	if tool == "target" && err == nil && !hasString(res.Changed, "target_sheet") {
		// A new default shows on the sheet and on no tile.
		res.Changed = append(res.Changed, "target_sheet")
	}
	return res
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

// PluginView draws one view.
func PluginView(ctx context.Context, name string, stdin []byte) map[string]any {
	req, err := parseRequest(stdin)
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	for _, v := range pluginViews {
		if v.name != name {
			continue
		}
		vc := &viewCall{args: req.Args, sheets: hasString(req.Supports, "surface.sheet.v1"),
			rich: hasString(req.Supports, "surface.rich.v1")}
		vc.cfg, vc.cfgErr = LoadConfig()
		vc.state = loadPluginState(ctx)
		title, root := v.draw(ctx, vc)
		if title == "" {
			title = v.title
		}
		out := map[string]any{"ok": true, "title": title, "root": root}
		if v.span > 0 {
			out["span"] = v.span
		}
		// The header's short line and the tile's column on a wide page:
		// a gateway that knows neither ignores them.
		if vc.detail != "" {
			out["detail"] = vc.detail
		}
		if v.column > 0 {
			out["column"] = v.column
		}
		return out
	}
	return map[string]any{"ok": false, "error": "spot has no view named " + name}
}

func hasString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// RunPlugin is `spot conduit <verb> [name]`: it writes the one JSON
// document and returns an error only for a protocol failure.
func RunPlugin(ctx context.Context, verb, name string, stdin []byte, out *os.File) error {
	var doc any
	switch verb {
	case "manifest":
		doc = PluginManifest()
	case "call":
		if name == "" {
			return errors.New("call needs a tool name")
		}
		doc = PluginCall(ctx, name, stdin)
	case "view":
		if name == "" {
			return errors.New("view needs a view name")
		}
		// The first drawing after an install has no cache to draw
		// from: read the rooms once, so the tiles are not empty until
		// the timer's first round.
		if loadPluginState(ctx).Household == nil {
			_, _ = refreshState(ctx)
		}
		doc = PluginView(ctx, name, stdin)
	default:
		return fmt.Errorf("unknown verb %q (manifest, call, view)", verb)
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(doc)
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
