package spot

import (
	"context"
	"fmt"
	"sort"

	sp "github.com/zmb3/spotify/v2"
)

// Spotify has been taking Web API endpoints away from apps (artist top
// tracks, the batch track lookup, the popularity field). spot's app is
// old enough to keep them today; these fall back to what every app can
// still call, so losing one degrades a feature instead of breaking it.

// topTracksOf returns an artist's best-known tracks: from the top-tracks
// endpoint, else from a search for the artist's tracks ordered by
// popularity (or by the search's own order when popularity is gone too).
func topTracksOf(ctx context.Context, c *sp.Client, artistID sp.ID) ([]sp.FullTrack, error) {
	tops, err := c.GetArtistsTopTracks(ctx, artistID, "US")
	if err == nil {
		return tops, nil
	}
	a, aerr := c.GetArtist(ctx, artistID)
	if aerr != nil {
		return nil, fmt.Errorf("artist top tracks: %w", err)
	}
	var found []sp.FullTrack
	for _, limit := range []int{50, 10} { // newer apps are held to 10 a page
		res, serr := c.Search(ctx, `artist:"`+a.Name+`"`, sp.SearchTypeTrack, sp.Limit(limit))
		if serr != nil {
			continue
		}
		if res.Tracks != nil {
			found = res.Tracks.Tracks
		}
		break
	}
	var out []sp.FullTrack
	for _, t := range found {
		for _, ta := range t.Artists {
			if ta.ID == artistID {
				out = append(out, t)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("artist top tracks: %w", err)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Popularity > out[j].Popularity })
	if len(out) > 10 {
		out = out[:10]
	}
	return out, nil
}

// tracksOf fetches tracks by id: fifty at a time, else one by one when
// the batch lookup is refused.
func tracksOf(ctx context.Context, c *sp.Client, ids []sp.ID) ([]*sp.FullTrack, error) {
	tracks, err := c.GetTracks(ctx, ids)
	if err == nil {
		return tracks, nil
	}
	var out []*sp.FullTrack
	for _, id := range ids {
		t, terr := c.GetTrack(ctx, id)
		if terr != nil {
			if len(out) == 0 {
				return nil, err // the single lookup fails too: report the first error
			}
			continue
		}
		out = append(out, t)
	}
	return out, nil
}
