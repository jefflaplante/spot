package spot

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

// The views for picking music: the Your music and Find music tiles, and
// the sheets for where music plays, the longer list and an artist. Like
// every view they draw from what is saved and ask nobody for anything.

// aim is where a play would go, from the rooms as last read.
func (v *viewCall) aim(ctx context.Context) aim {
	return resolveAim(v.state.Household, v.cfg, loadAim(ctx))
}

// playsOn says where music starts and opens the sheet that changes it.
// It lays out its own plain forms: a row that says what it opens where
// sheets are opened, and a line of text where they are not (the SDK would
// leave the line out with the button).
func (v *viewCall) playsOn(ctx context.Context, id string) node {
	a := v.aim(ctx)
	label := "Choose where to play…"
	if a.ok() {
		label = "Plays on " + a.text()
	}
	args := node{"from": id}
	switch {
	case v.Sheets() && v.Rich():
		return scene.With(scene.SheetButton(id, label, "target_sheet", args), "icon", "speaker", "grow", 1)
	case v.Sheets():
		return scene.List(id, scene.With(scene.Item("where", label), "subtitle", "Choose the room or device",
			"sheet", scene.Sheet("target_sheet", args)))
	}
	return text(label, "style", "caption", "tone", "muted")
}

// pickActions are what a row of a playlist, an album, an artist or a
// track offers: play it now, play it next, add it to the queue, or play
// it somewhere else.
func (v *viewCall) pickActions() (actions []node, leading, menu []string) {
	actions = []node{
		scene.RowAction("play", "Play", "check", "accent", "keep", "play", node{"uri": "{{item.ref}}", "replace": true}),
		scene.RowAction("next", "Play next", "pin", "", "keep", "queue", node{"action": "add", "uri": "{{item.ref}}", "next": true}),
		scene.RowAction("queue", "Add to queue", "clock", "", "keep", "queue", node{"action": "add", "uri": "{{item.ref}}"}),
	}
	menu = []string{"next", "queue"}
	var opts []node
	if h := v.state.Household; h != nil {
		for _, name := range h.RoomNames() {
			if len(opts) < 8 {
				opts = append(opts, node{"label": name, "args": node{"room": name}})
			}
		}
		for i := range h.Connect {
			if len(opts) < 8 {
				opts = append(opts, node{"label": h.Connect[i].Name, "args": node{"device": h.Connect[i].Name}})
			}
		}
	}
	if len(opts) > 0 {
		actions = append(actions, scene.With(scene.RowAction("on", "Play on…", "reply", "", "keep", "play",
			node{"uri": "{{item.ref}}", "replace": true}), "options", opts))
		menu = append(menu, "on")
	}
	return actions, []string{"play", "next"}, menu
}

// askWhere is the sheet a pick opens when nothing says where music
// plays: the rooms, each of which plays the pick there.
func askWhere(uri, name string) node {
	return scene.Sheet("target_sheet", node{"play": uri, "name": name})
}

// pickList is a list of picks: a tap plays one, an artist opens its
// sheet. With asks, a row opens the sheet that asks where to play it. A
// gateway that opens no sheets gets rows a tap plays, artists too, so the
// rows are laid out here for it rather than left without a tap.
func (v *viewCall) pickList(ctx context.Context, id string, picks []Pick, rows int, empty string) node {
	asks := v.Sheets() && !v.aim(ctx).ok()
	items := []node{}
	for _, p := range picks {
		_, pid := uriKind(p.URI)
		it := node{"id": p.Kind[:1] + "-" + pid, "ref": p.URI, "title": p.Name, "subtitle": p.caption(), "tap": "play"}
		if p.Image != "" {
			// A gateway that does not draw thumbnails is sent the row
			// without it.
			alt := "Cover of " + p.Name
			if p.Kind == "artist" {
				alt = "Picture of " + p.Name
			}
			it["image"] = node{"url": p.Image, "alt": alt}
		}
		switch {
		case p.Kind == "artist" && v.Sheets():
			delete(it, "tap")
			it["sheet"] = scene.Sheet("artist", node{"id": pid, "name": p.Name})
		case asks:
			delete(it, "tap")
			it["sheet"] = askWhere(p.URI, p.Name)
		}
		items = append(items, it)
	}
	actions, leading, menu := v.pickActions()
	out := scene.With(scene.List(id, items...), "max_rows", rows, "actions", actions, "leading", leading, "menu", menu)
	if empty != "" {
		out["empty"] = empty
	}
	return out
}

// ---- your music

func viewMusic(ctx context.Context, v *viewCall) (string, node) {
	sh := loadShelf(ctx)
	if a := v.aim(ctx); a.ok() {
		v.Detail = clipText("On "+a.text(), 40)
	}
	if len(sh.Six) == 0 {
		msg := "Your playlists and albums appear here once spot has read your library."
		if sh.Error != "" {
			msg = "Your library could not be read: " + sh.Error
		}
		return "", stack("v", 10, text(msg, "tone", "muted"), v.playsOn(ctx, "aim-music"))
	}
	if v.compact() {
		return "", v.musicCompact(ctx, sh.Six)
	}
	shown := sh.Six
	if len(shown) > shelfShown {
		shown = shown[:shelfShown]
	}
	// The six covers are buttons with pictures, which only a gateway with
	// the rich additions draws: any other is given them as rows, laid out
	// here.
	var body node
	if v.Rich() {
		// Six covers: a tap plays one where the tile says, or asks where
		// when nothing says.
		asks := v.Sheets() && !v.aim(ctx).ok()
		var cards []node
		for _, p := range shown {
			_, pid := uriKind(p.URI)
			card := node{"type": "action", "action_id": "pick-" + p.Kind[:1] + "-" + pid, "label": p.Name}
			if asks {
				card["sheet"] = askWhere(p.URI, p.Name)
			} else {
				card["plugin"] = scene.Call("play", node{"uri": p.URI, "replace": true})
			}
			if p.Image != "" {
				card["image"] = node{"url": p.Image, "alt": "Cover of " + p.Name}
			}
			caption := "Playlist"
			if p.Kind == "album" {
				caption = "Album"
				if p.By != "" {
					caption = p.By
				}
			}
			cards = append(cards, stack("v", 2, card, text(caption, "style", "caption", "tone", "muted")))
		}
		body = scene.With(scene.Grid(3, cards...), "gap", 10)
	} else {
		body = v.pickList(ctx, "shelf", shown, shelfShown, "")
	}
	var more node
	switch {
	case v.Sheets() && v.Rich():
		more = scene.SheetButton("more", "More…", "library", node{"from": "music"})
	case v.Sheets():
		more = scene.List("more", scene.With(scene.Item("library", "More…"), "subtitle", "Every playlist and saved album",
			"sheet", scene.Sheet("library", node{"from": "music"})))
	}
	foot := stack("h", 10, more, v.playsOn(ctx, "aim-music"))
	if !v.Rich() {
		foot = stack("v", 6, more, v.playsOn(ctx, "aim-music"))
	}
	return "", stack("v", 12, body, foot)
}

// viewLibrary is the longer list behind More…: the playlists, then the
// saved albums.
func viewLibrary(ctx context.Context, v *viewCall) (string, node) {
	sh := loadShelf(ctx)
	note := "A tap plays it"
	if a := v.aim(ctx); a.ok() {
		note += " on " + a.text()
	}
	note += ". Hold a row to play it next, add it to the queue or play it somewhere else."
	return "Your music", stack("v", 10,
		text(note, "style", "caption", "tone", "muted"),
		v.pickList(ctx, "library", sh.More, 50, "No playlists or saved albums were found."))
}

// ---- find

func viewFind(ctx context.Context, v *viewCall) (string, node) {
	st := loadFind(ctx)
	// The field: a list with no rows, which is where a tile takes a line
	// of typed text.
	field := scene.With(scene.List("search"), "compose", scene.Compose("Artist, album, playlist or track", "find", node{"q": "{{input.text}}"}))
	kids := []node{field}

	if v.compact() {
		if r := v.recentSearches(st); r != nil {
			kids = append(kids, r)
		}
	} else {
		kids = v.recentButtons(st, kids)
	}
	return v.findResults(ctx, st, kids)
}

// recentButtons is the earlier form of the recent searches: a button each.
func (v *viewCall) recentButtons(st *findState, kids []node) []node {
	// The last few searches, one tap each.
	var again []node
	for i, s := range st.Searches {
		if i == 3 || strings.EqualFold(s, st.Query) {
			continue
		}
		again = append(again, button("again-"+scene.Slug(s), clipText(s, 18), "find", node{"q": s}))
	}
	if st.Query != "" {
		again = append(again, button("clear", "Clear", "find", node{"clear": true}, "tone", "muted"))
	}
	if len(again) > 0 {
		kids = append(kids, stack("h", 8, again...))
	}
	return kids
}

// findResults draws what the search found under kids: what was played
// lately when nothing was looked for. In the compact layout the artists
// are a line of links and the rows have small thumbnails.
func (v *viewCall) findResults(ctx context.Context, st *findState, kids []node) (string, node) {
	small := func(list node) node {
		if v.compact() {
			list["image_size"] = "s"
		}
		return list
	}
	if st.Query == "" {
		sh := loadShelf(ctx)
		recent := sh.Recent
		if len(recent) > 5 {
			recent = recent[:5]
		}
		if len(recent) == 0 {
			kids = append(kids, text("Search Spotify, then tap a result to play it.", "tone", "muted"))
			return "", stack("v", 10, kids...)
		}
		kids = append(kids, text("Played lately", "style", "label"), small(v.pickList(ctx, "lately", recent, 5, "")))
		return "", stack("v", 10, kids...)
	}

	v.Detail = clipText("“"+st.Query+"”", 40)
	found := false
	group := func(label, id string, picks []Pick) {
		if len(picks) == 0 {
			return
		}
		found = true
		if id == "found-artists" && v.compact() {
			kids = append(kids, text(label, "style", "label"), artistLinks(picks))
			return
		}
		kids = append(kids, text(label, "style", "label"), small(v.pickList(ctx, id, picks, len(picks), "")))
	}
	group("Artists", "found-artists", st.Artists)
	group("Albums", "found-albums", st.Albums)
	group("Playlists", "found-playlists", st.Playlists)
	if len(st.Tracks) > 0 {
		found = true
		items := []node{}
		for i := range st.Tracks {
			t := &st.Tracks[i]
			it := node{"id": "t-" + t.ID, "ref": "spotify:track:" + t.ID, "title": t.Title, "tap": "play"}
			if v.Sheets() && !v.aim(ctx).ok() {
				delete(it, "tap")
				it["sheet"] = askWhere("spotify:track:"+t.ID, t.Title)
			}
			if t.Artist != "" {
				it["subtitle"] = t.Artist
			}
			if t.DurationMS > 0 {
				it["meta"] = clockMS(t.DurationMS)
			}
			thumb(it, t)
			items = append(items, it)
		}
		actions, leading, menu := v.pickActions()
		kids = append(kids, text("Tracks", "style", "label"),
			small(scene.With(scene.List("found-tracks", items...), "max_rows", len(items),
				"actions", actions, "leading", leading, "menu", menu)))
	}
	if !found {
		kids = append(kids, text("Nothing found for “"+st.Query+"”.", "tone", "muted"))
	}
	return "", stack("v", 10, kids...)
}

// viewArtist is the sheet of one found artist: ways to start their music
// with one tap.
func viewArtist(ctx context.Context, v *viewCall) (string, node) {
	var a struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	_ = json.Unmarshal(v.args, &a)
	if a.ID == "" {
		return "Artist", text("This artist is gone from the search.", "tone", "muted")
	}
	name := a.Name
	if name == "" {
		name = "This artist"
	}
	uri := "spotify:artist:" + a.ID
	var head node
	if p := loadFind(ctx).artist(a.ID); p != nil && p.Image != "" {
		head = scene.With(scene.Image(p.Image, "Picture of "+name), "fit", "cover", "width", 112, "height", 112)
	}
	play := func(id, label, what string) node {
		return button(id, label, "play", node{"what": what, "seed": uri, "replace": true}, "icon", "play")
	}
	where := "Each starts playing"
	at := v.aim(ctx)
	if !at.ok() {
		return name, stack("v", 10, head,
			text("Nothing says where music plays yet. Choose a room with “Choose where to play…” on the Your music tile, then come back.", "tone", "muted"))
	}
	where += " on " + at.text()
	if v.compact() {
		return name, artistCompact(name, uri, head, where)
	}
	return name, stack("v", 10,
		head,
		text(where+" and replaces the queue.", "style", "caption", "tone", "muted"),
		play("top", "Top tracks", "artist"),
		play("deeper", "Deeper cuts", "deeper"),
		play("hole", "Rabbit hole from here", "rabbithole"),
		play("mix", "A mix around "+clipText(name, 24), "mix"),
		scene.Divider(),
		button("next", "Play top tracks next", "queue", node{"action": "add", "uri": uri, "next": true}, "icon", "plus"),
		button("queue", "Add top tracks to the queue", "queue", node{"action": "add", "uri": uri}, "icon", "plus"))
}

// ---- where music plays

func viewTargetSheet(ctx context.Context, v *viewCall) (string, node) {
	title := "Where music plays"
	h := v.state.Household
	if h == nil || len(h.Groups) == 0 {
		return title, text("The rooms have not been read yet.", "tone", "muted")
	}
	var a struct {
		Play string `json:"play"`
		Name string `json:"name"`
	}
	_ = json.Unmarshal(v.args, &a)
	at := v.aim(ctx)
	intro := "Nothing is chosen yet. Pick the room music should start in."
	if at.ok() {
		intro = "Music you start plays on " + at.text() + ". Pick another room to change that."
	}
	// Opened from a cover or a row: a room plays it, and is where music
	// plays from then on.
	pick := func(id, label string, where node, on bool) node {
		if a.Play == "" {
			return button(id, label, "target", where, "on", on)
		}
		where["uri"], where["replace"] = a.Play, true
		return button(id, label, "play", where, "on", on)
	}
	if a.Play != "" {
		title = "Where to play it"
		what := a.Name
		if what == "" {
			what = "it"
		}
		intro = "Pick the room to play " + what + " in. Music you start later plays there too."
	}
	kids := []node{text(intro, "tone", "muted")}
	for gi := range h.Groups {
		g := &h.Groups[gi]
		for ri := range g.Rooms {
			r := &g.Rooms[ri]
			on := hasString(at.Rooms, r.Name)
			label := "Play here"
			if on {
				label = "Plays here"
			}
			what := groupLine(g)
			if len(g.Rooms) > 1 {
				what = "With " + strings.Join(othersOf(g, r), ", ") + " · " + what
			}
			row := stack("h", 10,
				pick("pick-"+scene.Slug(r.Name), label, node{"room": r.Name}, on),
				stack("v", 2, text(r.Name, "weight", "medium"), text(what, "style", "caption", "tone", "muted")))
			row["children"].([]node)[1]["grow"] = 1
			row["align"] = "center"
			kids = append(kids, row)
		}
	}
	if len(h.Connect) > 0 {
		kids = append(kids, text("Other speakers", "style", "label"))
		for i := range h.Connect {
			d := &h.Connect[i]
			on := at.Device != "" && strings.EqualFold(at.Device, d.Name)
			label := "Play here"
			if on {
				label = "Plays here"
			}
			row := stack("h", 10,
				pick("pick-dev-"+scene.Slug(d.Name), label, node{"device": d.Name}, on),
				stack("v", 2, text(d.Name, "weight", "medium"), text(deviceKind(d)+" · Spotify Connect", "style", "caption", "tone", "muted")))
			row["children"].([]node)[1]["grow"] = 1
			row["align"] = "center"
			kids = append(kids, row)
		}
		kids = append(kids, text(connectNote, "style", "caption", "tone", "muted"))
	}

	kids = append(kids, scene.Divider())
	def := strings.TrimSpace(v.cfg.DefaultRoom)
	if def == "" {
		kids = append(kids, text("No default room is set.", "weight", "medium"))
	} else {
		kids = append(kids, text("Default room: "+def, "weight", "medium"))
	}
	kids = append(kids, text("The default is where music starts when nothing is playing and no room was used before.", "style", "caption", "tone", "muted"))
	if a.Play == "" && at.Room != "" && !strings.EqualFold(def, at.Room) && v.cfgErr == nil {
		kids = append(kids, button("default", "Make "+at.Room+" the default", "target", node{"room": at.Room, "default": true}))
	}
	return title, stack("v", 10, kids...)
}

// othersOf names the rooms grouped with r.
func othersOf(g *Group, r *Room) []string {
	var out []string
	for _, o := range g.Rooms {
		if o.UUID != r.UUID {
			out = append(out, o.Name)
		}
	}
	return out
}

// clipText cuts s to at most n characters, with an ellipsis when cut.
func clipText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
