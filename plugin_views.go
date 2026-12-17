package spot

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The plugin's views: the tiles of the Music page and the sheets its rows
// open. A view is drawn from the state cache and spot's own database, and
// never asks a speaker or Spotify for anything, so the gateway can draw
// one at any time.

type node = map[string]any

// viewCall is one drawing of a view.
type viewCall struct {
	args   json.RawMessage
	sheets bool // the gateway opens sheets from rows
	// rich: the gateway takes row thumbnails, chips, icons and buttons
	// that open sheets (its surface.rich.v1). Without it a view draws
	// what every gateway takes.
	rich bool
	// detail is the short line for the tile's header, set by the draw.
	detail string
	cfg    Config
	cfgErr error
	state  *PluginState
}

type pluginViewDef struct {
	name, title, desc string
	sheet             bool
	span              int
	// column is where the tile stacks on a wide Music page: now playing
	// over recently played, the rooms, what is next over what to play.
	column int
	draw   func(ctx context.Context, v *viewCall) (title string, root node)
}

var pluginViews = []pluginViewDef{
	{name: "now", title: "Now playing", desc: "The track playing, with transport, like and volume.", span: 1, column: 1, draw: viewNow},
	{name: "now_compact", title: "Now playing", desc: "The track playing in one row, for the Home page.", column: 1, draw: viewNowCompact},
	{name: "music", title: "Your music", desc: "Six playlists and albums as covers: a tap plays one. Also where music plays.", span: 1, column: 2, draw: viewMusic},
	{name: "find", title: "Find music", desc: "Search Spotify and play a result with a tap.", span: 1, column: 3, draw: viewFind},
	{name: "rooms", title: "Rooms", desc: "Every room with its volume, and the other speakers in reach.", span: 1, column: 2, draw: viewRooms},
	{name: "next", title: "Up next", desc: "The queue after the track playing.", span: 1, column: 3, draw: viewNext},
	{name: "foryou", title: "For you", desc: "Daily, Fresh and the playlist drafts.", span: 1, column: 3, draw: viewForYou},
	{name: "recent", title: "Recently", desc: "What was played here lately.", span: 1, column: 1, draw: viewRecent},
	{name: "limits", title: "The agent and music", desc: "What the agent may do with the music, and what it did.", span: 1, column: 2, draw: viewLimits},
	{name: "rooms_sheet", title: "Rooms", desc: "Choose the rooms that play, or move the music.", sheet: true, draw: viewRoomsSheet},
	{name: "draft", title: "Draft", desc: "One playlist draft and its tracks.", sheet: true, draw: viewDraft},
	{name: "target_sheet", title: "Where music plays", desc: "Choose the room or device music starts on, and the default room.", sheet: true, draw: viewTargetSheet},
	{name: "library", title: "Your music", desc: "Every playlist and saved album.", sheet: true, draw: viewLibrary},
	{name: "artist", title: "Artist", desc: "Ways to start one artist's music.", sheet: true, draw: viewArtist},
}

// renderTiles draws every tile, for comparing before and after a call.
func renderTiles(ctx context.Context) map[string]string {
	out := map[string]string{}
	for _, name := range tileViews {
		doc := PluginView(ctx, name, []byte(`{"supports":["surface.sheet.v1"]}`))
		b, _ := json.Marshal(doc)
		out[name] = string(b)
	}
	return out
}

// changedViews names the tiles whose drawing differs, and with them the
// sheets that show the same things.
func changedViews(before, after map[string]string) []string {
	var out []string
	for _, name := range tileViews {
		if before[name] != after[name] {
			out = append(out, name)
		}
	}
	if hasString(out, "rooms") || hasString(out, "now") {
		out = append(out, "rooms_sheet")
	}
	if hasString(out, "foryou") {
		out = append(out, "draft")
	}
	if hasString(out, "music") || hasString(out, "rooms") || hasString(out, "now") {
		out = append(out, "target_sheet", "library", "artist")
	}
	return out
}

// ---- small builders

func text(value string, kv ...any) node {
	return with(node{"type": "text", "value": value}, kv...)
}

func with(n node, kv ...any) node {
	for i := 0; i+1 < len(kv); i += 2 {
		n[kv[i].(string)] = kv[i+1]
	}
	return n
}

func stack(axis string, gap int, children ...node) node {
	kept := make([]node, 0, len(children))
	for _, c := range children {
		if c != nil {
			kept = append(kept, c)
		}
	}
	return node{"type": "stack", "axis": axis, "gap": gap, "children": kept}
}

func button(id, label, tool string, args node, kv ...any) node {
	return with(node{"type": "action", "action_id": id, "label": label,
		"plugin": node{"tool": tool, "args": args}}, kv...)
}

func round(id, label, icon, tool string, args node, kv ...any) node {
	return button(id, label, tool, args, append([]any{"icon", icon, "style", "round"}, kv...)...)
}

// slug makes a node id out of a name.
func slug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "x"
	}
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// chip is a small boxed label; a plain label where chips are not drawn.
func (v *viewCall) chip(value, tone string) node {
	if !v.rich {
		return text(value, "style", "label", "tone", tone)
	}
	return text(strings.ToUpper(value), "style", "chip", "tone", tone)
}

// chips is a row of chips for names, the first few and a count of the
// rest: a row does not wrap.
func (v *viewCall) chips(names []string, tone string) node {
	if !v.rich {
		return text(strings.Join(names, " · "), "style", "label", "tone", tone)
	}
	const show = 3
	var kids []node
	for i, n := range names {
		if i == show && len(names) > show+1 {
			kids = append(kids, v.chip(fmt.Sprintf("+%d", len(names)-show), tone))
			break
		}
		kids = append(kids, v.chip(n, tone))
	}
	return stack("h", 6, kids...)
}

// thumb gives a row its cover, where rows can have one.
func (v *viewCall) thumb(it node, t *TrackView) {
	if !v.rich || t == nil || t.ImageURL == "" {
		return
	}
	alt := "Cover of " + t.Album
	if t.Album == "" {
		alt = "Cover of " + t.Title
	}
	it["image"] = node{"url": t.ImageURL, "alt": alt}
}

func countWord(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

func cover(t *TrackView, side int) node {
	if t == nil || t.ImageURL == "" {
		return nil
	}
	alt := "Cover of " + t.Album
	if t.Album == "" {
		alt = "Cover of " + t.Title
	}
	return node{"type": "image", "url": t.ImageURL, "alt": alt, "fit": "cover", "width": side, "height": side}
}

func playhead(st *PluginState, t *TrackView) node {
	if t == nil || t.DurationMS <= 0 || st.HeadAt.IsZero() {
		return nil
	}
	pos := st.HeadPos
	if pos > t.DurationMS {
		pos = t.DurationMS
	}
	if pos < 0 {
		pos = 0
	}
	return node{"type": "progress", "value": float64(int(float64(pos)/float64(t.DurationMS)*1000)) / 1000,
		"playhead": node{"position_ms": pos, "duration_ms": t.DurationMS, "playing": st.HeadPlaying,
			"as_of": st.HeadAt.UTC().Format("2006-01-02T15:04:05Z")}}
}

func agentName(cfg Config) string {
	if n := strings.TrimSpace(cfg.AgentName); n != "" {
		return n
	}
	return "The agent"
}

// target is the argument that names what a button acts on.
func target(g *Group, d *ConnectDevice) (string, string) {
	if d != nil {
		return "device", d.Name
	}
	return "room", g.Coordinator
}

// ---- now

func viewNow(ctx context.Context, v *viewCall) (string, node) {
	st := v.state
	g, d := st.focus()
	if g == nil && d == nil {
		return "", stack("v", 8,
			text("Nothing is playing.", "tone", "muted"),
			text("Tap a cover in Your music, search in Find music, or ask for something.", "style", "caption", "tone", "muted"),
			v.playsOn(ctx, "aim-now"))
	}
	var t *TrackView
	var where []string
	playing := false
	volume := 0
	muted := false
	if g != nil {
		t, where, playing, volume = g.Track, g.RoomNames(), g.State == "playing", g.Volume
		muted = true
		for _, r := range g.Rooms {
			muted = muted && r.Muted
		}
	} else {
		t, where, playing, volume = d.Track, []string{d.Name}, d.Playing, d.Volume
	}
	// A group on the television, a line-in or a station has no track:
	// its name stands where the title would, and nothing can be liked,
	// added or skipped.
	source := ""
	if g != nil && g.Source != "" {
		source = g.Source
		t = &TrackView{Title: g.SourceName}
	}
	if t == nil {
		t = &TrackView{Title: "Unknown track"}
	}
	if t.Title == "" {
		t = &TrackView{ID: t.ID, Title: "A track with no name", Artist: t.Artist, Album: t.Album,
			ImageURL: t.ImageURL, DurationMS: t.DurationMS}
	}
	key, name := target(g, d)

	sub := t.Artist
	if t.Album != "" {
		if sub != "" {
			sub += " · "
		}
		sub += t.Album
	}
	info := stack("v", 5, text(t.Title, "style", "title"))
	kids := info["children"].([]node)
	if sub != "" {
		kids = append(kids, text(sub, "tone", "muted"))
	}
	kids = append(kids, v.chips(where, "accent"))
	if g != nil {
		v.detail = countWord(len(where), "room")
	} else {
		v.detail = deviceKind(d)
	}
	if g != nil && source == "" {
		if src := sourceFor(ctx, g.Coordinator, t.ID); src != nil && src.Label != "" {
			line := "From “" + src.Label + "”"
			if src.Origin == "agent" {
				line = agentName(v.cfg) + ": from “" + src.Label + "”"
			}
			kids = append(kids, text(line, "style", "caption", "tone", "info"))
		}
	}
	info["children"] = kids
	info["grow"] = 1

	var transport []node
	if t.ID != "" && g != nil {
		icon, label := "heart", "Like"
		if st.Liked {
			icon, label = "heart-fill", "Unlike"
		}
		transport = append(transport, round("like", label, icon, "like", node{"on": !st.Liked, "room": g.Coordinator}, "on", st.Liked))
	}
	if source == "" {
		transport = append(transport, round("previous", "Previous", "previous", "transport", node{"action": "previous", key: name}))
	}
	switch {
	case source == "tv":
		// The television is not paused from here.
	case playing:
		transport = append(transport, round("pause", "Pause", "pause", "transport", node{"action": "pause", key: name}, "on", true))
	default:
		transport = append(transport, round("play", "Play", "play", "transport", node{"action": "resume", key: name}, "on", true))
	}
	if source == "" {
		transport = append(transport, round("next", "Next", "next", "transport", node{"action": "next", key: name}))
	}
	if t.ID != "" && g != nil && len(st.Playlists) > 0 {
		var opts []node
		for i, p := range st.Playlists {
			if i == 8 || len(p) > 60 {
				break
			}
			opts = append(opts, node{"value": p, "label": p})
		}
		if len(opts) > 0 {
			transport = append(transport, round("add", "Add to playlist", "playlist-add", "playlist",
				node{"action": "add_current", "playlist": "{{form.playlist}}", "room": g.Coordinator},
				"form", node{"title": "Add to playlist", "fields": []node{
					{"name": "playlist", "label": "Playlist", "kind": "choice", "options": opts}}}))
		}
	}

	var vol node
	slider := node{"type": "slider", "id": "vol-now", "label": "Volume, " + strings.Join(where, " and "),
		"value": clampInt(volume, 0, 100), "min": 0, "max": 100, "step": 1, "tone": "accent", "grow": 1}
	if g != nil {
		slider["plugin"] = node{"tool": "volume", "args": node{"room": g.Coordinator, "group": true, "level": "{{input.value}}"}}
		icon, label := "speaker", "Mute"
		if muted {
			icon, label = "speaker-mute", "Unmute"
		}
		vol = stack("h", 10,
			round("mute", label, icon, "volume", node{"room": g.Coordinator, "group": true, "mute": !muted}, "tone", "muted"),
			slider)
		vol["align"] = "center"
	} else if d.Type != "Smartphone" {
		slider["plugin"] = node{"tool": "volume", "args": node{"device": d.Name, "level": "{{input.value}}"}}
		vol = slider
	}

	head := stack("h", 12, cover(t, 112), info)
	var row node
	if len(transport) > 0 {
		row = stack("h", 12, transport...)
		row["align"] = "center"
	}
	return "", stack("v", 12, head, playhead(st, t), row, vol)
}

func viewNowCompact(ctx context.Context, v *viewCall) (string, node) {
	st := v.state
	g, d := st.focus()
	if g == nil && d == nil {
		return "", text("Nothing is playing.", "tone", "muted")
	}
	var t *TrackView
	playing := false
	if g != nil {
		t, playing = g.Track, g.State == "playing"
	} else {
		t, playing = d.Track, d.Playing
	}
	source := ""
	if g != nil && g.Source != "" {
		source = g.Source
		t = &TrackView{Title: g.SourceName, Artist: strings.Join(g.RoomNames(), " · ")}
	}
	if t == nil {
		t = &TrackView{Title: "Unknown track"}
	}
	if t.Title == "" {
		t = &TrackView{Title: "A track with no name", Artist: t.Artist, ImageURL: t.ImageURL, DurationMS: t.DurationMS}
	}
	key, name := target(g, d)
	info := stack("v", 3, text(t.Title, "weight", "medium"))
	if t.Artist != "" {
		info["children"] = append(info["children"].([]node), text(t.Artist, "style", "caption", "tone", "muted"))
	}
	info["grow"] = 1
	toggle := round("play", "Play", "play", "transport", node{"action": "resume", key: name}, "on", true)
	if playing {
		toggle = round("pause", "Pause", "pause", "transport", node{"action": "pause", key: name}, "on", true)
	}
	next := round("next", "Next", "next", "transport", node{"action": "next", key: name})
	if source != "" {
		next = nil
		if source == "tv" {
			toggle = nil
		}
	}
	row := stack("h", 10, cover(t, 52), info, toggle, next)
	row["align"] = "center"
	return "", stack("v", 8, row, playhead(st, t))
}

// ---- rooms

func stateLabel(state string) node {
	switch state {
	case "playing":
		return text("Playing", "style", "label", "tone", "ok")
	case "paused":
		return text("Paused", "style", "label", "tone", "warn")
	}
	return text("Idle", "style", "label", "tone", "muted")
}

const connectNote = "A phone or computer appears here only while its Spotify app was active recently."

func deviceKind(d *ConnectDevice) string {
	switch d.Type {
	case "Smartphone":
		return "Phone"
	case "Computer":
		return "Computer"
	case "Tablet":
		return "Tablet"
	}
	return "Speaker"
}

// groupLine says in one line what a group is on: the track, the source
// (TV, Line-in, a station), or that nothing plays. It is never empty.
func groupLine(g *Group) string {
	switch {
	case g.Source != "":
		return g.SourceName
	case g.Track == nil || g.State == "idle":
		return "Nothing playing"
	}
	what := g.Track.Title
	if what == "" {
		what = "A track with no name"
	}
	if g.Track.Artist != "" {
		what += " · " + g.Track.Artist
	}
	return what
}

func viewRooms(ctx context.Context, v *viewCall) (string, node) {
	h := v.state.Household
	if h == nil || len(h.Groups) == 0 {
		return "", text("The rooms have not been read yet.", "tone", "muted")
	}
	var kids []node
	first := true
	speakers := 0
	at := v.aim(ctx)
	for gi := range h.Groups {
		g := &h.Groups[gi]
		for ri := range g.Rooms {
			r := &g.Rooms[ri]
			if !first {
				kids = append(kids, node{"type": "divider"})
			}
			first = false
			speakers++
			title, with := r.Name, ""
			if len(g.Rooms) > 1 {
				var others []string
				for _, o := range g.Rooms {
					if o.UUID != r.UUID {
						others = append(others, o.Name)
					}
				}
				with = "· with " + strings.Join(others, ", ")
			}
			what := groupLine(g)
			tone := "muted"
			if g.State == "playing" {
				tone = "accent"
			}
			label := r.Name + " volume"
			if r.Muted {
				label += ", muted"
				what += " · muted"
			}
			var head node
			if v.rich {
				// A speaker, the room, and who it plays with in the accent.
				name := text(title, "weight", "medium")
				var also node
				if with != "" {
					also = text(with, "style", "caption", "tone", "accent", "grow", 1)
				} else {
					name["grow"] = 1
				}
				icon := "speaker"
				if r.Muted {
					icon = "speaker-mute"
				}
				head = stack("h", 8, node{"type": "icon", "name": icon, "size": "s", "tone": tone}, name, also, stateLabel(g.State))
				head["align"] = "center"
			} else {
				if with != "" {
					title += " " + with
				}
				head = stack("h", 8, text(title, "weight", "medium", "grow", 1), stateLabel(g.State))
			}
			// Where the next play goes: said on its room, offered on the others.
			var line node
			if hasString(at.Rooms, r.Name) {
				line = stack("h", 8, text(what, "style", "caption", "tone", "muted", "grow", 1),
					text("Music starts here", "style", "caption", "tone", "accent"))
				line["align"] = "center"
			} else {
				line = stack("h", 8, text(what, "style", "caption", "tone", "muted", "grow", 1),
					button("here-"+slug(r.Name), "Play here", "target", node{"room": r.Name}))
				line["align"] = "center"
			}
			kids = append(kids, stack("v", 2, head,
				line,
				node{"type": "slider", "id": "vol-" + slug(r.Name), "label": label, "value": clampInt(r.Volume, 0, 100),
					"min": 0, "max": 100, "step": 1, "tone": tone,
					"plugin": node{"tool": "volume", "args": node{"room": r.Name, "level": "{{input.value}}"}}}))
		}
	}
	v.detail = countWord(speakers, "speaker")
	if v.sheets && v.rich {
		row := stack("h", 10,
			node{"type": "action", "action_id": "move", "label": "Move music…", "icon": "move", "tone": "accent", "grow": 1,
				"sheet": node{"view": "rooms_sheet", "args": node{"mode": "move"}}},
			node{"type": "action", "action_id": "group", "label": "Group…", "icon": "group", "grow": 1,
				"sheet": node{"view": "rooms_sheet", "args": node{"mode": "group"}}})
		kids = append(kids, row)
	} else if v.sheets {
		kids = append(kids, node{"type": "list", "id": "arrange", "items": []node{
			{"id": "move", "title": "Move music…", "subtitle": "To other rooms, or to a phone or computer",
				"sheet": node{"view": "rooms_sheet", "args": node{"mode": "move"}}},
			{"id": "group", "title": "Group rooms…", "subtitle": "Choose the rooms that play together",
				"sheet": node{"view": "rooms_sheet", "args": node{"mode": "group"}}},
		}})
	}
	kids = append(kids, text("Other speakers", "style", "label"))
	for i := range h.Connect {
		d := &h.Connect[i]
		what := "Spotify Connect · idle"
		if d.Playing {
			what = "Spotify Connect · playing " + trackText(d.Track)
		} else if d.Active {
			what = "Spotify Connect · active"
		}
		id := slug(d.Name)
		row := stack("h", 8,
			stack("v", 2, text(d.Name+" ("+deviceKind(d)+")", "weight", "medium"), text(what, "style", "caption", "tone", "muted")))
		row["children"].([]node)[0]["grow"] = 1
		if d.Playing {
			row["children"] = append(row["children"].([]node),
				round("dev-pause-"+id, "Pause "+d.Name, "pause", "transport", node{"action": "pause", "device": d.Name}),
				round("dev-next-"+id, "Next on "+d.Name, "next", "transport", node{"action": "next", "device": d.Name}))
		}
		row["align"] = "center"
		kids = append(kids, row)
		if d.Type != "Smartphone" {
			kids = append(kids, node{"type": "slider", "id": "dev-vol-" + id, "label": d.Name + " volume",
				"value": clampInt(d.Volume, 0, 100), "min": 0, "max": 100, "step": 1, "tone": "muted",
				"plugin": node{"tool": "volume", "args": node{"device": d.Name, "level": "{{input.value}}"}}})
		}
	}
	if len(h.Connect) == 0 {
		kids = append(kids, text("None in reach.", "tone", "muted"))
	}
	return "", stack("v", 8, kids...)
}

func viewRoomsSheet(ctx context.Context, v *viewCall) (string, node) {
	var a struct {
		Mode string `json:"mode"`
	}
	_ = json.Unmarshal(v.args, &a)
	h := v.state.Household
	if h == nil {
		return "Rooms", text("The rooms have not been read yet.", "tone", "muted")
	}
	g, d := v.state.focus()
	if g == nil && d == nil {
		return "Rooms", text("Nothing is playing. Start music first, then choose where it plays.", "tone", "muted")
	}
	var kids []node
	if a.Mode == "group" {
		if g == nil {
			return "Group rooms", text("The music is on "+d.Name+". Move it to a room first.", "tone", "muted")
		}
		kids = append(kids, text("Playing "+focusText(g, d)+". Tick the rooms that should play it.", "tone", "muted"))
		for _, name := range h.RoomNames() {
			r, err := h.FindRoom(name)
			if err != nil {
				continue
			}
			in := g.has(r.UUID)
			label := "Add " + name
			if in {
				label = "Take out " + name
			}
			row := stack("h", 10,
				button("room-"+slug(name), label, "rooms_set", node{"toggle": name, "from": g.Coordinator}, "style", "square", "on", in),
				text(name, "grow", 1))
			row["align"] = "center"
			kids = append(kids, row)
		}
		return "Group rooms", stack("v", 10, kids...)
	}

	from := ""
	if g != nil {
		from = strings.Join(g.RoomNames(), ", ")
	} else {
		from = d.Name
	}
	kids = append(kids, text(focusText(g, d)+" is on "+from+". Move it to:", "tone", "muted"))
	for _, name := range h.RoomNames() {
		r, err := h.FindRoom(name)
		if err != nil {
			continue
		}
		if g != nil && len(g.Rooms) == 1 && g.has(r.UUID) {
			continue
		}
		kids = append(kids, button("to-"+slug(name), name, "rooms_move", node{"to": name}, "icon", "move"))
	}
	if g != nil {
		for i := range h.Connect {
			c := &h.Connect[i]
			kids = append(kids, button("to-dev-"+slug(c.Name), c.Name+" ("+deviceKind(c)+")", "rooms_move", node{"to": c.Name}, "icon", "move"))
		}
		kids = append(kids, text(connectNote, "style", "caption", "tone", "muted"))
	}
	return "Move music", stack("v", 8, kids...)
}

// focusText names what the focused group or device is on, in a sentence.
func focusText(g *Group, d *ConnectDevice) string {
	if g != nil {
		if g.Source != "" {
			return g.SourceName
		}
		return trackText(g.Track)
	}
	return trackText(d.Track)
}

// ---- next

func viewNext(ctx context.Context, v *viewCall) (string, node) {
	st := v.state
	g, _ := st.focus()
	q := st.Queue
	if g == nil || q == nil || q.Position < 1 || q.Position >= len(q.Tracks) {
		if g != nil && g.Source == "" && len(st.ConnectQueue) > 0 {
			return "", v.spotifyQueue(st)
		}
		return "", node{"type": "list", "id": "queue", "empty": "Nothing queued.", "items": []node{}}
	}
	var src *playSource
	if g.Track != nil {
		src = sourceFor(ctx, g.Coordinator, g.Track.ID)
	}
	const show = 8
	var items []node
	var left int64
	seen := map[string]bool{}
	for i := q.Position; i < len(q.Tracks); i++ {
		t := &q.Tracks[i]
		left += t.DurationMS
		if len(items) >= show {
			continue
		}
		// A row is named for its track, not its place: the gateway
		// remembers a removed row by id, and places shift.
		id := "q" + strconv.Itoa(i+1)
		if t.ID != "" {
			id = "q-" + t.ID
			if seen[id] {
				id += "-" + strconv.Itoa(i+1)
			}
			seen[id] = true
		}
		it := node{"id": id, "title": t.Title}
		if t.Artist != "" {
			it["subtitle"] = t.Artist
		}
		if t.DurationMS > 0 {
			it["meta"] = clockMS(t.DurationMS)
		}
		v.thumb(it, t)
		if t.ID != "" {
			it["ref"] = strconv.Itoa(i+1) + ":" + t.ID
		} else {
			it["leading"], it["trailing"] = []string{}, []string{}
		}
		if src != nil && src.Reasons[t.ID] != "" {
			reason := src.Reasons[t.ID]
			if src.Origin == "agent" {
				reason = agentName(v.cfg) + ": " + reason
			}
			it["preview"] = reason
		}
		items = append(items, it)
	}
	room := g.Coordinator
	v.detail = room
	if len(g.Rooms) > 1 {
		v.detail = room + " group"
	}
	list := node{"type": "list", "id": "queue", "empty": "Nothing queued.", "max_rows": show, "items": items,
		"actions": []node{
			{"id": "remove", "label": "Remove", "icon": "trash", "tone": "crit", "effect": "remove",
				"plugin": node{"tool": "queue", "args": node{"action": "remove", "room": room, "at": "{{item.ref}}"}}},
			{"id": "jump", "label": "Play now", "icon": "check", "tone": "accent", "effect": "keep",
				"plugin": node{"tool": "queue", "args": node{"action": "jump", "room": room, "at": "{{item.ref}}"}}},
			{"id": "upnext", "label": "Play next", "icon": "pin", "effect": "keep",
				"plugin": node{"tool": "queue", "args": node{"action": "play_next", "room": room, "at": "{{item.ref}}"}}},
		},
		"trailing": []string{"remove"}, "leading": []string{"jump", "upnext"}}
	var foot []string
	if more := len(q.Tracks) - q.Position - len(items); more > 0 {
		foot = append(foot, fmt.Sprintf("%d more", more))
	}
	if left > 0 {
		foot = append(foot, spanText(left)+" left")
	}
	if len(foot) == 0 {
		return "", list
	}
	return "", stack("v", 10, list, text(strings.Join(foot, " · "), "style", "caption", "tone", "muted"))
}

// spotifyQueue draws Spotify's own queue, for a room the Spotify app is
// driving. The rows can be read and nothing else: the queue is Spotify's
// to change, so they carry no ref and no swipe actions.
func (v *viewCall) spotifyQueue(st *PluginState) node {
	var items []node
	seen := map[string]bool{}
	var left int64
	for i := range st.ConnectQueue {
		t := &st.ConnectQueue[i]
		left += t.DurationMS
		id := "s-" + t.ID
		if t.ID == "" || seen[id] {
			id = "s" + strconv.Itoa(i+1) + "-" + t.ID
		}
		seen[id] = true
		title := t.Title
		if title == "" {
			title = "A track with no name"
		}
		it := node{"id": id, "title": title, "leading": []string{}, "trailing": []string{}}
		if t.Artist != "" {
			it["subtitle"] = t.Artist
		}
		if t.DurationMS > 0 {
			it["meta"] = clockMS(t.DurationMS)
		}
		v.thumb(it, t)
		items = append(items, it)
	}
	v.detail = "Spotify's queue"
	list := node{"type": "list", "id": "queue", "empty": "Nothing queued.", "max_rows": connectQueueMax, "items": items}
	note := "Spotify's queue"
	if st.ConnectQueueDevice != "" {
		note += " on " + st.ConnectQueueDevice
	}
	note += ". Change it in the Spotify app."
	if left > 0 {
		note = spanText(left) + " · " + note
	}
	return stack("v", 10, list, text(note, "style", "caption", "tone", "muted"))
}

func spanText(ms int64) string {
	m := (ms + 30000) / 60000
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// ---- for you

func viewForYou(ctx context.Context, v *viewCall) (string, node) {
	var cards []node
	card := func(key, what, title, madeWord string) {
		b := loadBuilt(ctx, key)
		if b == nil {
			return
		}
		caption := fmt.Sprintf("%s %s · %d tracks", madeWord, b.BuiltAt.Local().Format("Mon 3:04 PM"), len(b.Tracks))
		if b.Note != "" {
			caption = fmt.Sprintf("%s · %d tracks", b.Note, len(b.Tracks))
		} else if v.rich {
			// When it was made is in the tile's header.
			caption = countWord(len(b.Tracks), "track")
			if v.detail == "" {
				v.detail = madeWord + " " + b.BuiltAt.Local().Format("Mon 3:04 PM")
			}
		}
		var img node
		for i := range b.Tracks {
			if b.Tracks[i].ImageURL != "" {
				img = node{"type": "image", "url": b.Tracks[i].ImageURL, "alt": "Cover of " + title, "fit": "cover"}
				break
			}
		}
		cards = append(cards, stack("v", 4, img,
			text(title, "weight", "medium"),
			text(caption, "style", "caption", "tone", "muted"),
			button("play-"+what, "Play "+title, "play", node{"what": what, "replace": true}, "icon", "play")))
	}
	card(dailyKey, "daily", "Daily", "Made")
	card(freshKey, "fresh", "Fresh", "Made")

	var kids []node
	if why := ListsFailure(ctx); why != "" {
		kids = append(kids, text("Could not make today's lists: "+why, "tone", "warn"))
	}
	drafts, _ := ListDrafts(ctx)
	if v.rich && v.sheets {
		// Every draft is a card beside Daily and Fresh: its first cover,
		// its name, and buttons to play it and to open it.
		for i, d := range drafts {
			if i == 12 {
				break
			}
			ref := strconv.FormatInt(d.ID, 10)
			var img node
			for j := range d.Tracks {
				if d.Tracks[j].ImageURL != "" {
					img = node{"type": "image", "url": d.Tracks[j].ImageURL, "alt": "Cover of " + d.Name, "fit": "cover"}
					break
				}
			}
			row := stack("h", 8,
				button("play-d"+ref, "Play", "play", node{"draft": ref, "replace": true}, "icon", "play", "grow", 1),
				node{"type": "action", "action_id": "open-d" + ref, "label": "Open…", "grow": 1,
					"sheet": node{"view": "draft", "args": node{"id": d.ID}}})
			cards = append(cards, stack("v", 4, img,
				text(d.Name, "weight", "medium"),
				text("Draft · "+countWord(len(d.Tracks), "track"), "style", "caption", "tone", "muted"),
				row))
		}
		drafts = nil
	}
	if len(cards) > 0 {
		kids = append(kids, node{"type": "grid", "columns": 2, "gap": 12, "children": cards})
	}
	if len(drafts) > 0 {
		var items []node
		for i, d := range drafts {
			if i == 12 {
				break
			}
			it := node{"id": "d" + strconv.FormatInt(d.ID, 10), "ref": strconv.FormatInt(d.ID, 10), "title": d.Name,
				"subtitle": fmt.Sprintf("Draft · %d tracks · %s", len(d.Tracks), draftSaved(d))}
			if d.Why != "" {
				it["preview"] = d.Why
			}
			if v.sheets {
				it["sheet"] = node{"view": "draft", "args": node{"id": d.ID}}
			}
			items = append(items, it)
		}
		kids = append(kids, text("Drafts", "style", "label"),
			node{"type": "list", "id": "drafts", "items": items,
				"actions": []node{{"id": "play", "label": "Play", "icon": "check", "tone": "accent", "effect": "keep",
					"plugin": node{"tool": "play", "args": node{"draft": "{{item.ref}}", "replace": true}}}},
				"leading": []string{"play"}})
	}
	if len(kids) == 0 {
		return "", text("Daily and Fresh are made each morning at six. Drafts appear here when one is started.", "tone", "muted")
	}
	return "", stack("v", 12, kids...)
}

func viewDraft(ctx context.Context, v *viewCall) (string, node) {
	var a struct {
		ID flexWord `json:"id"`
	}
	_ = json.Unmarshal(v.args, &a)
	d, err := GetDraft(ctx, string(a.ID))
	if err != nil || d == nil {
		return "Draft", text("This draft is gone.", "tone", "muted")
	}
	ref := strconv.FormatInt(d.ID, 10)
	var kids []node
	if d.Why != "" {
		kids = append(kids, text(d.Why))
	}
	kids = append(kids, text(fmt.Sprintf("%d tracks · %s · %s", len(d.Tracks), spanText(d.DurationMS()), draftSaved(d)),
		"style", "caption", "tone", "muted"))
	if len(d.Tracks) > 0 {
		save := "Save to Spotify"
		if d.PlaylistID != "" {
			save = "Save changes to Spotify"
		}
		row := stack("h", 8, button("play", "Play", "play", node{"draft": ref, "replace": true}, "icon", "play", "grow", 1))
		if !d.Saved {
			row["children"] = append(row["children"].([]node), button("save", save, "draft", node{"action": "save", "draft": ref}, "grow", 1))
		}
		kids = append(kids, row)
	}
	var items []node
	for i, t := range d.Tracks {
		it := node{"id": "t" + strconv.Itoa(i+1), "title": t.Title}
		if t.ID != "" {
			it["id"], it["ref"] = "t-"+t.ID, t.ID
		}
		if t.Artist != "" {
			it["subtitle"] = t.Artist
		}
		if t.Reason != "" {
			it["preview"] = t.Reason
		}
		if t.DurationMS > 0 {
			it["meta"] = clockMS(t.DurationMS)
		}
		items = append(items, it)
	}
	kids = append(kids, node{"type": "list", "id": "tracks", "empty": "No tracks yet.", "max_rows": 50, "items": items,
		"actions": []node{{"id": "drop", "label": "Remove", "icon": "trash", "tone": "crit", "effect": "remove",
			"plugin": node{"tool": "draft", "args": node{"action": "drop", "draft": ref, "track": "{{item.ref}}"}}}},
		"trailing": []string{"drop"}})
	return d.Name, stack("v", 10, kids...)
}

// ---- recent

func dayClock(t time.Time, now time.Time) string {
	t = t.Local()
	if t.Format("2006-01-02") == now.Local().Format("2006-01-02") {
		return t.Format("3:04 PM")
	}
	return t.Format("Mon 3:04 PM")
}

// recentRow is one track of the Recently tile: its plays in the window
// taken together.
type recentRow struct {
	first HistoryRow // the newest play
	plays int
	rooms []string // where it played, the newest first
	seen  map[string]bool
}

func viewRecent(ctx context.Context, v *viewCall) (string, node) {
	plays, _ := History(ctx, HistoryFilter{Kind: "play_started", Since: 7 * 24 * time.Hour, Limit: 500})
	now := pluginNow()
	// One row per track, in the order of each track's newest play.
	var order []*recentRow
	byID := map[string]*recentRow{}
	for _, p := range plays {
		if p.Track == nil || p.Track.Title == "" {
			continue
		}
		r := byID[p.Track.TrackID]
		if r == nil {
			r = &recentRow{first: p, seen: map[string]bool{}}
			byID[p.Track.TrackID] = r
			order = append(order, r)
		}
		r.plays++
		if p.Zone != "" && !r.seen[p.Zone] {
			r.seen[p.Zone] = true
			r.rooms = append(r.rooms, p.Zone)
		}
	}
	if len(order) > 12 {
		order = order[:12]
	}
	ids := make([]string, len(order))
	for i, r := range order {
		ids[i] = r.first.Track.TrackID
	}
	verdicts, _ := dailyFeedbackVerdicts(ctx, ids)

	v.detail = "From spot's history"
	items := []node{}
	for _, r := range order {
		t := r.first.Track
		it := node{"id": "h" + strconv.FormatInt(r.first.ID, 10), "ref": t.TrackID, "title": t.Title,
			"meta": dayClock(r.first.OccurredAt, now)}
		if t.Artist != "" {
			it["subtitle"] = t.Artist
		}
		// Where it played, and how often when more than once.
		var detail []string
		if len(r.rooms) > 0 {
			detail = append(detail, strings.Join(r.rooms, ", "))
		}
		if r.plays > 1 {
			detail = append(detail, fmt.Sprintf("%d plays", r.plays))
		}
		if len(detail) > 0 {
			it["preview"] = strings.Join(detail, " · ")
		}
		if neverAgain(verdicts[t.TrackID]) {
			it["badge"] = "NEVER"
			// The mark stands out from the row, as on the design.
			it["tone"] = "warn"
		}
		items = append(items, it)
	}
	return "", node{"type": "list", "id": "history", "empty": "Nothing played yet.", "items": items,
		"actions": []node{{"id": "queue", "label": "Queue", "icon": "pin", "tone": "accent", "effect": "keep",
			"plugin": node{"tool": "queue", "args": node{"action": "add", "query": "spotify:track:{{item.ref}}"}}}},
		"leading": []string{"queue"}}
}

// neverAgain reports whether a verdict keeps a track out of every list.
func neverAgain(verdict string) bool { return verdict == "hate" || verdict == "skip-forever" }

// ---- limits

func viewLimits(ctx context.Context, v *viewCall) (string, node) {
	name := agentName(v.cfg)
	title := name + " and music"
	row := func(k, val string) node {
		return stack("h", 8, text(k, "grow", 1), text(val, "style", "mono", "tone", "accent", "align", "end"))
	}
	var kids []node
	if v.cfgErr != nil {
		kids = append(kids, text("spot's config file cannot be read, so "+lowerFirst(name)+" may not start music or change the volume until it is fixed.", "tone", "crit"),
			text(v.cfgErr.Error(), "style", "caption", "tone", "muted"))
	} else {
		l := v.cfg.Agent
		quiet := "none"
		if l.QuietStart != l.QuietEnd {
			quiet = l.QuietText()
		}
		rooms := "all"
		if len(l.Rooms) > 0 {
			rooms = strings.Join(l.Rooms, ", ")
		}
		kids = append(kids,
			row("Loudest "+lowerFirst(name)+" may set", strconv.Itoa(l.MaxVolume)),
			row("Quiet hours", quiet),
			row("Rooms "+lowerFirst(name)+" may use", rooms),
			text("Music starts only when you ask for it in a conversation. Deleting a playlist always needs your yes.", "style", "caption", "tone", "muted"))
	}
	kids = append(kids, node{"type": "divider"}, text("What "+lowerFirst(name)+" did", "style", "label"))
	actions, _ := RecentActions(ctx, 8)
	if len(actions) == 0 {
		kids = append(kids, text("Nothing yet.", "tone", "muted"))
	} else {
		now := pluginNow()
		var events []node
		for _, a := range actions {
			e := node{"time": dayClock(a.At, now), "label": a.Detail}
			switch a.Outcome {
			case "capped":
				e["label"] = "Held back: " + a.Detail
				e["tone"] = "warn"
			case "refused":
				e["label"] = "Refused: " + strings.ReplaceAll(a.Tool, "_", " ")
				e["detail"] = a.Detail
				e["tone"] = "warn"
			}
			if s, _ := e["label"].(string); len(s) > 120 {
				e["label"] = s[:117] + "..."
			}
			events = append(events, e)
		}
		kids = append(kids, node{"type": "timeline", "events": events})
	}
	return title, stack("v", 10, kids...)
}

// lowerFirst lowers a leading "The" so a name reads inside a sentence.
func lowerFirst(name string) string {
	if strings.HasPrefix(name, "The ") {
		return "the " + name[4:]
	}
	return name
}
