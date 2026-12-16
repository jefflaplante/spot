package spot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	sp "github.com/zmb3/spotify/v2"
)

// Drafts: a playlist being put together, kept in spot.db until it is
// saved. Every track carries the reason it is there. Nothing is written
// to Spotify until SaveDraft; saving again updates the same playlist.

// Draft is a playlist in the making.
type Draft struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Why  string `json:"why,omitempty"`
	// PlaylistID is the Spotify playlist the draft was saved as, "" when
	// it never was. Saved is true when nothing changed since.
	PlaylistID string       `json:"playlist_id,omitempty"`
	Saved      bool         `json:"saved"`
	Tracks     []DraftTrack `json:"tracks"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
	// Unresolved lists what was asked for and not found, after an add.
	Unresolved []string `json:"unresolved,omitempty"`
}

// DraftTrack is a track of a draft and why it is there.
type DraftTrack struct {
	TrackView
	Reason string `json:"reason,omitempty"`
}

// DraftInput names a track to add: words to search for or a
// spotify:track: URI, and the reason.
type DraftInput struct {
	Query  string `json:"query"`
	Reason string `json:"reason,omitempty"`
}

// DurationMS is the draft's total length.
func (d *Draft) DurationMS() int64 {
	var sum int64
	for _, t := range d.Tracks {
		sum += t.DurationMS
	}
	return sum
}

// CreateDraft starts a draft, with tracks if any are given.
func CreateDraft(ctx context.Context, name, why string, tracks []DraftInput) (*Draft, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("a draft needs a name")
	}
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	res, err := db.ExecContext(ctx, `INSERT INTO drafts (name, why, created_at, updated_at) VALUES (?, ?, ?, ?)`,
		name, strings.TrimSpace(why), now, now)
	if err != nil {
		return nil, fmt.Errorf("create draft: %w", err)
	}
	id, _ := res.LastInsertId()
	if len(tracks) == 0 {
		return GetDraft(ctx, strconv.FormatInt(id, 10))
	}
	return DraftAdd(ctx, strconv.FormatInt(id, 10), tracks)
}

// draftID resolves a draft by its number, else by its exact name in any
// case (the newest when several share it), else by the one name that
// contains ref.
func draftID(ctx context.Context, db *sql.DB, ref string) (int64, error) {
	ref = strings.TrimSpace(ref)
	if n, err := strconv.ParseInt(ref, 10, 64); err == nil {
		var id int64
		if err := db.QueryRowContext(ctx, `SELECT id FROM drafts WHERE id = ?`, n).Scan(&id); err == nil {
			return id, nil
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT id, name FROM drafts ORDER BY id DESC`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var partial []int64
	var names []string
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return 0, err
		}
		if strings.EqualFold(name, ref) {
			return id, nil
		}
		names = append(names, name)
		if ref != "" && strings.Contains(strings.ToLower(name), strings.ToLower(ref)) {
			partial = append(partial, id)
		}
	}
	if len(partial) == 1 {
		return partial[0], nil
	}
	if len(names) == 0 {
		return 0, fmt.Errorf("no draft %q: there are no drafts", ref)
	}
	return 0, fmt.Errorf("no one draft matching %q; drafts: %s", ref, strings.Join(names, ", "))
}

// GetDraft reads a draft with its tracks.
func GetDraft(ctx context.Context, ref string) (*Draft, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	id, err := draftID(ctx, db, ref)
	if err != nil {
		return nil, err
	}
	return loadDraft(ctx, db, id)
}

func loadDraft(ctx context.Context, db *sql.DB, id int64) (*Draft, error) {
	d := &Draft{ID: id}
	var created, updated, saved int64
	if err := db.QueryRowContext(ctx, `SELECT name, why, playlist_id, created_at, updated_at, saved_at FROM drafts WHERE id = ?`, id).
		Scan(&d.Name, &d.Why, &d.PlaylistID, &created, &updated, &saved); err != nil {
		return nil, fmt.Errorf("read draft %d: %w", id, err)
	}
	d.CreatedAt, d.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	d.Saved = d.PlaylistID != "" && saved >= updated
	rows, err := db.QueryContext(ctx, `SELECT dt.track_id, dt.reason, COALESCE(t.title,''), COALESCE(t.artist_name,''),
		COALESCE(t.album,''), COALESCE(t.image_url,''), COALESCE(t.duration_ms,0)
		FROM draft_tracks dt LEFT JOIN tracks t ON t.id = dt.track_id
		WHERE dt.draft_id = ? ORDER BY dt.pos`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d.Tracks = []DraftTrack{}
	for rows.Next() {
		var t DraftTrack
		if err := rows.Scan(&t.ID, &t.Reason, &t.Title, &t.Artist, &t.Album, &t.ImageURL, &t.DurationMS); err != nil {
			return nil, err
		}
		d.Tracks = append(d.Tracks, t)
	}
	return d, rows.Err()
}

// ListDrafts lists every draft, newest first, without their tracks'
// details beyond the count.
func ListDrafts(ctx context.Context) ([]*Draft, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM drafts ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := make([]*Draft, 0, len(ids))
	for _, id := range ids {
		d, err := loadDraft(ctx, db, id)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// DraftAdd adds tracks to the end of a draft. A track already there has
// its reason replaced when a new one is given. What cannot be found is
// listed in Unresolved rather than failing the rest.
func DraftAdd(ctx context.Context, ref string, tracks []DraftInput) (*Draft, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	id, err := draftID(ctx, db, ref)
	if err != nil {
		return nil, err
	}
	var unresolved []string
	changed := false
	for _, in := range tracks {
		q := strings.TrimSpace(in.Query)
		if q == "" {
			continue
		}
		var info *trackInfo
		if tid := strings.TrimPrefix(q, "spotify:track:"); tid != q {
			info, _ = LookupTrack(ctx, tid)
		}
		if info == nil || info.Title == "" {
			info, err = resolveTrack(ctx, q)
			if err != nil {
				unresolved = append(unresolved, q)
				continue
			}
		}
		_ = CacheTrack(ctx, info, -1)
		reason := strings.TrimSpace(in.Reason)
		if _, err := db.ExecContext(ctx, `INSERT INTO draft_tracks (draft_id, pos, track_id, reason)
			VALUES (?, (SELECT COALESCE(MAX(pos), 0) + 1 FROM draft_tracks WHERE draft_id = ?), ?, ?)
			ON CONFLICT(draft_id, track_id) DO UPDATE SET
			  reason = CASE WHEN excluded.reason <> '' THEN excluded.reason ELSE draft_tracks.reason END`,
			id, id, info.TrackID, reason); err != nil {
			return nil, fmt.Errorf("add to draft: %w", err)
		}
		changed = true
	}
	if changed {
		touchDraft(ctx, db, id)
	}
	d, err := loadDraft(ctx, db, id)
	if err != nil {
		return nil, err
	}
	d.Unresolved = unresolved
	return d, nil
}

func touchDraft(ctx context.Context, db *sql.DB, id int64) {
	// One second past the last save at least, so a change in the same
	// second as a save still shows as unsaved.
	_, _ = db.ExecContext(ctx, `UPDATE drafts SET updated_at = MAX(?, saved_at + 1) WHERE id = ?`, time.Now().Unix(), id)
}

// DraftDrop takes a track out of a draft. track is a track id, a
// spotify:track: URI, or words matching one title in the draft.
func DraftDrop(ctx context.Context, ref, track string) (*Draft, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	id, err := draftID(ctx, db, ref)
	if err != nil {
		return nil, err
	}
	d, err := loadDraft(ctx, db, id)
	if err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(track), "spotify:track:"))
	var hit []string
	for _, t := range d.Tracks {
		if strings.ToLower(t.ID) == want {
			hit = []string{t.ID}
			break
		}
		if want != "" && strings.Contains(strings.ToLower(t.Title), want) {
			hit = append(hit, t.ID)
		}
	}
	if len(hit) != 1 {
		return nil, fmt.Errorf("no one track matching %q in draft %q", track, d.Name)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM draft_tracks WHERE draft_id = ? AND track_id = ?`, id, hit[0]); err != nil {
		return nil, err
	}
	touchDraft(ctx, db, id)
	return loadDraft(ctx, db, id)
}

// DraftEdit renames a draft or changes why it exists. An empty value
// leaves that part as it is.
func DraftEdit(ctx context.Context, ref, name, why string) (*Draft, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	id, err := draftID(ctx, db, ref)
	if err != nil {
		return nil, err
	}
	if n := strings.TrimSpace(name); n != "" {
		_, _ = db.ExecContext(ctx, `UPDATE drafts SET name = ? WHERE id = ?`, n, id)
	}
	if w := strings.TrimSpace(why); w != "" {
		_, _ = db.ExecContext(ctx, `UPDATE drafts SET why = ? WHERE id = ?`, w, id)
	}
	touchDraft(ctx, db, id)
	return loadDraft(ctx, db, id)
}

// DeleteDraft removes a draft from spot.db. A playlist it was saved as
// stays in Spotify.
func DeleteDraft(ctx context.Context, ref string) (*Draft, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	id, err := draftID(ctx, db, ref)
	if err != nil {
		return nil, err
	}
	d, err := loadDraft(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM draft_tracks WHERE draft_id = ?`, id); err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM drafts WHERE id = ?`, id); err != nil {
		return nil, err
	}
	return d, nil
}

// SaveDraft writes a draft to Spotify: a new private playlist the first
// time, the same playlist with its tracks replaced after that.
func SaveDraft(ctx context.Context, ref string) (*Draft, error) {
	d, err := GetDraft(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(d.Tracks) == 0 {
		return nil, fmt.Errorf("draft %q has no tracks to save", d.Name)
	}
	c, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]sp.ID, len(d.Tracks))
	for i, t := range d.Tracks {
		ids[i] = sp.ID(t.ID)
	}
	pid := sp.ID(d.PlaylistID)
	if pid != "" {
		// The playlist may have been deleted in Spotify since.
		if _, err := c.GetPlaylist(ctx, pid, sp.Fields("id")); err != nil {
			pid = ""
		}
	}
	first := ids[:min(100, len(ids))]
	if pid == "" {
		pl, err := CreatePlaylist(ctx, d.Name, d.Why, false)
		if err != nil {
			return nil, err
		}
		pid = pl.ID
		if _, err := c.AddTracksToPlaylist(ctx, pid, first...); err != nil {
			return nil, fmt.Errorf("fill playlist %q: %w", d.Name, err)
		}
	} else {
		if err := c.ChangePlaylistName(ctx, pid, d.Name); err != nil {
			return nil, fmt.Errorf("rename playlist: %w", err)
		}
		if d.Why != "" {
			if err := c.ChangePlaylistDescription(ctx, pid, d.Why); err != nil {
				return nil, fmt.Errorf("describe playlist: %w", err)
			}
		}
		if err := c.ReplacePlaylistTracks(ctx, pid, first...); err != nil {
			return nil, fmt.Errorf("update playlist %q: %w", d.Name, err)
		}
	}
	for at := 100; at < len(ids); at += 100 {
		if _, err := c.AddTracksToPlaylist(ctx, pid, ids[at:min(at+100, len(ids))]...); err != nil {
			return nil, fmt.Errorf("fill playlist %q: %w", d.Name, err)
		}
	}
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `UPDATE drafts SET playlist_id = ?, saved_at = MAX(?, updated_at) WHERE id = ?`,
		string(pid), time.Now().Unix(), d.ID); err != nil {
		return nil, err
	}
	logEvent(ctx, EventRow{Kind: "playlist", Source: nullable("draft-save"),
		Payload: marshalPayload(map[string]any{"playlist": d.Name, "tracks": len(ids)})})
	return loadDraft(ctx, db, d.ID)
}

// PlayDraft plays a draft's tracks in a room, saved or not.
func PlayDraft(ctx context.Context, room, ref string) (*PlayResult, error) {
	d, err := GetDraft(ctx, ref)
	if err != nil {
		return nil, err
	}
	if len(d.Tracks) == 0 {
		return nil, fmt.Errorf("draft %q has no tracks to play", d.Name)
	}
	tracks := make([]*trackInfo, len(d.Tracks))
	for i, t := range d.Tracks {
		tracks[i] = &trackInfo{TrackID: t.ID, Title: t.Title, Artist: t.Artist, Album: t.Album, ImageURL: t.ImageURL, DurationMS: t.DurationMS}
		if cached, err := LookupTrack(ctx, t.ID); err == nil && cached != nil {
			tracks[i] = cached
		}
	}
	return PlayTracks(ctx, room, tracks, "draft", d.Name, "draft")
}

// DeletePlaylist removes one of the user's playlists from their library.
// The caller is responsible for having the owner's yes (Guard.DeletePlaylist).
func DeletePlaylist(ctx context.Context, ref string) (string, error) {
	pl, err := resolvePlaylist(ctx, ref)
	if err != nil {
		return "", err
	}
	c, err := getClient(ctx)
	if err != nil {
		return "", err
	}
	if err := c.UnfollowPlaylist(ctx, pl.ID); err != nil {
		return "", fmt.Errorf("delete playlist %q: %w", pl.Name, err)
	}
	if db, err := getDB(ctx); err == nil {
		// A draft saved as it is a draft again, not a saved one.
		_, _ = db.ExecContext(ctx, `UPDATE drafts SET playlist_id = '', saved_at = 0 WHERE playlist_id = ?`, string(pl.ID))
	}
	logEvent(ctx, EventRow{Kind: "playlist", Source: nullable("playlist-delete"),
		Payload: marshalPayload(map[string]any{"playlist": pl.Name})})
	return pl.Name, nil
}
