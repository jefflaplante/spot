package spot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	// The zone database, built in: the agent's timezone must load on a
	// host without /usr/share/zoneinfo (a minimal container), or the
	// config breaks and the agent is allowed nothing.
	_ "time/tzdata"
)

// Limits: what the agent may do with the speakers. They live in spot's
// config file and are enforced here, in the binary, whatever the agent's
// instructions say. A person's own taps and commands are never limited.
//
// The rules, for a call the agent or a timer makes:
//   - Volume is capped at max_volume.
//   - In quiet hours nothing gets louder and nothing starts playing.
//   - Playback starts only in a turn where the owner is there to say yes
//     (an interactive turn); never from a timer or the agent's own idea.
//   - Only the rooms listed may be played in (none listed: every room).
//   - A room that is already playing is not taken over without replace.
//   - A playlist is deleted only in an interactive turn that names it.
//
// Pausing, skipping, turning down, queueing and curating are always fine.

// Config is spot's config file.
type Config struct {
	Agent AgentLimits `json:"agent"`
	// DefaultRoom is where music starts when no room is named and
	// nothing is playing.
	DefaultRoom string `json:"default_room,omitempty"`
	// AgentName is what the tiles call the agent; "The agent" when empty.
	AgentName string `json:"agent_name,omitempty"`
}

// AgentLimits bound the agent.
type AgentLimits struct {
	MaxVolume  int    `json:"max_volume"`  // 0 to 100
	QuietStart string `json:"quiet_start"` // "22:00", in TimeZone when set, else the host's clock; equal to quiet_end for no quiet hours
	QuietEnd   string `json:"quiet_end"`
	// TimeZone is the IANA zone the quiet hours live in, like
	// "America/Los_Angeles". Empty means the host's clock. Set it when the
	// host runs in UTC on purpose: quiet hours are wall-clock times where
	// the people are, not where the server is.
	TimeZone string   `json:"timezone,omitempty"`
	Rooms    []string `json:"rooms"` // rooms the agent may play in; empty for all
}

// DefaultConfig is what holds without a config file.
func DefaultConfig() Config {
	return Config{Agent: AgentLimits{MaxVolume: 40, QuietStart: "22:00", QuietEnd: "07:00"}}
}

// LoadConfig reads the config file. A missing file gives the defaults. A
// file that cannot be read or is not valid is an error, and the caller
// must then treat the agent as allowed nothing: a typo must not lift the
// limits.
func LoadConfig() (Config, error) {
	cfg := DefaultConfig()
	raw, err := os.ReadFile(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read %s: %w", configPath(), err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return DefaultConfig(), fmt.Errorf("%s: %w", configPath(), err)
	}
	if err := cfg.Agent.validate(); err != nil {
		return DefaultConfig(), fmt.Errorf("%s: %w", configPath(), err)
	}
	return cfg, nil
}

func (l AgentLimits) validate() error {
	if l.MaxVolume < 0 || l.MaxVolume > 100 {
		return fmt.Errorf("agent.max_volume must be 0 to 100, got %d", l.MaxVolume)
	}
	if _, err := clockMinutes(l.QuietStart); err != nil {
		return fmt.Errorf("agent.quiet_start: %w", err)
	}
	if _, err := clockMinutes(l.QuietEnd); err != nil {
		return fmt.Errorf("agent.quiet_end: %w", err)
	}
	if l.TimeZone != "" {
		if _, err := time.LoadLocation(l.TimeZone); err != nil {
			return fmt.Errorf("agent.timezone: %w", err)
		}
	}
	return nil
}

// clockMinutes parses "22:00" into minutes after midnight.
func clockMinutes(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not a time like 22:00", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// location is the zone the quiet hours are judged in: the configured
// TimeZone when it loads, else the host's clock. A zone that does not
// load falls back to the host's clock too; validate refuses one at load,
// so the guard never runs with it.
func (l AgentLimits) location() *time.Location {
	if l.TimeZone == "" {
		return time.Local
	}
	if loc, err := time.LoadLocation(l.TimeZone); err == nil {
		return loc
	}
	return time.Local
}

// Quiet reports whether now falls in the quiet hours, judged in the
// configured timezone when there is one, else the host's clock.
func (l AgentLimits) Quiet(now time.Time) bool {
	start, err1 := clockMinutes(l.QuietStart)
	end, err2 := clockMinutes(l.QuietEnd)
	if err1 != nil || err2 != nil || start == end {
		return false
	}
	t := now.In(l.location())
	m := t.Hour()*60 + t.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end // over midnight
}

// QuietText is the quiet hours as a person reads them, "" for none.
func (l AgentLimits) QuietText() string {
	start, err1 := time.Parse("15:04", l.QuietStart)
	end, err2 := time.Parse("15:04", l.QuietEnd)
	if err1 != nil || err2 != nil || l.QuietStart == l.QuietEnd {
		return ""
	}
	f := func(t time.Time) string {
		if t.Minute() == 0 {
			return t.Format("3 PM")
		}
		return t.Format("3:04 PM")
	}
	return f(start) + " to " + f(end)
}

// Caller is who makes a call, as the plugin host reports it.
type Caller struct {
	// Origin is agent, tap, cli, device or timer.
	Origin string
	// Interactive is true in a turn where the owner is there to answer.
	Interactive bool
	// Now is the time to judge quiet hours by; zero means the clock.
	Now time.Time
}

// Limited reports whether the limits bind this caller. They bind the
// agent and the timer, and any origin not known to be a person's own
// hand.
func (c Caller) Limited() bool {
	switch c.Origin {
	case "tap", "cli", "device":
		return false
	}
	return true
}

func (c Caller) now() time.Time {
	if c.Now.IsZero() {
		return time.Now()
	}
	return c.Now
}

// Refusal is a call the limits turned down. Its text is written for the
// agent to pass on.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

// IsRefusal reports whether err is a limit refusing the call.
func IsRefusal(err error) bool {
	var r *Refusal
	return errors.As(err, &r)
}

// Guard applies the limits to one call.
type Guard struct {
	Caller Caller
	Limits AgentLimits
	Tool   string // the tool or command, for the log
	// broken is set when the config file could not be read: the agent
	// is then refused everything the limits cover.
	broken error
}

// NewGuard reads the config and returns the guard for a call.
func NewGuard(c Caller, tool string) *Guard {
	cfg, err := LoadConfig()
	return &Guard{Caller: c, Limits: cfg.Agent, Tool: tool, broken: err}
}

func (g *Guard) refuse(ctx context.Context, reason string) error {
	logAction(ctx, g.Caller.Origin, g.Tool, "refused", reason)
	return &Refusal{Reason: reason}
}

func (g *Guard) configError(ctx context.Context) error {
	return g.refuse(ctx, "spot's config file cannot be read, so the agent's limits are unknown and this is not allowed: "+g.broken.Error())
}

// Note records something the agent did that the limits allowed, so the
// owner can see it. A person's own calls are not recorded.
func (g *Guard) Note(ctx context.Context, detail string) {
	if g.Caller.Limited() {
		logAction(ctx, g.Caller.Origin, g.Tool, "done", detail)
	}
}

// Volume returns the level to set when the caller asks for want in a
// place now at current: want itself, or the cap. It refuses a raise in
// quiet hours.
func (g *Guard) Volume(ctx context.Context, where string, want, current int) (int, error) {
	want = clampInt(want, 0, 100)
	if !g.Caller.Limited() {
		return want, nil
	}
	if g.broken != nil {
		return 0, g.configError(ctx)
	}
	if want > current && g.Limits.Quiet(g.Caller.now()) {
		return 0, g.refuse(ctx, fmt.Sprintf("It is quiet hours (%s): the volume in %s stays at %d. It can be turned down, not up.",
			g.Limits.QuietText(), where, current))
	}
	if want > g.Limits.MaxVolume {
		if current >= g.Limits.MaxVolume && want >= current {
			return 0, g.refuse(ctx, fmt.Sprintf("%s is at %d, already at or above the agent's limit of %d; it is not turned up further.",
				where, current, g.Limits.MaxVolume))
		}
		logAction(ctx, g.Caller.Origin, g.Tool, "capped",
			fmt.Sprintf("volume in %s asked %d, set %d", where, want, g.Limits.MaxVolume))
		return g.Limits.MaxVolume, nil
	}
	return want, nil
}

// Start checks that the caller may start music playing in rooms. what
// names the thing for the refusal ("play", "add Kitchen").
func (g *Guard) Start(ctx context.Context, rooms []string, what string) error {
	if !g.Caller.Limited() {
		return nil
	}
	if g.broken != nil {
		return g.configError(ctx)
	}
	if !g.Caller.Interactive {
		return g.refuse(ctx, "Music only starts when the owner asks for it in a conversation: "+what+" was not done. Offer it and wait for a yes.")
	}
	if g.Limits.Quiet(g.Caller.now()) {
		return g.refuse(ctx, fmt.Sprintf("It is quiet hours (%s): %s was not done. The owner can start it with a tap.", g.Limits.QuietText(), what))
	}
	for _, r := range rooms {
		if !g.roomAllowed(r) {
			return g.refuse(ctx, fmt.Sprintf("%s is not a room the agent may play in (allowed: %s).", r, strings.Join(g.Limits.Rooms, ", ")))
		}
	}
	return nil
}

func (g *Guard) roomAllowed(room string) bool {
	if len(g.Limits.Rooms) == 0 {
		return true
	}
	for _, r := range g.Limits.Rooms {
		if strings.EqualFold(r, room) {
			return true
		}
	}
	return false
}

// Takeover checks that the caller may replace what a group is playing.
func (g *Guard) Takeover(ctx context.Context, group *Group, replace bool) error {
	if !g.Caller.Limited() || replace || group == nil || group.State != "playing" {
		return nil
	}
	what := "something"
	if group.Track != nil && group.Track.Title != "" {
		what = group.Track.Title
		if group.Track.Artist != "" {
			what += " by " + group.Track.Artist
		}
	}
	return g.refuse(ctx, fmt.Sprintf("%s is already playing %s. Ask before replacing it, then call again with replace set.",
		strings.Join(group.RoomNames(), ", "), what))
}

// Unmute checks that the caller may unmute a room.
func (g *Guard) Unmute(ctx context.Context, room string) error {
	if !g.Caller.Limited() {
		return nil
	}
	if g.broken != nil {
		return g.configError(ctx)
	}
	if g.Limits.Quiet(g.Caller.now()) {
		return g.refuse(ctx, fmt.Sprintf("It is quiet hours (%s): %s stays muted.", g.Limits.QuietText(), room))
	}
	return nil
}

// DeletePlaylist checks that the caller may delete the playlist named
// name. confirm is the name the caller repeats to show which playlist the
// owner agreed to delete.
func (g *Guard) DeletePlaylist(ctx context.Context, name, confirm string) error {
	if !g.Caller.Limited() {
		return nil
	}
	if !g.Caller.Interactive {
		return g.refuse(ctx, fmt.Sprintf("Deleting a playlist needs the owner's yes in a conversation: %q was not deleted.", name))
	}
	if !strings.EqualFold(strings.TrimSpace(confirm), strings.TrimSpace(name)) {
		return g.refuse(ctx, fmt.Sprintf("To delete %q, ask the owner, and when they say yes call again with confirm set to the playlist's exact name.", name))
	}
	return nil
}

// Action is one line of the log of what the agent did or was refused.
type Action struct {
	At      time.Time `json:"at"`
	Origin  string    `json:"origin"`
	Tool    string    `json:"tool"`
	Outcome string    `json:"outcome"` // done, capped, refused
	Detail  string    `json:"detail"`
}

// logAction is best-effort, like the event log.
func logAction(ctx context.Context, origin, tool, outcome, detail string) {
	db, err := getDB(ctx)
	if err != nil {
		return
	}
	_, _ = db.ExecContext(ctx, `INSERT INTO agent_actions (at, origin, tool, outcome, detail) VALUES (?, ?, ?, ?, ?)`,
		time.Now().Unix(), origin, tool, outcome, detail)
}

// RecentActions returns the newest n lines of the log, newest first.
func RecentActions(ctx context.Context, n int) ([]Action, error) {
	db, err := getDB(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT at, origin, tool, outcome, detail FROM agent_actions ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		var a Action
		var at int64
		if err := rows.Scan(&at, &a.Origin, &a.Tool, &a.Outcome, &a.Detail); err != nil {
			return nil, err
		}
		a.At = time.Unix(at, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveState keeps a value under a key for a later process to read: the
// views draw from what the last tick saw instead of asking the speakers.
func SaveState(ctx context.Context, key string, v any) error {
	db, err := getDB(ctx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO state (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, string(raw), time.Now().Unix())
	return local(err)
}

// UpdateState changes the value under a key in one step: it reads the
// value into v (found is false when there is none, and v is then as the
// caller left it), runs change, and saves v, all inside one write
// transaction. Plugin calls are separate processes that overlap (a tap
// beside the timer), so a change that starts from what is stored goes
// through here: a load and a save apart would drop whatever another
// process saved in between.
//
// change must be quick: every other writer waits for it. Do the slow work
// (asking the speakers, a search) first, then fold its result into what is
// stored now. An error from change saves nothing.
func UpdateState(ctx context.Context, key string, v any, change func(found bool) error) error {
	db, err := getDB(ctx)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return local(err)
	}
	defer conn.Close()
	// IMMEDIATE takes the write lock now, so no other process can write
	// between the read and the save; it waits for one that holds it.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return local(err)
	}
	done := false
	defer func() {
		if !done {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()
	var raw string
	found := true
	switch err := conn.QueryRowContext(ctx, `SELECT value FROM state WHERE key = ?`, key).Scan(&raw); {
	case errors.Is(err, sql.ErrNoRows):
		found = false
	case err != nil:
		return local(err)
	default:
		// A value that cannot be read is treated as none, as LoadState's
		// callers treat it.
		if json.Unmarshal([]byte(raw), v) != nil {
			found = false
		}
	}
	if err := change(found); err != nil {
		return err
	}
	out, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO state (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, string(out), time.Now().Unix()); err != nil {
		return local(err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return local(err)
	}
	done = true
	return nil
}

// LoadState reads a value saved under a key. found is false when there
// is none.
func LoadState(ctx context.Context, key string, v any) (found bool, savedAt time.Time, err error) {
	db, err := getDB(ctx)
	if err != nil {
		return false, time.Time{}, err
	}
	var raw string
	var at int64
	err = db.QueryRowContext(ctx, `SELECT value, updated_at FROM state WHERE key = ?`, key).Scan(&raw, &at)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return false, time.Time{}, nil
		}
		return false, time.Time{}, err
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return false, time.Time{}, err
	}
	return true, time.Unix(at, 0), nil
}
