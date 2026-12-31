package spottest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Spotify is a fake Spotify Web API with an invented catalog, one user,
// that user's playlists and library, and a player with Connect devices.
// Point spot at it with SPOTIFY_API_URL = URL() + "/v1/".
type Spotify struct {
	mu    sync.Mutex
	clock *Clock
	srv   *httptest.Server

	artists map[string]*Artist
	albums  map[string]*Album
	tracks  map[string]*Track
	order   []string // track ids in catalog order

	Devices   []*Device
	playlists []*Playlist
	liked     []string
	followed  []string
	recent    []string
	nextID    int
	// saved are the album ids in the user's library, newest first; public
	// are playlists of other people, found by search and never listed as
	// the user's; recentFrom is the album or playlist (a spotify: URI) a
	// recently played track was played from.
	saved      []string
	public     []*Playlist
	recentFrom map[string]string

	// The player: what the active device plays.
	device  string // id of the active device, "" for none
	queue   []string
	idx     int
	playing bool
	pos     time.Duration
	since   time.Time

	// Repeat starts the player's queue again when it ends, for a demo that
	// should not fall silent.
	Repeat bool

	// Sign-in. DenyAuthorize makes the authorize page answer as when the
	// user says no. codes are the codes handed out and not yet used, with
	// the redirect address each was made for; refresh the refresh tokens
	// that work ("fake-refresh" always does).
	DenyAuthorize bool
	codes         map[string]string
	challenges    map[string]string // PKCE, by code
	refresh       map[string]bool
	authSeq       int

	// Fail makes a kind of request answer with a status instead: keys
	// are "top-tracks", "tracks-batch", "play", "queue", "saved-albums". It stands in for
	// an endpoint Spotify has taken away from an app.
	Fail map[string]int

	requests []string
}

// Artist, Album and Track are catalog entries. All of them are made up.
type Artist struct {
	ID, Name string
	Genres   []string
	Related  []string
}

type Album struct {
	ID, Name, ArtistID string
	Released           string // YYYY-MM-DD
	TrackIDs           []string
}

type Track struct {
	ID, Name, ArtistID, AlbumID string
	Length                      time.Duration
	Popularity                  int
}

// Device is a Spotify Connect device.
type Device struct {
	ID, Name, Type string
	Volume         int
	Restricted     bool
}

// Playlist is one of the user's playlists.
type Playlist struct {
	ID, Name, Description string
	Public                bool
	TrackIDs              []string
	// Owner is who made it, for a playlist that is not the user's.
	Owner string
}

// UserID is the fake account's id.
const UserID = "fake-listener"

// NewSpotify starts the fake API with the invented catalog, a phone and a
// computer as Connect devices, and a few playlists.
func NewSpotify(clock *Clock) *Spotify {
	s := &Spotify{clock: clock, artists: map[string]*Artist{}, albums: map[string]*Album{}, tracks: map[string]*Track{}}
	s.seed()
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// URL is the server's address; the API is under /v1/.
func (s *Spotify) URL() string { return s.srv.URL }

// Close stops the server.
func (s *Spotify) Close() { s.srv.Close() }

// catalog is the invented music: artist, genres, then albums with tracks.
var catalog = []struct {
	artist string
	genres []string
	albums []struct {
		name, released string
		tracks         []string
	}
}{
	{"Paper Lanterns", []string{"dream pop", "indie"}, []struct {
		name, released string
		tracks         []string
	}{
		{"Slow Harbor", "2021-03-12", []string{"Tin Roof Morning", "Slow Harbor", "Borrowed Coat", "Kite Season", "Low Tide Letters"}},
		{"Window Weather", "2024-09-06", []string{"Window Weather", "Half Past Blue", "Paper Boats", "Streetlight Choir"}},
	}},
	{"Salt Meridian", []string{"indie", "folk rock"}, []struct {
		name, released string
		tracks         []string
	}{
		{"North of Here", "2019-10-04", []string{"North of Here", "Gravel and Gold", "The Long Field", "Ferry Lights", "Small Hours"}},
		{"Quiet Engines", "2026-11-20", []string{"Quiet Engines", "Copper Wire", "Second Kitchen", "Map of the Coast"}},
	}},
	{"The Low Tide Choir", []string{"folk rock", "americana"}, []struct {
		name, released string
		tracks         []string
	}{
		{"Driftwood Hymnal", "2018-05-18", []string{"Driftwood", "Lantern Road", "Sister Winter", "Bell on the Hill"}},
		{"Saltbox", "2023-02-10", []string{"Saltbox", "Porch Light", "Nine Mile Bridge", "Old Radio", "Good Company"}},
	}},
	{"Marrow & Pine", []string{"americana", "country"}, []struct {
		name, released string
		tracks         []string
	}{
		{"Kindling", "2020-08-21", []string{"Kindling", "Saturday Skillet", "Blue Enamel", "Dust on the Dial"}},
		{"Hearth Songs", "2026-12-04", []string{"Hearth Songs", "Butter and Thyme", "Back Door Waltz", "Cast Iron Heart"}},
	}},
	{"Glasshouse Radio", []string{"synth pop", "dream pop"}, []struct {
		name, released string
		tracks         []string
	}{
		{"Night Signal", "2022-06-03", []string{"Night Signal", "Neon Orchard", "Static Bloom", "Afterglow Avenue", "Soft Machines"}},
		{"Greenhouse", "2025-04-25", []string{"Greenhouse", "Glass Rain", "Slow Dial", "Frequency"}},
	}},
	{"Northbound Static", []string{"synth pop", "electronic"}, []struct {
		name, released string
		tracks         []string
	}{
		{"Carrier Wave", "2021-11-12", []string{"Carrier Wave", "Polar Night", "Sodium Lights", "Relay"}},
		{"Whiteout", "2026-12-11", []string{"Whiteout", "Snow Chain", "Headlamp", "Thaw", "Last Exit North"}},
	}},
}

func (s *Spotify) seed() {
	tn := 0
	for ai, a := range catalog {
		artist := &Artist{ID: fmt.Sprintf("fakeartist%012d", ai+1), Name: a.artist, Genres: a.genres}
		s.artists[artist.ID] = artist
		for bi, b := range a.albums {
			album := &Album{ID: fmt.Sprintf("fakealbum%011d%02d", ai+1, bi+1), Name: b.name, ArtistID: artist.ID, Released: b.released}
			s.albums[album.ID] = album
			for ti, name := range b.tracks {
				tn++
				t := &Track{ID: fmt.Sprintf("faketrack%013d", tn), Name: name, ArtistID: artist.ID, AlbumID: album.ID,
					Length:     time.Duration(150+((tn*37)%120)) * time.Second,
					Popularity: 80 - ti*9 - bi*5 - ai}
				s.tracks[t.ID] = t
				s.order = append(s.order, t.ID)
				album.TrackIDs = append(album.TrackIDs, t.ID)
			}
		}
	}
	// Artists sharing a genre are related.
	for _, a := range s.artists {
		for _, b := range s.artists {
			if a != b && shares(a.Genres, b.Genres) {
				a.Related = append(a.Related, b.ID)
			}
		}
		sort.Strings(a.Related)
	}
	s.Devices = []*Device{
		{ID: "fakedevicephone", Name: "Pocket Phone", Type: "Smartphone", Volume: 60},
		{ID: "fakedevicelaptop", Name: "Desk Laptop", Type: "Computer", Volume: 45},
	}
	s.playlists = []*Playlist{
		{ID: "fakeplaylist00000001", Name: "Saturday cooking", Description: "For the stove", TrackIDs: pick(s.order, 3, 7, 26, 28, 29, 31, 14, 16)},
		{ID: "fakeplaylist00000002", Name: "Morning light", TrackIDs: pick(s.order, 0, 5, 9, 35, 40)},
	}
	s.nextID = 3
	s.public = []*Playlist{
		{ID: "fakepublic0000000001", Name: "Coast road radio", Description: "Windows down", Public: true, Owner: "Tide Tables",
			TrackIDs: pick(s.order, 9, 10, 12, 15, 17, 36)},
		{ID: "fakepublic0000000002", Name: "Paper Lanterns essentials", Public: true, Owner: "Lamplight",
			TrackIDs: pick(s.order, 0, 1, 2, 5, 6, 7)},
		{ID: "fakepublic0000000003", Name: "Night drive", Public: true, Owner: "Tide Tables",
			TrackIDs: pick(s.order, 44, 45, 46, 49, 50, 53)},
	}
	s.saved = []string{"fakealbum0000000000502", "fakealbum0000000000301", "fakealbum0000000000101"}
	s.recentFrom = map[string]string{}
	s.liked = pick(s.order, 1, 10, 19, 27, 36)
	s.followed = []string{"fakeartist000000000001", "fakeartist000000000003"}
	s.recent = pick(s.order, 2, 11, 20, 30, 41, 6)
	// The newest was played from a saved album, two from a playlist of
	// someone else's, the rest on their own.
	s.recentFrom[s.recent[0]] = "spotify:album:" + s.tracks[s.recent[0]].AlbumID
	s.recentFrom[s.recent[1]] = "spotify:playlist:fakepublic0000000001"
	s.recentFrom[s.recent[2]] = "spotify:playlist:fakepublic0000000001"
}

func shares(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func pick(all []string, idx ...int) []string {
	out := make([]string, 0, len(idx))
	for _, i := range idx {
		out = append(out, all[i%len(all)])
	}
	return out
}

// ---- what a test sets up and reads back ---------------------------------

// TrackIDs lists the catalog's track ids in order; Track looks one up.
func (s *Spotify) TrackIDs() []string { return append([]string(nil), s.order...) }

func (s *Spotify) Track(id string) *Track { return s.tracks[id] }

// TrackLength is a track's length, for Sonos.TrackLength.
func (s *Spotify) TrackLength(id string) time.Duration {
	if t := s.tracks[id]; t != nil {
		return t.Length
	}
	return 0
}

// Containers lists every album and playlist with its tracks, for
// Sonos.Containers.
func (s *Spotify) Containers() map[string][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]string{}
	for _, a := range s.albums {
		out["spotify:album:"+a.ID] = append([]string(nil), a.TrackIDs...)
	}
	for _, p := range s.playlists {
		out["spotify:playlist:"+p.ID] = append([]string(nil), p.TrackIDs...)
	}
	for _, p := range s.public {
		out["spotify:playlist:"+p.ID] = append([]string(nil), p.TrackIDs...)
	}
	return out
}

// SavedAlbums lists the album ids in the user's library, newest first.
func (s *Spotify) SavedAlbums() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.saved...)
}

// Album returns a catalog album.
func (s *Spotify) Album(id string) *Album { return s.albums[id] }

// PlayOn makes a device play the tracks from the first, as if the user
// had started them in the Spotify app.
func (s *Spotify) PlayOn(deviceName string, trackIDs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.Devices {
		if d.Name == deviceName {
			s.device = d.ID
		}
	}
	s.queue, s.idx, s.pos, s.playing, s.since = append([]string(nil), trackIDs...), 0, 0, true, s.clock.Now()
}

// AddDevice lists one more Connect device, as when a speaker is picked in
// the Spotify app.
func (s *Spotify) AddDevice(d Device) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Devices = append(s.Devices, &d)
}

// RemoveDevice takes a device off the list, as when its app has been idle.
func (s *Spotify) RemoveDevice(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keep []*Device
	for _, d := range s.Devices {
		if d.Name != name {
			keep = append(keep, d)
		} else if s.device == d.ID {
			s.device, s.playing = "", false
		}
	}
	s.Devices = keep
}

// Player reports the active device's name ("" for none), the track it is
// on, the position, and whether it plays.
func (s *Spotify) Player() (device, trackID string, pos time.Duration, playing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle()
	for _, d := range s.Devices {
		if d.ID == s.device {
			device = d.Name
		}
	}
	if s.idx < len(s.queue) {
		trackID = s.queue[s.idx]
	}
	return device, trackID, s.pos, s.playing
}

// PlayerQueue is the tracks the player holds, the current one included.
func (s *Spotify) PlayerQueue() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle()
	return append([]string(nil), s.queue[min(s.idx, len(s.queue)):]...)
}

// connectState is what a speaker picked in the Spotify app would play:
// the player's track, position and state while the device of that name is
// the active one. ok is false when another device is active, or none.
func (s *Spotify) connectState(device string) (t *Track, artist, album string, pos time.Duration, playing, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle()
	d := s.activeDevice()
	if d == nil || d.Name != device || s.idx >= len(s.queue) {
		return nil, "", "", 0, false, false
	}
	t = s.tracks[s.queue[s.idx]]
	return t, s.artists[t.ArtistID].Name, s.albums[t.AlbumID].Name, s.pos, s.playing, true
}

// connectCommand is a speaker's own button, passed on to the player the
// way a speaker driven by the Spotify app passes it on.
func (s *Spotify) connectCommand(device, cmd string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settle()
	d := s.activeDevice()
	if d == nil || d.Name != device {
		return false
	}
	switch cmd {
	case "play":
		if s.idx >= len(s.queue) {
			return false
		}
		s.playing, s.since = true, s.clock.Now()
	case "pause", "stop":
		s.playing = false
	case "next":
		if s.idx+1 >= len(s.queue) {
			return false
		}
		s.idx, s.pos, s.since = s.idx+1, 0, s.clock.Now()
	case "previous":
		if s.idx == 0 {
			return false
		}
		s.idx, s.pos, s.since = s.idx-1, 0, s.clock.Now()
	}
	return true
}

// Playlists lists the user's playlists; PlaylistByName finds one.
func (s *Spotify) Playlists() []Playlist {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Playlist, len(s.playlists))
	for i, p := range s.playlists {
		out[i] = *p
		out[i].TrackIDs = append([]string(nil), p.TrackIDs...)
	}
	return out
}

func (s *Spotify) PlaylistByName(name string) *Playlist {
	for _, p := range s.Playlists() {
		if p.Name == name {
			return &p
		}
	}
	return nil
}

// Liked lists the liked track ids, newest first.
func (s *Spotify) Liked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.liked...)
}

// Requests lists the calls received, as "METHOD path".
func (s *Spotify) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func (s *Spotify) settle() {
	if !s.playing {
		return
	}
	now := s.clock.Now()
	s.pos += now.Sub(s.since)
	s.since = now
	for s.idx < len(s.queue) {
		d := s.tracks[s.queue[s.idx]].Length
		if s.pos < d {
			return
		}
		s.pos -= d
		s.idx++
		if s.idx >= len(s.queue) && s.Repeat {
			s.idx = 0
		}
	}
	s.playing, s.pos = false, 0
}

// ---- JSON shapes --------------------------------------------------------

type obj = map[string]any

func (s *Spotify) imageURL(id string) string { return s.srv.URL + "/img/" + id + ".png" }

func (s *Spotify) images(id string) []obj {
	return []obj{
		{"url": s.imageURL(id) + "?s=640", "width": 640, "height": 640},
		{"url": s.imageURL(id) + "?s=300", "width": 300, "height": 300},
		{"url": s.imageURL(id) + "?s=64", "width": 64, "height": 64},
	}
}

func (s *Spotify) artistSimple(a *Artist) obj {
	return obj{"id": a.ID, "name": a.Name, "type": "artist", "uri": "spotify:artist:" + a.ID}
}

func (s *Spotify) artistFull(a *Artist) obj {
	o := s.artistSimple(a)
	o["genres"] = a.Genres
	o["popularity"] = 50
	o["images"] = s.images(a.ID)
	o["followers"] = obj{"total": 1000}
	return o
}

func (s *Spotify) albumSimple(a *Album) obj {
	return obj{"id": a.ID, "name": a.Name, "type": "album", "album_type": "album", "album_group": "album",
		"uri": "spotify:album:" + a.ID, "release_date": a.Released, "release_date_precision": "day",
		"total_tracks": len(a.TrackIDs), "images": s.images(a.ID),
		"artists": []obj{s.artistSimple(s.artists[a.ArtistID])}}
}

func (s *Spotify) trackSimple(t *Track) obj {
	return obj{"id": t.ID, "name": t.Name, "type": "track", "uri": "spotify:track:" + t.ID,
		"duration_ms": int(t.Length / time.Millisecond), "explicit": false, "track_number": 1,
		"artists": []obj{s.artistSimple(s.artists[t.ArtistID])}}
}

func (s *Spotify) trackFull(t *Track) obj {
	o := s.trackSimple(t)
	o["album"] = s.albumSimple(s.albums[t.AlbumID])
	o["popularity"] = t.Popularity
	return o
}

func (s *Spotify) albumFull(a *Album) obj {
	o := s.albumSimple(a)
	items := make([]obj, 0, len(a.TrackIDs))
	for _, id := range a.TrackIDs {
		items = append(items, s.trackSimple(s.tracks[id]))
	}
	o["tracks"] = page(items, 0, 50, len(items))
	return o
}

func (s *Spotify) playlistSimple(p *Playlist) obj {
	owner := obj{"id": UserID, "display_name": "Fake Listener"}
	if p.Owner != "" {
		owner = obj{"id": "fake-" + strings.ToLower(strings.ReplaceAll(p.Owner, " ", "-")), "display_name": p.Owner}
	}
	return obj{"id": p.ID, "name": p.Name, "description": p.Description, "public": p.Public, "type": "playlist",
		"uri": "spotify:playlist:" + p.ID, "snapshot_id": "snap", "collaborative": false,
		"owner":  owner,
		"tracks": obj{"href": "", "total": len(p.TrackIDs)}, "images": s.playlistImages(p)}
}

func (s *Spotify) playlistImages(p *Playlist) []obj {
	if len(p.TrackIDs) == 0 {
		return []obj{}
	}
	return s.images(s.tracks[p.TrackIDs[0]].AlbumID)
}

func (s *Spotify) playlistItems(p *Playlist, offset, limit int) obj {
	var items []obj
	for _, id := range slice(p.TrackIDs, offset, limit) {
		items = append(items, obj{"added_at": "2026-11-01T12:00:00Z", "is_local": false, "track": s.trackFull(s.tracks[id])})
	}
	return page(items, offset, limit, len(p.TrackIDs))
}

func (s *Spotify) deviceObj(d *Device) obj {
	return obj{"id": d.ID, "name": d.Name, "type": d.Type, "is_active": d.ID == s.device,
		"is_restricted": d.Restricted, "volume_percent": d.Volume}
}

func page[T any](items []T, offset, limit, total int) obj {
	if items == nil {
		items = []T{}
	}
	return obj{"items": items, "offset": offset, "limit": limit, "total": total, "next": nil, "previous": nil, "href": ""}
}

func slice(ids []string, offset, limit int) []string {
	if offset > len(ids) {
		offset = len(ids)
	}
	end := min(len(ids), offset+limit)
	return ids[offset:end]
}

// ---- HTTP ---------------------------------------------------------------

func (s *Spotify) serve(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(r.URL.Path, "/")
	if strings.HasPrefix(path, "img/") {
		s.serveImage(w, strings.TrimSuffix(strings.TrimPrefix(path, "img/"), ".png"))
		return
	}
	if path == "authorize" {
		s.serveAuthorize(w, r)
		return
	}
	if path == "api/token" {
		s.serveToken(w, r)
		return
	}
	path, ok := strings.CutPrefix(path, "v1/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body obj
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+path)
	status, out := s.route(r, path, body)
	if status >= 400 && out == nil {
		out = obj{"error": obj{"status": status, "message": http.StatusText(status)}}
	}
	writeJSON(w, status, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	if v == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// serveAuthorize is the page a user signs in on. The fake's user always
// agrees (or, with DenyAuthorize, never): the answer is the redirect a
// browser would follow, with a code and the state it was given.
func (s *Spotify) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || back.Host == "" || q.Get("client_id") == "" || q.Get("response_type") != "code" {
		http.Error(w, "INVALID_CLIENT: Invalid redirect URI", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.requests = append(s.requests, "GET authorize")
	answer := url.Values{"state": {q.Get("state")}}
	if s.DenyAuthorize {
		answer.Set("error", "access_denied")
	} else {
		s.authSeq++
		code := fmt.Sprintf("fake-code-%d", s.authSeq)
		if s.codes == nil {
			s.codes = map[string]string{}
		}
		s.codes[code] = q.Get("redirect_uri")
		if s.challenges == nil {
			s.challenges = map[string]string{}
		}
		s.challenges[code] = q.Get("code_challenge")
		answer.Set("code", code)
	}
	s.mu.Unlock()
	back.RawQuery = answer.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

// serveToken trades a code for tokens, once, and a refresh token for a
// new access token. Anything else is refused as Spotify refuses it.
func (s *Spotify) serveToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, "POST api/token "+r.PostForm.Get("grant_type"))
	refuse := func(desc string) {
		writeJSON(w, 400, obj{"error": "invalid_grant", "error_description": desc})
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		code := r.PostForm.Get("code")
		made, ok := s.codes[code]
		if !ok {
			refuse("Invalid authorization code")
			return
		}
		if made != r.PostForm.Get("redirect_uri") {
			refuse("Invalid redirect URI")
			return
		}
		if want := s.challenges[code]; want != "" {
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != want {
				refuse("code_verifier was incorrect")
				return
			}
		}
		delete(s.codes, code)
		s.authSeq++
		token := fmt.Sprintf("fake-refresh-%d", s.authSeq)
		if s.refresh == nil {
			s.refresh = map[string]bool{}
		}
		s.refresh[token] = true
		writeJSON(w, 200, obj{"access_token": "fake-access", "token_type": "Bearer", "expires_in": 3600,
			"refresh_token": token, "scope": r.PostForm.Get("scope")})
	case "refresh_token":
		token := r.PostForm.Get("refresh_token")
		if token != "fake-refresh" && !s.refresh[token] {
			refuse("Refresh token revoked")
			return
		}
		writeJSON(w, 200, obj{"access_token": "fake-access-refreshed", "token_type": "Bearer", "expires_in": 3600})
	default:
		writeJSON(w, 400, obj{"error": "unsupported_grant_type"})
	}
}

func (s *Spotify) serveImage(w http.ResponseWriter, id string) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(tilePNG(id))
}

// tilePNG draws a small checked picture whose colour follows the id.
func tilePNG(id string) []byte {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	v := h.Sum32()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	base := color.RGBA{uint8(60 + v%140), uint8(60 + (v>>8)%140), uint8(60 + (v>>16)%140), 255}
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			c := base
			if (x+y)/16%2 == 1 {
				c = color.RGBA{base.R / 2, base.G / 2, base.B / 2, 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func (s *Spotify) fail(kind string) (int, bool) {
	st, ok := s.Fail[kind]
	return st, ok
}

func intParam(r *http.Request, name string, def int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil {
		return n
	}
	return def
}

func idsOf(uris any) []string {
	var out []string
	list, _ := uris.([]any)
	for _, u := range list {
		if str, ok := u.(string); ok {
			out = append(out, strings.TrimPrefix(str, "spotify:track:"))
		}
	}
	return out
}

func (s *Spotify) route(r *http.Request, path string, body obj) (int, any) {
	q := r.URL.Query()
	seg := strings.Split(path, "/")
	limit := intParam(r, "limit", 20)
	offset := intParam(r, "offset", 0)
	switch {
	case path == "me":
		return 200, obj{"id": UserID, "display_name": "Fake Listener", "country": "US", "product": "premium"}

	// ---- player ----
	case path == "me/player/devices":
		devs := make([]obj, 0, len(s.Devices))
		for _, d := range s.Devices {
			devs = append(devs, s.deviceObj(d))
		}
		return 200, obj{"devices": devs}
	case path == "me/player" && r.Method == http.MethodGet, path == "me/player/currently-playing":
		s.settle()
		d := s.activeDevice()
		if d == nil || s.idx >= len(s.queue) {
			return 204, nil
		}
		return 200, obj{"device": s.deviceObj(d), "is_playing": s.playing, "progress_ms": int(s.pos / time.Millisecond),
			"timestamp": s.clock.Now().UnixMilli(), "shuffle_state": false, "repeat_state": "off",
			"currently_playing_type": "track", "item": s.trackFull(s.tracks[s.queue[s.idx]])}
	case path == "me/player" && r.Method == http.MethodPut: // transfer
		ids, _ := body["device_ids"].([]any)
		if len(ids) == 0 {
			return 400, nil
		}
		id, _ := ids[0].(string)
		if s.deviceByID(id) == nil {
			return 404, nil
		}
		s.settle()
		s.device = id
		if play, _ := body["play"].(bool); play {
			s.playing, s.since = true, s.clock.Now()
		}
		return 204, nil
	case path == "me/player/queue" && r.Method == http.MethodGet:
		if st, ok := s.fail("queue"); ok {
			return st, nil
		}
		s.settle()
		var cur any
		next := []obj{}
		if s.idx < len(s.queue) {
			cur = s.trackFull(s.tracks[s.queue[s.idx]])
			for _, id := range s.queue[s.idx+1:] {
				next = append(next, s.trackFull(s.tracks[id]))
			}
		}
		if len(next) > 20 {
			next = next[:20]
		}
		return 200, obj{"currently_playing": cur, "queue": next}
	case path == "me/player/queue" && r.Method == http.MethodPost:
		id := strings.TrimPrefix(q.Get("uri"), "spotify:track:")
		if s.tracks[id] == nil {
			return 400, nil
		}
		if s.activeDevice() == nil {
			return 404, nil
		}
		at := min(s.idx+1, len(s.queue))
		s.queue = append(s.queue[:at:at], append([]string{id}, s.queue[at:]...)...)
		return 204, nil
	case strings.HasPrefix(path, "me/player/"):
		return s.playerCommand(r, seg[2], body)

	// ---- catalog ----
	case seg[0] == "tracks" && len(seg) == 2:
		t := s.tracks[seg[1]]
		if t == nil {
			return 404, nil
		}
		return 200, s.trackFull(t)
	case path == "tracks":
		if st, ok := s.fail("tracks-batch"); ok {
			return st, nil
		}
		var out []any
		for _, id := range strings.Split(q.Get("ids"), ",") {
			if t := s.tracks[id]; t != nil {
				out = append(out, s.trackFull(t))
			} else {
				out = append(out, nil)
			}
		}
		return 200, obj{"tracks": out}
	case seg[0] == "artists" && len(seg) == 2:
		a := s.artists[seg[1]]
		if a == nil {
			return 404, nil
		}
		return 200, s.artistFull(a)
	case path == "artists":
		var out []any
		for _, id := range strings.Split(q.Get("ids"), ",") {
			if a := s.artists[id]; a != nil {
				out = append(out, s.artistFull(a))
			} else {
				out = append(out, nil)
			}
		}
		return 200, obj{"artists": out}
	case seg[0] == "artists" && len(seg) == 3:
		a := s.artists[seg[1]]
		if a == nil {
			return 404, nil
		}
		switch seg[2] {
		case "top-tracks":
			if st, ok := s.fail("top-tracks"); ok {
				return st, nil
			}
			return 200, obj{"tracks": s.byPopularity(a.ID, 10)}
		case "albums":
			var items []obj
			for _, al := range s.sortedAlbums() {
				if al.ArtistID == a.ID {
					items = append(items, s.albumSimple(al))
				}
			}
			return 200, page(items, 0, limit, len(items))
		case "related-artists":
			var out []obj
			for _, id := range a.Related {
				out = append(out, s.artistFull(s.artists[id]))
			}
			return 200, obj{"artists": out}
		}
	case seg[0] == "albums" && len(seg) == 2:
		a := s.albums[seg[1]]
		if a == nil {
			return 404, nil
		}
		return 200, s.albumFull(a)
	case seg[0] == "albums" && len(seg) == 3 && seg[2] == "tracks":
		a := s.albums[seg[1]]
		if a == nil {
			return 404, nil
		}
		var items []obj
		for _, id := range slice(a.TrackIDs, offset, limit) {
			items = append(items, s.trackSimple(s.tracks[id]))
		}
		return 200, page(items, offset, limit, len(a.TrackIDs))
	case path == "search":
		return 200, s.search(q.Get("q"), q.Get("type"), limit)
	case path == "browse/new-releases":
		albums := s.sortedAlbums()
		sort.SliceStable(albums, func(i, j int) bool { return albums[i].Released > albums[j].Released })
		var items []obj
		for _, a := range albums[:min(limit, len(albums))] {
			items = append(items, s.albumSimple(a))
		}
		return 200, obj{"albums": page(items, 0, limit, len(albums))}

	// ---- library ----
	case path == "me/albums" && r.Method == http.MethodGet:
		if st, ok := s.fail("saved-albums"); ok {
			return st, nil
		}
		var items []obj
		for _, id := range slice(s.saved, offset, limit) {
			items = append(items, obj{"added_at": "2026-11-28T08:00:00Z", "album": s.albumFull(s.albums[id])})
		}
		return 200, page(items, offset, limit, len(s.saved))
	case path == "me/tracks" && r.Method == http.MethodGet:
		var items []obj
		for _, id := range slice(s.liked, offset, limit) {
			items = append(items, obj{"added_at": "2026-11-20T08:00:00Z", "track": s.trackFull(s.tracks[id])})
		}
		return 200, page(items, offset, limit, len(s.liked))
	case path == "me/tracks" && r.Method == http.MethodPut:
		for _, id := range strings.Split(q.Get("ids"), ",") {
			if s.tracks[id] != nil && !contains(s.liked, id) {
				s.liked = append([]string{id}, s.liked...)
			}
		}
		return 200, nil
	case path == "me/tracks" && r.Method == http.MethodDelete:
		for _, id := range strings.Split(q.Get("ids"), ",") {
			s.liked = without(s.liked, id)
		}
		return 200, nil
	case path == "me/tracks/contains":
		var out []bool
		for _, id := range strings.Split(q.Get("ids"), ",") {
			out = append(out, contains(s.liked, id))
		}
		return 200, out
	case path == "me/top/tracks":
		var items []obj
		for _, id := range slice(s.order, 0, limit) {
			items = append(items, s.trackFull(s.tracks[id]))
		}
		return 200, page(items, 0, limit, len(items))
	case path == "me/top/artists":
		var items []obj
		for _, a := range s.sortedArtists() {
			items = append(items, s.artistFull(a))
		}
		items = items[:min(limit, len(items))]
		return 200, page(items, 0, limit, len(items))
	case path == "me/following" && r.Method == http.MethodGet:
		var items []obj
		for _, id := range s.followed {
			items = append(items, s.artistFull(s.artists[id]))
		}
		return 200, obj{"artists": obj{"items": items, "total": len(items), "limit": 50, "next": nil,
			"cursors": obj{"after": ""}, "href": ""}}
	case path == "me/following" && r.Method == http.MethodPut:
		for _, id := range strings.Split(q.Get("ids"), ",") {
			if s.artists[id] != nil && !contains(s.followed, id) {
				s.followed = append(s.followed, id)
			}
		}
		return 204, nil
	case path == "me/following" && r.Method == http.MethodDelete:
		for _, id := range strings.Split(q.Get("ids"), ",") {
			s.followed = without(s.followed, id)
		}
		return 204, nil

	// ---- playlists ----
	case path == "me/playlists":
		var items []obj
		for _, p := range s.playlists {
			items = append(items, s.playlistSimple(p))
		}
		total := len(items)
		if offset > total {
			offset = total
		}
		items = items[offset:min(total, offset+limit)]
		return 200, page(items, offset, limit, total)
	case seg[0] == "users" && len(seg) == 3 && seg[2] == "playlists" && r.Method == http.MethodPost:
		name, _ := body["name"].(string)
		if name == "" {
			return 400, nil
		}
		desc, _ := body["description"].(string)
		public, _ := body["public"].(bool)
		p := &Playlist{ID: fmt.Sprintf("fakeplaylist%08d", s.nextID), Name: name, Description: desc, Public: public}
		s.nextID++
		s.playlists = append([]*Playlist{p}, s.playlists...)
		return 201, s.playlistFull(p)
	case seg[0] == "playlists" && len(seg) >= 2:
		p := s.playlistByID(seg[1])
		if p == nil {
			return 404, nil
		}
		return s.playlistRoute(r, p, seg[2:], body, offset, limit)
	}
	return 404, nil
}

func (s *Spotify) playlistFull(p *Playlist) obj {
	o := s.playlistSimple(p)
	o["tracks"] = s.playlistItems(p, 0, 100)
	o["followers"] = obj{"total": 0}
	return o
}

func (s *Spotify) playlistRoute(r *http.Request, p *Playlist, rest []string, body obj, offset, limit int) (int, any) {
	q := r.URL.Query()
	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		return 200, s.playlistFull(p)
	case len(rest) == 0 && r.Method == http.MethodPut:
		if v, ok := body["name"].(string); ok {
			p.Name = v
		}
		if v, ok := body["description"].(string); ok {
			p.Description = v
		}
		return 200, nil
	case len(rest) == 1 && rest[0] == "followers" && r.Method == http.MethodDelete:
		var keep []*Playlist
		for _, x := range s.playlists {
			if x != p {
				keep = append(keep, x)
			}
		}
		s.playlists = keep
		return 200, nil
	case len(rest) == 1 && rest[0] == "tracks":
		ids := idsOf(body["uris"])
		if u := q.Get("uris"); u != "" {
			for _, x := range strings.Split(u, ",") {
				ids = append(ids, strings.TrimPrefix(x, "spotify:track:"))
			}
		}
		for _, id := range ids {
			if s.tracks[id] == nil {
				return 400, nil
			}
		}
		switch r.Method {
		case http.MethodGet:
			if limit == 20 {
				limit = 100
			}
			return 200, s.playlistItems(p, offset, limit)
		case http.MethodPost:
			p.TrackIDs = append(p.TrackIDs, ids...)
			return 201, obj{"snapshot_id": "snap"}
		case http.MethodPut:
			p.TrackIDs = ids
			return 201, obj{"snapshot_id": "snap"}
		case http.MethodDelete:
			list, _ := body["tracks"].([]any)
			for _, it := range list {
				m, _ := it.(map[string]any)
				uri, _ := m["uri"].(string)
				p.TrackIDs = without(p.TrackIDs, strings.TrimPrefix(uri, "spotify:track:"))
			}
			return 200, obj{"snapshot_id": "snap"}
		}
	}
	return 404, nil
}

func (s *Spotify) playerCommand(r *http.Request, cmd string, body obj) (int, any) {
	q := r.URL.Query()
	if cmd == "recently-played" {
		var items []obj
		at := s.clock.Now()
		for _, id := range s.recent {
			at = at.Add(-4 * time.Minute)
			it := obj{"track": s.trackFull(s.tracks[id]), "played_at": at.UTC().Format("2006-01-02T15:04:05.000Z")}
			if uri := s.recentFrom[id]; uri != "" {
				it["context"] = obj{"uri": uri, "type": strings.Split(uri, ":")[1], "href": "", "external_urls": obj{}}
			}
			items = append(items, it)
		}
		return 200, obj{"items": items, "limit": 50, "next": nil, "cursors": obj{"after": "", "before": ""}, "href": ""}
	}
	s.settle()
	target := s.activeDevice()
	if id := q.Get("device_id"); id != "" {
		target = s.deviceByID(id)
		if target == nil {
			return 404, nil
		}
	}
	if target == nil {
		return 404, obj{"error": obj{"status": 404, "message": "Player command failed: No active device found", "reason": "NO_ACTIVE_DEVICE"}}
	}
	if target.Restricted {
		return 403, nil
	}
	switch cmd {
	case "play":
		if st, ok := s.fail("play"); ok {
			return st, nil
		}
		if ids := idsOf(body["uris"]); len(ids) > 0 {
			for _, id := range ids {
				if s.tracks[id] == nil {
					return 400, nil
				}
			}
			s.queue, s.idx, s.pos = ids, 0, 0
			if ms, ok := body["position_ms"].(float64); ok {
				s.pos = time.Duration(ms) * time.Millisecond
			}
		} else if s.idx >= len(s.queue) {
			return 403, nil
		}
		s.device, s.playing, s.since = target.ID, true, s.clock.Now()
	case "pause":
		if target.ID != s.device || !s.playing {
			return 403, nil
		}
		s.playing = false
	case "next":
		if s.idx+1 >= len(s.queue) {
			s.playing = false
			s.idx = len(s.queue)
		} else {
			s.idx++
		}
		s.pos, s.since = 0, s.clock.Now()
	case "previous":
		if s.idx > 0 {
			s.idx--
		}
		s.pos, s.since = 0, s.clock.Now()
	case "seek":
		s.pos, s.since = time.Duration(intParam(r, "position_ms", 0))*time.Millisecond, s.clock.Now()
	case "volume":
		if target.Type == "Smartphone" {
			return 403, obj{"error": obj{"status": 403, "message": "Player command failed: Cannot control device volume", "reason": "VOLUME_CONTROL_DISALLOW"}}
		}
		target.Volume = intParam(r, "volume_percent", target.Volume)
	case "shuffle", "repeat":
	default:
		return 404, nil
	}
	return 204, nil
}

func (s *Spotify) activeDevice() *Device { return s.deviceByID(s.device) }

func (s *Spotify) deviceByID(id string) *Device {
	for _, d := range s.Devices {
		if d.ID == id && id != "" {
			return d
		}
	}
	return nil
}

func (s *Spotify) playlistByID(id string) *Playlist {
	for _, p := range s.playlists {
		if p.ID == id {
			return p
		}
	}
	for _, p := range s.public {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (s *Spotify) sortedArtists() []*Artist {
	out := make([]*Artist, 0, len(s.artists))
	for _, a := range s.artists {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Spotify) sortedAlbums() []*Album {
	out := make([]*Album, 0, len(s.albums))
	for _, a := range s.albums {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Spotify) byPopularity(artistID string, n int) []obj {
	var ts []*Track
	for _, id := range s.order {
		if t := s.tracks[id]; t.ArtistID == artistID {
			ts = append(ts, t)
		}
	}
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].Popularity > ts[j].Popularity })
	var out []obj
	for _, t := range ts[:min(n, len(ts))] {
		out = append(out, s.trackFull(t))
	}
	return out
}

// search matches the words of q against names. Field filters narrow the
// tracks.
func (s *Spotify) search(q, typ string, limit int) obj {
	out := obj{}
	// Field filters, as Spotify takes them: artist:"Name", track:"Title",
	// album:"Name". What is left is matched as loose words.
	filter := map[string]string{}
	for _, field := range []string{"artist", "track", "album"} {
		i := strings.Index(q, field+":")
		if i < 0 {
			continue
		}
		rest := q[i+len(field)+1:]
		val := ""
		if strings.HasPrefix(rest, `"`) {
			if j := strings.Index(rest[1:], `"`); j >= 0 {
				val, rest = rest[1:1+j], rest[j+2:]
			}
		} else {
			val, rest, _ = strings.Cut(rest, " ")
		}
		filter[field] = val
		q = strings.TrimSpace(q[:i] + " " + rest)
	}
	artistFilter := filter["artist"]
	words := strings.Fields(strings.ToLower(q))
	match := func(text string) bool {
		low := strings.ToLower(text)
		for _, w := range words {
			if !strings.Contains(low, w) {
				return false
			}
		}
		return true
	}
	for _, t := range strings.Split(typ, ",") {
		switch t {
		case "track":
			var ts []*Track
			for _, id := range s.order {
				tr := s.tracks[id]
				a := s.artists[tr.ArtistID]
				if artistFilter != "" && !strings.EqualFold(a.Name, artistFilter) {
					continue
				}
				if f := filter["track"]; f != "" && !strings.Contains(strings.ToLower(tr.Name), strings.ToLower(f)) {
					continue
				}
				if f := filter["album"]; f != "" && !strings.EqualFold(s.albums[tr.AlbumID].Name, f) {
					continue
				}
				if match(tr.Name + " " + a.Name + " " + s.albums[tr.AlbumID].Name) {
					ts = append(ts, tr)
				}
			}
			// An exact title comes first, then the more popular.
			sort.SliceStable(ts, func(i, j int) bool {
				ei, ej := strings.EqualFold(ts[i].Name, q), strings.EqualFold(ts[j].Name, q)
				if ei != ej {
					return ei
				}
				return ts[i].Popularity > ts[j].Popularity
			})
			var items []obj
			for _, tr := range ts[:min(limit, len(ts))] {
				items = append(items, s.trackFull(tr))
			}
			out["tracks"] = page(items, 0, limit, len(ts))
		case "artist":
			var items []obj
			for _, a := range s.sortedArtists() {
				if match(a.Name) && len(items) < limit {
					items = append(items, s.artistFull(a))
				}
			}
			out["artists"] = page(items, 0, limit, len(items))
		case "album":
			var items []obj
			for _, a := range s.sortedAlbums() {
				if match(a.Name+" "+s.artists[a.ArtistID].Name) && len(items) < limit {
					items = append(items, s.albumSimple(a))
				}
			}
			out["albums"] = page(items, 0, limit, len(items))
		case "playlist":
			var items []obj
			for _, p := range append(append([]*Playlist{}, s.public...), s.playlists...) {
				if match(p.Name+" "+p.Description) && len(items) < limit {
					items = append(items, s.playlistSimple(p))
				}
			}
			out["playlists"] = page(items, 0, limit, len(items))
		}
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func without(list []string, v string) []string {
	var out []string
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}
