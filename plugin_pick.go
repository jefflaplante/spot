package spot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/lock"
	sp "github.com/zmb3/spotify/v2"
)

// Picking music from the tiles: where a play goes when no room is named
// (the aim), the six covers of the Your music tile (the shelf) and the
// last search (Find music). All three are kept in spot's state table, so
// a view draws them without asking a speaker or Spotify for anything.

const (
	aimKey   = "plugin.aim"
	shelfKey = "plugin.shelf"
	findKey  = "plugin.find"
)

// ---- where a play goes

// aimState is the room or device last played on, moved to or picked.
type aimState struct {
	Room   string `json:"room,omitempty"`
	Device string `json:"device,omitempty"`
	// Picked is set by a pick on a tile and cleared by the next play: a
	// pick not used yet comes before the room the music is in.
	Picked bool      `json:"picked,omitempty"`
	At     time.Time `json:"at"`
}

// aim is where music starts when a call names no room.
type aim struct {
	Room   string   // a room's name, "" for a device
	Rooms  []string // the rooms of its group
	Device string
	// Why says what chose it: picked, playing, last, default or only.
	Why string
}

func (a aim) ok() bool { return a.Room != "" || a.Device != "" }

// text names the aim for a person: "Kitchen + Den", "Desk Laptop".
func (a aim) text() string {
	if a.Device != "" {
		return a.Device
	}
	return strings.Join(a.Rooms, " + ")
}

func loadAim(ctx context.Context) aimState {
	var s aimState
	_, _, _ = LoadState(ctx, aimKey, &s)
	return s
}

// rememberAim notes the room or device music was started on, moved to or
// picked.
func rememberAim(ctx context.Context, room, device string, picked bool) {
	_ = SaveState(ctx, aimKey, aimState{Room: room, Device: device, Picked: picked, At: time.Now()})
}

// pickHolds is how long a pick nobody played on comes before the room
// the music is in. After it the pick is only the room last used.
const pickHolds = 6 * time.Hour

// resolveAim chooses where a play without a room goes. In order: a pick
// not used yet; the group playing a track, then a playing Connect
// device, then a paused group that holds a track (among several, the
// room last used first); the room or device last used; the config's
// default_room; the only room. A room on the television or a station is
// never chosen for being on. Nothing is returned when none of these
// gives an answer.
func resolveAim(h *Household, cfg Config, s aimState) aim {
	if h == nil {
		return aim{}
	}
	room := func(name, why string) (aim, bool) {
		if strings.TrimSpace(name) == "" {
			return aim{}, false
		}
		r, err := h.FindRoom(name)
		if err != nil {
			return aim{}, false
		}
		a := aim{Room: r.Name, Rooms: []string{r.Name}, Why: why}
		if g := h.GroupOf(r.UUID); g != nil {
			a.Rooms = g.RoomNames()
		}
		return a, true
	}
	device := func(name, why string) (aim, bool) {
		for i := range h.Connect {
			if name != "" && strings.EqualFold(h.Connect[i].Name, name) {
				return aim{Device: h.Connect[i].Name, Why: why}, true
			}
		}
		return aim{}, false
	}
	holds := func(g *Group) bool {
		return g != nil && g.Source == "" && g.Track != nil && (g.State == "playing" || g.State == "paused")
	}
	if s.Picked && time.Since(s.At) < pickHolds {
		if a, ok := room(s.Room, "picked"); ok {
			return a
		}
		if a, ok := device(s.Device, "picked"); ok {
			return a
		}
	}
	// The room last used comes first among rooms in the same state.
	lastHolds := func(state string) (aim, bool) {
		r, err := h.FindRoom(s.Room)
		if s.Room == "" || err != nil {
			return aim{}, false
		}
		if g := h.GroupOf(r.UUID); !holds(g) || g.State != state {
			return aim{}, false
		}
		return room(s.Room, "playing")
	}
	for _, state := range []string{"playing", "paused"} {
		if a, ok := lastHolds(state); ok {
			return a
		}
		for i := range h.Groups {
			if g := &h.Groups[i]; holds(g) && g.State == state {
				if a, ok := room(g.Coordinator, "playing"); ok {
					return a
				}
			}
		}
		if state == "playing" {
			for i := range h.Connect {
				if h.Connect[i].Playing {
					return aim{Device: h.Connect[i].Name, Why: "playing"}
				}
			}
		}
	}
	if a, ok := room(s.Room, "last"); ok {
		return a
	}
	if a, ok := device(s.Device, "last"); ok {
		return a
	}
	if a, ok := room(cfg.DefaultRoom, "default"); ok {
		return a
	}
	if names := h.RoomNames(); len(names) == 1 {
		if a, ok := room(names[0], "only"); ok {
			return a
		}
	}
	return aim{}
}

// playWhere is where a play or a queue call goes: the room or device it
// names, else the aim.
func (c *pluginCall) playWhere(ctx context.Context, room, device string) (aim, error) {
	h, err := c.household(ctx)
	if err != nil {
		return aim{}, err
	}
	room, device = strings.TrimSpace(room), strings.TrimSpace(device)
	switch {
	case room != "" && device != "":
		return aim{}, errors.New("give a room or a device, not both")
	case room != "":
		r, err := h.FindRoom(room)
		if err != nil {
			return aim{}, err
		}
		a := aim{Room: r.Name, Rooms: []string{r.Name}, Why: "named"}
		if g := h.GroupOf(r.UUID); g != nil {
			a.Rooms = g.RoomNames()
		}
		return a, nil
	case device != "":
		d, err := h.FindConnect(device)
		if err != nil {
			return aim{}, err
		}
		return aim{Device: d.Name, Why: "named"}, nil
	}
	a := resolveAim(h, c.cfg, loadAim(ctx))
	if !a.ok() {
		return aim{}, fmt.Errorf("name a room: nothing is playing, no room was used before and no default room is set (rooms: %s)",
			strings.Join(h.RoomNames(), ", "))
	}
	return a, nil
}

// SetDefaultRoom writes default_room into the config file and leaves the
// rest of it as it is. A config file that cannot be read is not written
// over.
func SetDefaultRoom(name string) error {
	path := configPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return local(err)
	}
	// One writer at a time: the file is read, changed and put back, and a
	// second writer in between would have its change dropped.
	unlock, err := lock.Acquire(path+".lock", 0)
	if errors.Is(err, lock.ErrBusy) {
		return errors.New("spot is busy: another spot is still writing the config file. Try again in a moment")
	}
	if err != nil {
		return local(err)
	}
	defer unlock()
	doc := map[string]json.RawMessage{}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return local(fmt.Errorf("read %s: %w", path, err))
	default:
		if _, err := LoadConfig(); err != nil {
			return fmt.Errorf("the config file has a mistake, so it was left alone: %w", err)
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	b, _ := json.Marshal(name)
	doc["default_room"] = b
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return local(err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return local(err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return local(err)
	}
	if err := tmp.Close(); err != nil {
		return local(err)
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return local(err)
	}
	return local(os.Rename(tmp.Name(), path))
}

// toolTarget shows or sets where music starts when no room is named.
func toolTarget(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Room    string `json:"room"`
		Device  string `json:"device"`
		Default bool   `json:"default"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	h, err := c.household(ctx)
	if err != nil {
		return "", nil, err
	}
	a.Room, a.Device = strings.TrimSpace(a.Room), strings.TrimSpace(a.Device)
	if a.Room == "" && a.Device == "" && !a.Default {
		now := resolveAim(h, c.cfg, loadAim(ctx))
		if !now.ok() {
			return "No room is set: a play has to name one (rooms: " + strings.Join(h.RoomNames(), ", ") + ").", nil, nil
		}
		return "Music starts on " + now.text() + ".", node{"room": now.Room, "device": now.Device, "why": now.Why}, nil
	}
	where, err := c.playWhere(ctx, a.Room, a.Device)
	if err != nil {
		return "", nil, err
	}
	out := "Music you start plays on " + where.text() + "."
	if c.caller.Limited() {
		// The agent's pick is held to what its play would be.
		if err := c.guard.Start(ctx, where.Rooms, "choose where music plays"); err != nil {
			return "", nil, err
		}
	}
	if a.Default {
		if c.caller.Limited() {
			return "", nil, c.guard.refuse(ctx, "the default room is the owner's to set, from the Music page or in spot's config file")
		}
		if where.Room == "" {
			return "", nil, errors.New("the default is a room, not a phone or computer")
		}
		if err := SetDefaultRoom(where.Room); err != nil {
			return "", nil, err
		}
		c.cfg, _ = LoadConfig()
		out += " " + where.Room + " is now the default room."
	}
	if a.Room != "" || a.Device != "" {
		rememberAim(ctx, where.Room, where.Device, true)
		c.guard.Note(ctx, "Set where music starts: "+where.text())
	}
	return out, node{"room": where.Room, "device": where.Device, "default": c.cfg.DefaultRoom}, nil
}

// ---- the shelf

// Pick is an album, a playlist or an artist a person can start.
type Pick struct {
	URI  string `json:"uri"`
	Kind string `json:"kind"` // playlist, album or artist
	Name string `json:"name"`
	// By is an album's artist or the owner of someone else's playlist.
	By     string `json:"by,omitempty"`
	Image  string `json:"image,omitempty"`
	Tracks int    `json:"tracks,omitempty"`
	// Plays is how often spot started it in the window.
	Plays int `json:"plays,omitempty"`
}

// caption is the quiet line under a pick's name.
func (p Pick) caption() string {
	switch p.Kind {
	case "album":
		if p.By != "" {
			return "Album · " + p.By
		}
		return "Album"
	case "artist":
		return "Artist"
	}
	out := "Playlist"
	if p.By != "" {
		out += " · " + p.By
	}
	if p.Tracks > 0 {
		out += " · " + countWord(p.Tracks, "track")
	}
	return out
}

// shelfState is what the Your music tile and its sheet draw.
type shelfState struct {
	// Six are the covers of the tile, in the order they are shown: up to
	// shelfSize of them (the name is from when there were six; a state file
	// written then still reads). A client that cannot draw small covers is
	// shown the first shelfShown.
	Six []Pick `json:"six"`
	// More is the longer list: the playlists, then the saved albums.
	More []Pick `json:"more,omitempty"`
	// Recent are the albums and playlists the account played lately, on
	// any device, the newest first.
	Recent  []Pick    `json:"recent,omitempty"`
	BuiltAt time.Time `json:"built_at"`
	TriedAt time.Time `json:"tried_at"`
	Error   string    `json:"error,omitempty"`
}

const (
	shelfSize = 18
	// shelfWindow is how far back spot's own history counts.
	shelfWindow = 30 * 24 * time.Hour
	// shelfEvery is how often the timer builds the shelf again.
	shelfEvery = 30 * time.Minute
	shelfMore  = 50
)

func loadShelf(ctx context.Context) *shelfState {
	var s shelfState
	_, _, _ = LoadState(ctx, shelfKey, &s)
	return &s
}

// shelfDue reports whether the shelf should be built: when there is none
// (tried again every two minutes) and every half hour after.
func shelfDue(s *shelfState, now time.Time) bool {
	if s.BuiltAt.IsZero() {
		return s.TriedAt.IsZero() || now.Sub(s.TriedAt) >= 2*time.Minute
	}
	return now.Sub(s.BuiltAt) >= shelfEvery && now.Sub(s.TriedAt) >= 2*time.Minute
}

// rebuildShelf builds the shelf and saves it. A failure keeps the shelf
// there was and is remembered for the tile.
func rebuildShelf(ctx context.Context, now time.Time) error {
	// Each step changes the shelf that is stored then, not the one read
	// when the build began: building asks Spotify, and another process may
	// have saved a shelf meanwhile.
	var cur shelfState
	_ = UpdateState(ctx, shelfKey, &cur, func(bool) error { cur.TriedAt = now; return nil })
	old := cur
	next, err := buildShelf(ctx, &old, now)
	if err != nil {
		_ = UpdateState(ctx, shelfKey, &cur, func(bool) error { cur.Error = shortReason(err); return nil })
		return err
	}
	return UpdateState(ctx, shelfKey, &cur, func(found bool) error {
		if found && cur.BuiltAt.After(next.BuiltAt) {
			// A later build is already there.
			return nil
		}
		cur = *next
		return nil
	})
}

func playlistPick(p *sp.SimplePlaylist) Pick {
	out := Pick{URI: "spotify:playlist:" + string(p.ID), Kind: "playlist", Name: p.Name,
		Image: pickCover(p.Images), Tracks: int(p.Tracks.Total)}
	return out
}

func albumPick(a *sp.SimpleAlbum) Pick {
	out := Pick{URI: "spotify:album:" + string(a.ID), Kind: "album", Name: a.Name, Image: pickCover(a.Images)}
	if len(a.Artists) > 0 {
		out.By = a.Artists[0].Name
	}
	return out
}

// contextPlay is one album or playlist spot started, from its history.
type contextPlay struct {
	pick  Pick
	plays int
	last  int64
}

// contextPlays counts the albums and playlists spot started since a time.
// A start logged before starts carried their address is matched to a
// playlist by its name.
func contextPlays(ctx context.Context, since time.Time, byName map[string]Pick) []contextPlay {
	db, err := getDB(ctx)
	if err != nil || db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `
		SELECT payload, occurred_at FROM events
		 WHERE kind = 'play_started' AND payload IS NOT NULL AND occurred_at >= ?
		 ORDER BY occurred_at DESC`, since.Unix())
	if err != nil {
		return nil
	}
	defer rows.Close()
	var order []*contextPlay
	seen := map[string]*contextPlay{}
	for rows.Next() {
		var payload string
		var at int64
		if rows.Scan(&payload, &at) != nil {
			continue
		}
		var p struct {
			Kind, Name, URI, Image, By string
		}
		if json.Unmarshal([]byte(payload), &p) != nil || (p.Kind != "playlist" && p.Kind != "album") {
			continue
		}
		pick := Pick{URI: p.URI, Kind: p.Kind, Name: p.Name, Image: p.Image, By: p.By}
		if pick.URI == "" {
			known, ok := byName[strings.ToLower(p.Name)]
			if !ok || p.Kind != "playlist" {
				continue
			}
			pick = known
		}
		cp := seen[pick.URI]
		if cp == nil {
			cp = &contextPlay{pick: pick, last: at}
			seen[pick.URI] = cp
			order = append(order, cp)
		}
		cp.plays++
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].plays != order[j].plays {
			return order[i].plays > order[j].plays
		}
		return order[i].last > order[j].last
	})
	out := make([]contextPlay, len(order))
	for i, cp := range order {
		out[i] = *cp
		out[i].pick.Plays = cp.plays
	}
	return out
}

// buildShelf reads the library and the history and chooses the six.
//
// The six are the albums and playlists spot started most often in the
// last 30 days. When those are fewer than six they are topped up with
// what the account played lately on any device, then with the playlists
// and the saved albums in turn. A pick that was on the shelf keeps its
// place; a new one takes the place of the one that left.
func buildShelf(ctx context.Context, old *shelfState, now time.Time) (*shelfState, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]Pick{}
	byName := map[string]Pick{}
	var playlists, albums []Pick
	pls, perr := myPlaylists(ctx)
	for i := range pls {
		if pls[i].ID == "" {
			continue
		}
		p := playlistPick(&pls[i])
		playlists = append(playlists, p)
		known[p.URI] = p
		byName[strings.ToLower(p.Name)] = p
	}
	saved, aerr := c.CurrentUsersAlbums(ctx, sp.Limit(50))
	if aerr == nil {
		for i := range saved.Albums {
			a := albumPick(&saved.Albums[i].SimpleAlbum)
			a.Tracks = int(saved.Albums[i].Tracks.Total)
			albums = append(albums, a)
			known[a.URI] = a
		}
	}
	played, rerr := c.PlayerRecentlyPlayedOpt(ctx, &sp.RecentlyPlayedOptions{Limit: 50})
	// With nothing read there is no shelf to make, and one that is shown
	// is not thinned out because a part of the library did not answer.
	if failed := errors.Join(perr, aerr, rerr); failed != nil {
		if (perr != nil && aerr != nil && rerr != nil) || len(old.Six) > 0 {
			return nil, fmt.Errorf("the library could not be read: %w", failed)
		}
	}

	// What the account played lately, each album or playlist once. One
	// that is not in the library is looked up, a few at most.
	var recent []Pick
	seen := map[string]bool{}
	lookups := 0
	for i := range played {
		uri := string(played[i].PlaybackContext.URI)
		if uri == "" || seen[uri] {
			continue
		}
		seen[uri] = true
		p, ok := known[uri]
		if !ok && lookups < 8 {
			lookups++
			p, ok = lookupPick(ctx, c, uri)
			if ok {
				known[uri] = p
			}
		}
		if ok && len(recent) < 12 {
			recent = append(recent, p)
		}
	}

	var ranked []Pick
	have := map[string]bool{}
	add := func(p Pick) {
		if p.URI == "" || p.Name == "" || have[p.URI] {
			return
		}
		have[p.URI] = true
		ranked = append(ranked, p)
	}
	for _, cp := range contextPlays(ctx, now.Add(-shelfWindow), byName) {
		p := cp.pick
		if k, ok := known[p.URI]; ok {
			k.Plays = p.Plays
			p = k
		}
		add(p)
	}
	for _, p := range recent {
		add(p)
	}
	for i := 0; i < len(playlists) || i < len(albums); i++ {
		if i < len(playlists) {
			add(playlists[i])
		}
		if i < len(albums) {
			add(albums[i])
		}
	}
	if len(ranked) > shelfSize {
		ranked = ranked[:shelfSize]
	}

	next := &shelfState{Six: settleShelf(old.Six, ranked), Recent: recent, BuiltAt: now, TriedAt: now}
	for i, p := range playlists {
		if i < shelfMore {
			next.More = append(next.More, p)
		}
	}
	for i, a := range albums {
		if i < shelfMore {
			next.More = append(next.More, a)
		}
	}
	return next, nil
}

// lookupPick reads an album or playlist by its address.
func lookupPick(ctx context.Context, c *sp.Client, uri string) (Pick, bool) {
	switch {
	case strings.HasPrefix(uri, "spotify:album:"):
		a, err := c.GetAlbum(ctx, sp.ID(strings.TrimPrefix(uri, "spotify:album:")))
		if err != nil || a == nil {
			return Pick{}, false
		}
		p := albumPick(&a.SimpleAlbum)
		p.Tracks = int(a.Tracks.Total)
		return p, true
	case strings.HasPrefix(uri, "spotify:playlist:"):
		pl, err := c.GetPlaylist(ctx, sp.ID(strings.TrimPrefix(uri, "spotify:playlist:")))
		if err != nil || pl == nil {
			return Pick{}, false
		}
		p := playlistPick(&pl.SimplePlaylist)
		p.By = pl.Owner.DisplayName
		return p, true
	}
	return Pick{}, false
}

// settleShelf puts the chosen picks in the order the shelf shows them:
// one that was already there stays in its place, and the others fill
// the places left, best first.
func settleShelf(old, chosen []Pick) []Pick {
	byURI := map[string]Pick{}
	for _, p := range chosen {
		byURI[p.URI] = p
	}
	out := make([]Pick, len(chosen))
	taken := make([]bool, len(chosen))
	placed := map[string]bool{}
	for i, o := range old {
		if p, ok := byURI[o.URI]; ok && i < len(chosen) && !placed[o.URI] {
			out[i], taken[i], placed[o.URI] = p, true, true
		}
	}
	slot := 0
	for _, p := range chosen {
		if placed[p.URI] {
			continue
		}
		for taken[slot] {
			slot++
		}
		out[slot], taken[slot] = p, true
	}
	return out
}

// ---- find

// findState is the last search, for the Find music tile.
type findState struct {
	Query     string      `json:"query,omitempty"`
	At        time.Time   `json:"at"`
	Artists   []Pick      `json:"artists,omitempty"`
	Albums    []Pick      `json:"albums,omitempty"`
	Playlists []Pick      `json:"playlists,omitempty"`
	Tracks    []TrackView `json:"tracks,omitempty"`
	// Searches are the last few things looked for, the newest first.
	Searches []string `json:"searches,omitempty"`
}

const (
	findSearches = 5
	findPerKind  = 4
)

func loadFind(ctx context.Context) *findState {
	var s findState
	_, _, _ = LoadState(ctx, findKey, &s)
	return &s
}

// artist returns a found artist by id.
func (f *findState) artist(id string) *Pick {
	for i := range f.Artists {
		if f.Artists[i].URI == "spotify:artist:"+id {
			return &f.Artists[i]
		}
	}
	return nil
}

// saveFind stores a search (or, with no query, a cleared one) and puts its
// query at the head of the last few searches as they are stored now. The
// search itself asks Spotify, and another search may have been saved
// since this one began: its query must stay in the list.
func saveFind(ctx context.Context, next *findState) error {
	var cur findState
	return UpdateState(ctx, findKey, &cur, func(bool) error {
		next.Searches = nil
		if next.Query != "" {
			next.Searches = append(next.Searches, next.Query)
		}
		for _, s := range cur.Searches {
			if !strings.EqualFold(s, next.Query) && len(next.Searches) < findSearches {
				next.Searches = append(next.Searches, s)
			}
		}
		cur = *next
		return nil
	})
}

// toolFind searches Spotify and keeps the answer for the Find music tile.
func toolFind(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Q     string `json:"q"`
		Clear bool   `json:"clear"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	q := strings.Join(strings.Fields(a.Q), " ")
	if a.Clear || q == "" {
		if err := saveFind(ctx, &findState{At: c.caller.now()}); err != nil {
			return "", nil, err
		}
		return "The search is cleared.", nil, nil
	}
	if len([]rune(q)) > 120 {
		return "", nil, errors.New("that is too long to search for")
	}
	client, err := getClient(ctx)
	if err != nil {
		return "", nil, err
	}
	res, err := client.Search(ctx, q,
		sp.SearchTypeArtist|sp.SearchTypeAlbum|sp.SearchTypePlaylist|sp.SearchTypeTrack, sp.Limit(findPerKind+1))
	if err != nil {
		return "", nil, fmt.Errorf("search %q: %w", q, err)
	}
	next := &findState{Query: q, At: c.caller.now()}
	if res.Artists != nil {
		for i := range res.Artists.Artists {
			ar := &res.Artists.Artists[i]
			if ar.ID == "" || len(next.Artists) == 3 {
				continue
			}
			next.Artists = append(next.Artists, Pick{URI: "spotify:artist:" + string(ar.ID), Kind: "artist",
				Name: ar.Name, Image: pickCover(ar.Images)})
		}
	}
	if res.Albums != nil {
		for i := range res.Albums.Albums {
			if res.Albums.Albums[i].ID != "" && len(next.Albums) < findPerKind {
				next.Albums = append(next.Albums, albumPick(&res.Albums.Albums[i]))
			}
		}
	}
	if res.Playlists != nil {
		for i := range res.Playlists.Playlists {
			pl := &res.Playlists.Playlists[i]
			if pl.ID == "" || len(next.Playlists) == findPerKind {
				continue
			}
			p := playlistPick(pl)
			p.By = pl.Owner.DisplayName
			next.Playlists = append(next.Playlists, p)
		}
	}
	if res.Tracks != nil {
		for i := range res.Tracks.Tracks {
			if len(next.Tracks) == findPerKind+1 {
				break
			}
			info := makeTrackInfo(&res.Tracks.Tracks[i])
			if info.TrackID == "" {
				continue
			}
			_ = CacheTrack(ctx, info, -1)
			next.Tracks = append(next.Tracks, *viewOf(info))
		}
	}
	if err := saveFind(ctx, next); err != nil {
		return "", nil, err
	}

	var b strings.Builder
	line := func(kind string, picks []Pick) {
		for _, p := range picks {
			by := ""
			if p.By != "" {
				by = " by " + p.By
			}
			fmt.Fprintf(&b, "- %s `%s` %s%s\n", kind, p.URI, p.Name, by)
		}
	}
	line("artist", next.Artists)
	line("album", next.Albums)
	line("playlist", next.Playlists)
	for i := range next.Tracks {
		t := &next.Tracks[i]
		fmt.Fprintf(&b, "- track `spotify:track:%s` %s by %s\n", t.ID, t.Title, t.Artist)
	}
	if b.Len() == 0 {
		return "Nothing found for " + q + ".", next, nil
	}
	return b.String(), next, nil
}

// ---- what a play names

// uriKind splits a spotify: address into its kind and id.
func uriKind(uri string) (kind, id string) {
	parts := strings.Split(strings.TrimSpace(uri), ":")
	if len(parts) != 3 || parts[0] != "spotify" || parts[2] == "" {
		return "", ""
	}
	return parts[1], parts[2]
}

// listFor makes the list a play's `what` names. seed is the artist or
// track some of them start from.
func (c *pluginCall) listFor(ctx context.Context, what, seed string) (tracks []*trackInfo, label string, err error) {
	seed = strings.TrimSpace(seed)
	needSeed := func() error {
		if seed == "" {
			return fmt.Errorf("what %q needs seed: an artist's name or spotify:artist: address", what)
		}
		return nil
	}
	artist := func() (sp.ID, string, error) {
		client, err := getClient(ctx)
		if err != nil {
			return "", "", err
		}
		return resolveArtistID(ctx, client, seed)
	}
	switch what {
	case "daily", "fresh":
		key := dailyKey
		label = "Daily"
		if what == "fresh" {
			key, label = freshKey, "Fresh"
		}
		built := loadBuilt(ctx, key)
		if built == nil {
			if err := rebuildLists(ctx, c.caller.now()); err != nil {
				return nil, "", err
			}
			built = loadBuilt(ctx, key)
		}
		if built == nil {
			return nil, "", errors.New(label + " has nothing in it yet")
		}
		return infosOf(built.Tracks), label, nil
	case "mix":
		label = "Mix"
		if seed != "" {
			label = "Mix around " + seedName(ctx, seed)
		}
		tracks, err = Mix(ctx, MixOptions{Seed: seed, Length: 30})
		return tracks, label, err
	case "artist":
		if err := needSeed(); err != nil {
			return nil, "", err
		}
		id, name, err := artist()
		if err != nil {
			return nil, "", err
		}
		tracks, err = artistTopTracks(ctx, string(id), "")
		return tracks, name + ": top tracks", err
	case "deeper":
		if err := needSeed(); err != nil {
			return nil, "", err
		}
		_, name, err := artist()
		if err != nil {
			return nil, "", err
		}
		cuts, err := Deeper(ctx, seed, DeeperOptions{PerAlbum: 3})
		if err != nil {
			return nil, "", err
		}
		ids := make([]string, len(cuts))
		for i, t := range cuts {
			ids[i] = t.TrackID
		}
		byID := tracksByID(ctx, ids)
		for _, t := range cuts {
			if info := byID[t.TrackID]; info != nil {
				tracks = append(tracks, info)
			} else {
				tracks = append(tracks, &trackInfo{TrackID: t.TrackID, Title: t.Title, Artist: t.Artist, Album: t.AlbumName})
			}
		}
		if len(tracks) == 0 {
			return nil, "", fmt.Errorf("nothing past the singles was found for %s", name)
		}
		return tracks, name + ": deeper cuts", nil
	case "rabbithole":
		if err := needSeed(); err != nil {
			return nil, "", err
		}
		_, name, err := artist()
		if err != nil {
			return nil, "", err
		}
		tracks, _, err = Rabbithole(ctx, RabbitholeOptions{Seed: seed, Length: 30})
		return tracks, "Rabbit hole from " + name, err
	}
	return nil, "", fmt.Errorf("what must be daily, fresh, mix, artist, deeper or rabbithole, not %q", what)
}

// seedName is a seed as a person reads it: the artist's or the track's
// name for an address, else the words as given.
func seedName(ctx context.Context, seed string) string {
	kind, id := uriKind(seed)
	switch kind {
	case "artist":
		if client, err := getClient(ctx); err == nil {
			if _, name, err := resolveArtistID(ctx, client, seed); err == nil && name != "" {
				return name
			}
		}
	case "track":
		if t := tracksByID(ctx, []string{id})[id]; t != nil && t.Title != "" {
			return t.Title
		}
	}
	return seed
}

func toolDismiss(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		What string `json:"what"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if a.What != "lists_note" {
		return "", nil, errors.New("only lists_note can be dismissed")
	}
	if err := dismissListsFailure(ctx); err != nil {
		return "", nil, err
	}
	return "The note is put away until the lists fail for another reason.", nil, nil
}
