package spot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sp "github.com/zmb3/spotify/v2"
)

// Spotify Connect devices: the phone, the Mac, anything else the Spotify
// app can play on. They sit beside the rooms. Spotify only lists a device
// while its app was active recently, so a phone that has been asleep for a
// while is not there to play on until its Spotify app is opened.

// ConnectDevice is one Spotify Connect device that is not a Sonos room.
type ConnectDevice struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"` // Smartphone, Computer, ...
	Active bool   `json:"active"`
	// Volume is 0 to 100. Spotify cannot set it on every device (most
	// phones keep it to their own buttons); ConnectVolume says so then.
	Volume     int        `json:"volume"`
	Playing    bool       `json:"playing"`
	Track      *TrackView `json:"track,omitempty"`
	PositionMS int64      `json:"position_ms,omitempty"`
}

// dataDir is the directory a plugin host gave spot for its files, "" when
// spot runs on its own.
func dataDir() string { return os.Getenv("CONDUIT_PLUGIN_DATA") }

// tokenPath is where the OAuth token is kept: SPOTIFY_TOKEN_PATH, else the
// plugin data directory, else the working directory.
func tokenPath() string {
	if p := os.Getenv("SPOTIFY_TOKEN_PATH"); p != "" {
		return p
	}
	if d := dataDir(); d != "" {
		return filepath.Join(d, defaultTokenPath)
	}
	return defaultTokenPath
}

// pickCover chooses the cover to show beside a track: the smallest image
// at least 300 px wide, else the largest there is. Spotify lists images
// largest first, usually 640, 300 and 64.
func pickCover(images []sp.Image) string {
	best := ""
	bestW := 0
	for _, im := range images {
		w := int(im.Width)
		switch {
		case best == "":
			best, bestW = im.URL, w
		case w >= 300 && (bestW < 300 || w < bestW):
			best, bestW = im.URL, w
		case w < 300 && bestW < 300 && w > bestW:
			best, bestW = im.URL, w
		}
	}
	return best
}

// viewOf is a cached or fetched track as shown to a person.
func viewOf(t *trackInfo) *TrackView {
	if t == nil {
		return nil
	}
	return &TrackView{ID: t.TrackID, Title: t.Title, Artist: t.Artist, Album: t.Album,
		ImageURL: t.ImageURL, DurationMS: t.DurationMS}
}

// tracksByID returns what is known about each track id: from the local
// cache where the row has a title and a cover, from Spotify for the rest
// (then cached). Best-effort: an id that cannot be looked up is left out.
func tracksByID(ctx context.Context, ids []string) map[string]*trackInfo {
	out := map[string]*trackInfo{}
	var missing []string
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if t, err := LookupTrack(ctx, id); err == nil && t != nil && t.Title != "" && t.ImageURL != "" {
			out[id] = t
			continue
		}
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return out
	}
	fetched, err := lookupSpotifyTracks(ctx, missing)
	if err != nil {
		// Offline or not signed in: fall back to whatever the cache has.
		for _, id := range missing {
			if t, err := LookupTrack(ctx, id); err == nil && t != nil {
				out[id] = t
			}
		}
		return out
	}
	for id, t := range fetched {
		_ = CacheTrack(ctx, t, -1)
		out[id] = t
	}
	return out
}

// enrichHousehold fills in title, artist, album, cover and length of what
// each group plays, and records a track the speakers moved on to by
// themselves.
func enrichHousehold(ctx context.Context, h *Household) {
	var ids []string
	for _, g := range h.Groups {
		if g.Track != nil && g.Track.ID != "" {
			ids = append(ids, g.Track.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	known := tracksByID(ctx, ids)
	for i := range h.Groups {
		g := &h.Groups[i]
		if g.Track == nil || g.Track.ID == "" {
			continue
		}
		t := known[g.Track.ID]
		if t == nil {
			continue
		}
		if t.Title != "" {
			g.Track.Title = t.Title
		}
		if t.Artist != "" {
			g.Track.Artist = t.Artist
		}
		if t.Album != "" {
			g.Track.Album = t.Album
		}
		g.Track.ImageURL = t.ImageURL
		if g.Track.DurationMS == 0 {
			g.Track.DurationMS = t.DurationMS
		}
		if g.State == "playing" {
			logQueueAdvance(ctx, g.Coordinator, t.TrackID, t.ArtistID)
		}
	}
}

// LoadEverything reads the household and the Connect devices beside it.
// The Connect devices are best-effort: without Spotify the rooms still
// come back, and the error says why the devices are missing.
func LoadEverything(ctx context.Context) (*Household, error) {
	h, err := LoadHousehold(ctx)
	if err != nil {
		return nil, err
	}
	devs, cerr := loadConnect(ctx, h)
	h.Connect = devs
	return h, cerr
}

// loadConnect lists the Connect devices that are not rooms of h.
func loadConnect(ctx context.Context, h *Household) ([]ConnectDevice, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	devs, err := c.PlayerDevices(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Spotify devices: %w", err)
	}
	rooms := map[string]bool{}
	if h != nil {
		for _, n := range h.RoomNames() {
			rooms[strings.ToLower(n)] = true
		}
	}
	var out []ConnectDevice
	for _, d := range devs {
		if rooms[strings.ToLower(d.Name)] || d.Restricted {
			continue // a Sonos room seen through Spotify, or a device the API cannot control
		}
		out = append(out, ConnectDevice{ID: string(d.ID), Name: d.Name, Type: d.Type, Active: d.Active,
			Volume: int(d.Volume)})
	}
	if len(out) == 0 {
		return out, nil
	}
	st, err := c.PlayerState(ctx)
	if err != nil || st == nil || st.Item == nil {
		return out, nil
	}
	for i := range out {
		if out[i].ID != string(st.Device.ID) {
			continue
		}
		out[i].Playing = st.Playing
		out[i].PositionMS = int64(st.Progress)
		info := makeTrackInfo(st.Item)
		_ = CacheTrack(ctx, info, int(st.Item.Popularity))
		out[i].Track = viewOf(info)
	}
	return out, nil
}

// FindConnect resolves a device name: the exact name in any case, else
// the one device whose name contains it.
func (h *Household) FindConnect(name string) (*ConnectDevice, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	var partial []*ConnectDevice
	for i := range h.Connect {
		d := &h.Connect[i]
		low := strings.ToLower(d.Name)
		if low == want {
			return d, nil
		}
		if want != "" && strings.Contains(low, want) {
			partial = append(partial, d)
		}
	}
	if len(partial) == 1 {
		return partial[0], nil
	}
	names := make([]string, len(h.Connect))
	for i, d := range h.Connect {
		names[i] = d.Name
	}
	if len(partial) > 1 {
		return nil, fmt.Errorf("%q matches several devices; name one of: %s", name, strings.Join(names, ", "))
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no Spotify device matching %q: none are listed. A phone or computer only appears while its Spotify app was active recently; open Spotify on it and try again", name)
	}
	return nil, fmt.Errorf("no Spotify device matching %q; listed now: %s. A phone or computer only appears while its Spotify app was active recently", name, strings.Join(names, ", "))
}

// ConnectTransport runs pause, resume, next or previous on a Connect
// device.
func ConnectTransport(ctx context.Context, device, action string) (*ConnectDevice, error) {
	d, c, err := connectTarget(ctx, device)
	if err != nil {
		return nil, err
	}
	id := sp.ID(d.ID)
	opt := &sp.PlayOptions{DeviceID: &id}
	switch action {
	case "pause", "stop":
		action = "pause"
		err = c.PauseOpt(ctx, opt)
	case "resume", "play":
		action = "resume"
		err = c.PlayOpt(ctx, opt)
	case "next":
		err = c.NextOpt(ctx, opt)
	case "previous":
		err = c.PreviousOpt(ctx, opt)
	default:
		return nil, fmt.Errorf("unknown action %q (pause, resume, next, previous)", action)
	}
	if err != nil {
		return nil, fmt.Errorf("%s on %s: %w", action, d.Name, err)
	}
	logEvent(ctx, EventRow{Kind: action, Zone: nullable(d.Name), Source: nullable("connect")})
	return d, nil
}

// ConnectVolume sets a Connect device's volume, 0 to 100.
func ConnectVolume(ctx context.Context, device string, level int) (*ConnectDevice, error) {
	d, c, err := connectTarget(ctx, device)
	if err != nil {
		return nil, err
	}
	level = clampInt(level, 0, 100)
	id := sp.ID(d.ID)
	if err := c.VolumeOpt(ctx, level, &sp.PlayOptions{DeviceID: &id}); err != nil {
		return nil, fmt.Errorf("volume on %s: %w (some devices, most phones, only take volume from their own buttons)", d.Name, err)
	}
	d.Volume = level
	logEvent(ctx, EventRow{Kind: "volume", Zone: nullable(d.Name), Source: nullable("connect"),
		Payload: marshalPayload(map[string]any{"level": level})})
	return d, nil
}

func connectTarget(ctx context.Context, device string) (*ConnectDevice, *sp.Client, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	// The rooms are read so a Sonos room is never taken for a device; a
	// household that cannot be reached does not stop a phone being paused.
	h, err := loadTopology(ctx)
	if err != nil {
		h = &Household{}
	}
	devs, err := loadConnect(ctx, h)
	if err != nil {
		return nil, nil, err
	}
	h.Connect = devs
	d, err := h.FindConnect(device)
	if err != nil {
		return nil, nil, err
	}
	return d, c, nil
}
