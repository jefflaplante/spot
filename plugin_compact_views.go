package spot

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jefflaplante/aegis-plugin-sdk/scene"
)

// The compact Music tiles, for a gateway that takes Conduit's compact
// additions (surface.compact.v1): the Rooms tile as one line per room with
// a status icon, links where buttons were, and shelves of small covers.
// Any other gateway is drawn the earlier layout (plugin_views.go,
// plugin_pick_views.go), which it knows.

// capCompact is what a gateway lists when it takes the compact additions.
const capCompact = "surface.compact.v1"

// shelfShown is how many covers the Your music tile shows to a gateway
// without the compact additions: its earlier three-by-two grid.
const shelfShown = 6

// coverColumns is the grid of small covers: six across.
const coverColumns = 6

// compact reports whether the view is drawn in the compact layout. It
// needs the rich additions and sheets too: its links open sheets.
func (v *viewCall) compact() bool { return v.Has(capCompact) && v.Rich() && v.Sheets() }

// link is a button drawn as inline text that calls a tool.
func link(id, label, tool string, args node, kv ...any) node {
	return scene.With(button(id, label, tool, args, "style", "link"), kv...)
}

// sheetLink is a link that opens one of spot's sheets.
func sheetLink(id, label, view string, args node, kv ...any) node {
	return scene.With(scene.SheetButton(id, label, view, args), append([]any{"style", "link"}, kv...)...)
}

// line is text drawn on one line, cut with an ellipsis.
func line(value string, kv ...any) node {
	return text(value, append([]any{"lines", 1}, kv...)...)
}

// links is a row of links that wraps onto another line when full.
func links(gap int, children ...node) node {
	return scene.With(stack("h", gap, children...), "wrap", true, "align", "center")
}

// smallCover is a picture button with no label under it: the label is its
// hover help. Without a picture it is a small round play button, a generic
// cover that keeps to its cell: a plain button with the label would be as
// wide as its words and push the grid apart.
func smallCover(id, label, imageURL, alt string, kv ...any) node {
	n := node{"type": "action", "action_id": id, "label": label, "size": "s"}
	if imageURL != "" {
		n["image"] = node{"url": imageURL, "alt": alt}
	} else {
		n["icon"], n["style"] = "play", "round"
	}
	return scene.With(n, kv...)
}

// coverGrid lays cards out six across.
func coverGrid(cards []node) node {
	return scene.With(scene.Grid(coverColumns, cards...), "min_cell", 40, "gap", 8)
}

// ---- rooms

// roomStatus says what a room is doing, for its hover help: "idle",
// "paused", "playing Disappear · Lane 8", "on TV".
func roomStatus(g *Group, r *Room) string {
	var s string
	switch {
	case g.Source != "":
		s = "on " + g.SourceName
	case g.State == "playing":
		s = "playing " + groupLine(g)
	case g.State == "paused":
		s = "paused"
	default:
		s = "idle"
	}
	if r.Muted {
		s += ", muted"
	}
	return s
}

// roomIcon is a room's status icon: a click makes it where music starts.
// Its look says the status: filled, playing here and music starts here;
// a ring, music starts here; a dim fill, playing elsewhere; an outline,
// idle or paused.
func roomIcon(g *Group, r *Room, aimHere bool) node {
	playing := g.State == "playing"
	help := r.Name + ": " + roomStatus(g, r) + "."
	if aimHere {
		help += " Music you start plays here."
	} else {
		help += " Click to start music here."
	}
	icon := "speaker"
	if r.Muted {
		icon = "speaker-mute"
	}
	tone := "muted"
	if playing || aimHere {
		tone = "accent"
	}
	n := round("here-"+scene.Slug(r.Name), help, icon, "target", node{"room": r.Name}, "size", "s", "tone", tone)
	if aimHere {
		n["on"] = true
	}
	switch {
	case playing && aimHere:
		n["fill"] = "solid"
	case playing:
		n["fill"] = "dim"
	}
	return n
}

func viewRoomsCompact(ctx context.Context, v *viewCall) (string, node) {
	h := v.state.Household
	at := v.aim(ctx)
	var kids []node
	for gi := range h.Groups {
		g := &h.Groups[gi]
		for ri := range g.Rooms {
			r := &g.Rooms[ri]
			name := line(r.Name, "weight", "medium")
			head := name
			if len(g.Rooms) > 1 {
				head = stack("h", 4, name, line("+"+strings.Join(othersOf(g, r), " +"), "tone", "accent", "grow", 1))
				head["align"] = "center"
			}
			what := groupLine(g)
			if r.Muted {
				what += " · muted"
			}
			label := r.Name + " volume"
			if r.Muted {
				label += ", muted"
			}
			tone := "muted"
			if g.State == "playing" {
				tone = "accent"
			}
			about := scene.With(stack("v", 1, head, line(what, "style", "caption", "tone", "muted")), "grow", 1)
			row := stack("h", 10,
				roomIcon(g, r, hasString(at.Rooms, r.Name)),
				about,
				scene.With(volumeSlider("vol-"+scene.Slug(r.Name), label, r.Volume, tone, node{"room": r.Name}), "width", 110))
			row["align"] = "center"
			kids = append(kids, row)
		}
	}
	if at.ok() {
		v.Detail = clipText("Starts on "+at.text(), 40)
	} else {
		v.Detail = "Nothing chosen"
	}
	foot := []node{
		sheetLink("move", "Move music…", "rooms_sheet", node{"mode": "move"}),
		sheetLink("group", "Group…", "rooms_sheet", node{"mode": "group"}),
	}
	if n := len(h.Connect); n > 0 {
		foot = append(foot, sheetLink("others", countWord(n, "other speaker")+" ›", "rooms_sheet", node{"mode": "others"}, "tone", "muted"))
	}
	kids = append(kids, links(14, foot...))
	return "", stack("v", 6, kids...)
}

// otherSpeakers are the Spotify Connect devices in reach, each with what
// it plays, pause and next while it plays, and its volume.
func otherSpeakers(h *Household) []node {
	var kids []node
	for i := range h.Connect {
		d := &h.Connect[i]
		what := "Spotify Connect · idle"
		if d.Playing {
			what = "Spotify Connect · playing " + trackText(d.Track)
		} else if d.Active {
			what = "Spotify Connect · active"
		}
		id := scene.Slug(d.Name)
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
			kids = append(kids, volumeSlider("dev-vol-"+id, d.Name+" volume", d.Volume, "muted", node{"device": d.Name}))
		}
	}
	if len(h.Connect) == 0 {
		kids = append(kids, text("None in reach.", "tone", "muted"))
	}
	return kids
}

// viewOtherSpeakers is the rooms sheet in its "others" mode: the speakers
// that are not rooms.
func viewOtherSpeakers(h *Household) (string, node) {
	kids := otherSpeakers(h)
	kids = append(kids, text(connectNote, "style", "caption", "tone", "muted"))
	return "Other speakers", stack("v", 8, kids...)
}

// ---- your music

// pickKind says what a pick is, for its hover help: "Playlist", "Album ·
// Lane 8".
func pickKind(p Pick) string {
	if p.Kind == "album" {
		if p.By != "" {
			return "Album · " + p.By
		}
		return "Album"
	}
	return "Playlist"
}

func (v *viewCall) musicCompact(ctx context.Context, covers []Pick) node {
	asks := !v.aim(ctx).ok()
	var cards []node
	for _, p := range covers {
		_, pid := uriKind(p.URI)
		card := smallCover("pick-"+p.Kind[:1]+"-"+pid, p.Name+" · "+pickKind(p), p.Image, "Cover of "+p.Name)
		if asks {
			card["sheet"] = askWhere(p.URI, p.Name)
		} else {
			card["plugin"] = scene.Call("play", node{"uri": p.URI, "replace": true})
		}
		cards = append(cards, stack("v", 3, card, line(p.Name, "style", "caption")))
	}
	foot := links(14,
		sheetLink("more", "More…", "library", node{"from": "music"}),
		v.playsOnLink(ctx, "aim-music"))
	return stack("v", 10, coverGrid(cards), foot)
}

// playsOnLink says where music starts, as a link to the sheet that
// changes it.
func (v *viewCall) playsOnLink(ctx context.Context, id string) node {
	label := "Choose where to play ›"
	if a := v.aim(ctx); a.ok() {
		label = "Plays on " + clipText(a.text(), 30) + " ›"
	}
	return sheetLink(id, label, "target_sheet", node{"from": id}, "tone", "muted")
}

// ---- for you

// forYouCompact draws Daily, Fresh and the drafts as small covers: a
// click plays one, a draft's name opens it.
func (v *viewCall) forYouCompact(ctx context.Context) []node {
	var cards []node
	built := func(key, what, title, madeWord string) {
		b := loadBuilt(ctx, key)
		if b == nil {
			return
		}
		if v.Detail == "" && b.Note == "" {
			v.Detail = madeWord + " " + b.BuiltAt.Local().Format("Mon 3:04 PM")
		}
		help := title + " · " + countWord(len(b.Tracks), "track")
		if b.Note != "" {
			help = title + " · " + b.Note
		}
		img := ""
		for i := range b.Tracks {
			if b.Tracks[i].ImageURL != "" {
				img = b.Tracks[i].ImageURL
				break
			}
		}
		play := smallCover("play-"+what, help, img, "Cover of "+title,
			"plugin", scene.Call("play", node{"what": what, "replace": true}))
		cards = append(cards, stack("v", 3, play, line(title, "style", "caption")))
	}
	built(dailyKey, "daily", "Daily", "Made")
	built(freshKey, "fresh", "Fresh", "Made")

	drafts, _ := ListDrafts(ctx)
	for i, d := range drafts {
		if i == 12 {
			break
		}
		ref := strconv.FormatInt(d.ID, 10)
		img := ""
		for j := range d.Tracks {
			if d.Tracks[j].ImageURL != "" {
				img = d.Tracks[j].ImageURL
				break
			}
		}
		help := d.Name + " · Draft · " + countWord(len(d.Tracks), "track")
		play := smallCover("play-d"+ref, help, img, "Cover of "+d.Name,
			"plugin", scene.Call("play", node{"draft": ref, "replace": true}))
		if img != "" {
			play["badge"] = "DRAFT"
		}
		cards = append(cards, stack("v", 3, play,
			sheetLink("open-d"+ref, clipText(d.Name, 24), "draft", node{"id": d.ID})))
	}
	var kids []node
	if why := ListsFailure(ctx); why != "" {
		kids = append(kids, stack("v", 4,
			text("Could not make today's lists: "+why, "tone", "warn"),
			link("dismiss-lists-note", "Dismiss", "dismiss", node{"what": "lists_note"}, "tone", "muted")))
	}
	if len(cards) > 0 {
		kids = append(kids, coverGrid(cards))
	}
	return kids
}

// ---- find

// recentSearches is one line of the last few searches as links, and a
// link that clears the search at its right.
func (v *viewCall) recentSearches(st *findState) node {
	var again []node
	for i, s := range st.Searches {
		if i == 3 || strings.EqualFold(s, st.Query) {
			continue
		}
		if len(again) > 0 {
			again = append(again, text("·", "style", "caption", "tone", "muted"))
		}
		again = append(again, link("again-"+scene.Slug(s), clipText(s, 24), "find", node{"q": s}))
	}
	var row []node
	if len(again) > 0 {
		row = append(row, scene.With(links(6, append([]node{text("Recent:", "style", "caption", "tone", "muted")}, again...)...), "grow", 1))
	}
	if st.Query != "" {
		if len(row) == 0 {
			row = append(row, scene.With(line("Found for “"+clipText(st.Query, 30)+"”", "style", "caption", "tone", "muted"), "grow", 1))
		}
		row = append(row, link("clear", "clear", "find", node{"clear": true}, "tone", "muted"))
	}
	if len(row) == 0 {
		return nil
	}
	out := stack("h", 8, row...)
	out["align"] = "center"
	return out
}

// artistLinks are the found artists as one wrapping line of names, each
// opening the artist's sheet.
func artistLinks(artists []Pick) node {
	var kids []node
	for _, p := range artists {
		_, pid := uriKind(p.URI)
		kids = append(kids, sheetLink("a-"+pid, p.Name, "artist", node{"id": pid, "name": p.Name}))
	}
	return links(14, kids...)
}

// artistCompact is the artist sheet's ways to play as links.
func artistCompact(name, uri string, head node, where string) node {
	play := func(id, label, what string) node {
		return link(id, label, "play", node{"what": what, "seed": uri, "replace": true})
	}
	dot := func() node { return text("·", "tone", "muted") }
	return stack("v", 10,
		head,
		text(where+" and replaces the queue.", "style", "caption", "tone", "muted"),
		links(8,
			play("top", "Top tracks", "artist"), dot(),
			play("deeper", "Deeper cuts", "deeper"), dot(),
			play("hole", "Rabbit hole", "rabbithole"), dot(),
			play("mix", "Mix", "mix")),
		links(12,
			link("next", "Play top tracks next", "queue", node{"action": "add", "uri": uri, "next": true}, "tone", "muted"),
			link("queue", "Queue top tracks", "queue", node{"action": "add", "uri": uri}, "tone", "muted")))
}

// ---- recently

// recentSubtitle is a Recently row's line under the title: "Lane 8 ·
// Kitchen, Den · 3 plays".
func recentSubtitle(artist string, rooms []string, plays int) string {
	var parts []string
	if artist != "" {
		parts = append(parts, artist)
	}
	if len(rooms) > 0 {
		parts = append(parts, strings.Join(rooms, ", "))
	}
	if plays > 1 {
		parts = append(parts, fmt.Sprintf("%d plays", plays))
	}
	return strings.Join(parts, " · ")
}

// coverOf is a track's cover: the one it carries, else one found for the
// same track among what the rooms and queues show now.
func (st *PluginState) coverOf(id, have string) string {
	if have != "" || id == "" || st == nil {
		return have
	}
	if st.Household != nil {
		for _, g := range st.Household.Groups {
			if g.Track != nil && g.Track.ID == id && g.Track.ImageURL != "" {
				return g.Track.ImageURL
			}
		}
	}
	if st.Queue != nil {
		for _, t := range st.Queue.Tracks {
			if t.ID == id && t.ImageURL != "" {
				return t.ImageURL
			}
		}
	}
	for _, t := range st.ConnectQueue {
		if t.ID == id && t.ImageURL != "" {
			return t.ImageURL
		}
	}
	return ""
}
