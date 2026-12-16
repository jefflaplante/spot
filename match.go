package spot

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode"

	sp "github.com/zmb3/spotify/v2"
)

// Tracks spot did not start. A speaker playing something chosen in the
// Sonos or Spotify app names it (title, artist, album) but gives no
// Spotify id, and without an id there is no cover, no Like, no history.
// matchTrack finds the track on Spotify by its names and remembers the
// answer, found or not, so a room is not searched for on every reading.

// matchMissTTL is how long "Spotify has no such track" is believed.
const matchMissTTL = 24 * time.Hour

func matchKey(title, artist, album string) string {
	clean := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	return clean(title) + "|" + clean(artist) + "|" + clean(album)
}

// matchTrack returns the Spotify id of the track with these names, "" when
// Spotify has none or cannot be asked now. A track that is found is put
// in the track cache, so its cover and length are known from then on.
func matchTrack(ctx context.Context, title, artist, album string) string {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(artist) == "" {
		return ""
	}
	db, err := getDB(ctx)
	if err != nil {
		return ""
	}
	key := matchKey(title, artist, album)
	var id string
	var at int64
	err = db.QueryRowContext(ctx, `SELECT track_id, looked_at FROM track_matches WHERE key = ?`, key).Scan(&id, &at)
	if err == nil && (id != "" || time.Since(time.Unix(at, 0)) < matchMissTTL) {
		return id
	}
	if err != nil && err != sql.ErrNoRows {
		return ""
	}
	found, pop, err := searchMatch(ctx, title, artist, album)
	if err != nil {
		return "" // not signed in or no network: ask again next time
	}
	id = ""
	if found != nil {
		id = found.TrackID
		_ = CacheTrack(ctx, found, pop)
	}
	_, _ = db.ExecContext(ctx, `INSERT INTO track_matches (key, track_id, looked_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET track_id = excluded.track_id, looked_at = excluded.looked_at`,
		key, id, time.Now().Unix())
	return id
}

// searchMatch asks Spotify for the track. Only a result with the same
// title by the same artist counts: a near miss would put the wrong track
// in Liked Songs. Among those, one from the same album is preferred.
func searchMatch(ctx context.Context, title, artist, album string) (*trackInfo, int, error) {
	c, err := getClient(ctx)
	if err != nil {
		return nil, 0, err
	}
	unquote := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, `"`, " ")) }
	queries := []string{
		fmt.Sprintf(`track:"%s" artist:"%s"`, unquote(title), unquote(artist)),
		// Field filters miss when a speaker spells an artist credit its
		// own way ("A, B"): try the plain words too.
		unquote(title) + " " + unquote(artist),
	}
	for _, q := range queries {
		res, err := c.Search(ctx, q, sp.SearchTypeTrack, sp.Limit(5))
		if err != nil {
			return nil, 0, fmt.Errorf("search %q: %w", q, err)
		}
		if res.Tracks == nil {
			continue
		}
		var best *sp.FullTrack
		for i := range res.Tracks.Tracks {
			t := &res.Tracks.Tracks[i]
			if !sameTitle(t.Name, title) || !sameArtist(t.Artists, artist) {
				continue
			}
			if album != "" && sameTitle(t.Album.Name, album) {
				best = t
				break
			}
			if best == nil {
				best = t
			}
		}
		if best != nil {
			return makeTrackInfo(best), int(best.Popularity), nil
		}
	}
	return nil, 0, nil
}

// nameKey reduces a title to what two spellings of it share: no case, no
// punctuation, and nothing after the name itself ("(Remastered 2011)",
// " - Live").
func nameKey(s string) string {
	full := lettersOnly(s)
	cut := s
	for _, open := range []string{"(", "[", " - "} {
		if i := strings.Index(cut, open); i > 0 {
			cut = cut[:i]
		}
	}
	if k := lettersOnly(cut); k != "" {
		return k
	}
	return full
}

func lettersOnly(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sameTitle(a, b string) bool {
	ka, kb := nameKey(a), nameKey(b)
	return ka != "" && ka == kb
}

// sameArtist reports whether the speaker's artist line names one of the
// track's artists: the same name, or a credit that holds it ("A, B").
func sameArtist(artists []sp.SimpleArtist, line string) bool {
	want := lettersOnly(line)
	if want == "" {
		return false
	}
	for _, a := range artists {
		k := lettersOnly(a.Name)
		if k == "" {
			continue
		}
		if k == want || (len(k) >= 3 && strings.Contains(want, k)) {
			return true
		}
	}
	return false
}
