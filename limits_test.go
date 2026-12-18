package spot

import (
	"os"
	"strings"
	"testing"
	"time"
)

func at(hour, min int) time.Time { return time.Date(2026, 12, 12, hour, min, 0, 0, time.Local) }

func TestQuietHoursOverMidnight(t *testing.T) {
	l := DefaultConfig().Agent
	for _, c := range []struct {
		h, m  int
		quiet bool
	}{{21, 59, false}, {22, 0, true}, {23, 30, true}, {0, 10, true}, {6, 59, true}, {7, 0, false}, {15, 0, false}} {
		if got := l.Quiet(at(c.h, c.m)); got != c.quiet {
			t.Errorf("%02d:%02d quiet = %v, want %v", c.h, c.m, got, c.quiet)
		}
	}
	eq(t, "text", l.QuietText(), "10 PM to 7 AM")
	l.QuietStart, l.QuietEnd = "00:00", "00:00"
	if l.Quiet(at(3, 0)) {
		t.Error("equal start and end means no quiet hours")
	}
}

func TestGuardLimitsTheAgentAndNeverATap(t *testing.T) {
	w := newWorld(t)
	_ = w
	ctx := ctxT(t)
	day, night := at(15, 0), at(23, 0)
	agent := func(interactive bool, now time.Time) *Guard {
		return NewGuard(Caller{Origin: "agent", Interactive: interactive, Now: now}, "volume")
	}
	tap := NewGuard(Caller{Origin: "tap", Now: night}, "volume")

	// Volume: capped by day, never raised at night, always lowered.
	if v, err := agent(true, day).Volume(ctx, "Kitchen", 70, 20); err != nil || v != 40 {
		t.Fatalf("cap: %d %v", v, err)
	}
	if v, err := agent(true, day).Volume(ctx, "Kitchen", 35, 20); err != nil || v != 35 {
		t.Fatalf("under the cap: %d %v", v, err)
	}
	if _, err := agent(true, night).Volume(ctx, "Kitchen", 25, 20); !IsRefusal(err) {
		t.Fatalf("a raise in quiet hours must be refused, got %v", err)
	}
	if v, err := agent(true, night).Volume(ctx, "Kitchen", 10, 20); err != nil || v != 10 {
		t.Fatalf("turning down at night: %d %v", v, err)
	}
	if _, err := agent(true, day).Volume(ctx, "Kitchen", 80, 60); !IsRefusal(err) {
		t.Fatalf("already above the cap: a raise must be refused, got %v", err)
	}
	if v, err := agent(true, day).Volume(ctx, "Kitchen", 50, 60); err != nil || v != 40 {
		t.Fatalf("lowering from above the cap lands on the cap: %d %v", v, err)
	}
	if v, err := tap.Volume(ctx, "Kitchen", 90, 20); err != nil || v != 90 {
		t.Fatalf("a tap is never limited: %d %v", v, err)
	}

	// Starting music: only in a conversation, never in quiet hours.
	if err := agent(false, day).Start(ctx, []string{"Kitchen"}, "play"); !IsRefusal(err) {
		t.Fatalf("the agent must not start music on its own, got %v", err)
	}
	if err := NewGuard(Caller{Origin: "timer", Now: day}, "play").Start(ctx, nil, "play"); !IsRefusal(err) {
		t.Fatalf("a timer must not start music, got %v", err)
	}
	if err := agent(true, day).Start(ctx, []string{"Kitchen"}, "play"); err != nil {
		t.Fatalf("asked for in a conversation by day: %v", err)
	}
	if err := agent(true, night).Start(ctx, []string{"Kitchen"}, "play"); !IsRefusal(err) {
		t.Fatalf("quiet hours: got %v", err)
	}
	if err := tap.Start(ctx, []string{"Kitchen"}, "play"); err != nil {
		t.Fatalf("a tap at night: %v", err)
	}

	// Taking over a room that is playing.
	playing := &Group{Rooms: []Room{{Name: "Den"}}, State: "playing", Track: &TrackView{Title: "Saltbox"}}
	if err := agent(true, day).Takeover(ctx, playing, false); !IsRefusal(err) || !strings.Contains(err.Error(), "Saltbox") {
		t.Fatalf("takeover: got %v", err)
	}
	if err := agent(true, day).Takeover(ctx, playing, true); err != nil {
		t.Fatalf("takeover with replace: %v", err)
	}

	// Deleting a playlist.
	if err := agent(false, day).DeletePlaylist(ctx, "Morning light", "Morning light"); !IsRefusal(err) {
		t.Fatalf("delete outside a conversation: got %v", err)
	}
	if err := agent(true, day).DeletePlaylist(ctx, "Morning light", ""); !IsRefusal(err) {
		t.Fatalf("delete without the name confirmed: got %v", err)
	}
	if err := agent(true, day).DeletePlaylist(ctx, "Morning light", "morning light"); err != nil {
		t.Fatalf("delete with the owner's yes: %v", err)
	}

	// What was capped or refused is on the log; taps are not.
	log, err := RecentActions(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	var capped, refused int
	for _, a := range log {
		if a.Origin == "tap" {
			t.Fatalf("a tap must not be logged: %+v", a)
		}
		switch a.Outcome {
		case "capped":
			capped++
		case "refused":
			refused++
		}
	}
	if capped != 2 || refused != 8 {
		t.Fatalf("log: %d capped, %d refused; %+v", capped, refused, log)
	}
}

func TestConfigFileSetsTheLimitsAndABrokenOneAllowsNothing(t *testing.T) {
	w := newWorld(t)
	_ = w
	ctx := ctxT(t)
	path := os.Getenv("SPOT_CONFIG")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"agent": {"max_volume": 25, "quiet_start": "21:00", "quiet_end": "08:00", "timezone": "America/Los_Angeles", "rooms": ["Kitchen", "Den"]}}`)
	la, _ := time.LoadLocation("America/Los_Angeles")
	day := time.Date(2026, 12, 12, 12, 0, 0, 0, la) // noon where the quiet hours are
	g := NewGuard(Caller{Origin: "agent", Interactive: true, Now: day}, "play")
	if v, err := g.Volume(ctx, "Kitchen", 60, 10); err != nil || v != 25 {
		t.Fatalf("cap from the file: %d %v", v, err)
	}
	if err := g.Start(ctx, []string{"Porch"}, "play"); !IsRefusal(err) || !strings.Contains(err.Error(), "Porch") {
		t.Fatalf("a room not listed: got %v", err)
	}
	if err := g.Start(ctx, []string{"den"}, "play"); err != nil {
		t.Fatalf("a listed room: %v", err)
	}

	write(`{"agent": {"max_volume": 400}}`)
	g = NewGuard(Caller{Origin: "agent", Interactive: true, Now: day}, "play")
	if _, err := g.Volume(ctx, "Kitchen", 10, 20); !IsRefusal(err) {
		t.Fatalf("a broken config must not lift the limits, got %v", err)
	}
	if err := g.Start(ctx, []string{"Kitchen"}, "play"); !IsRefusal(err) {
		t.Fatalf("a broken config must not lift the limits, got %v", err)
	}
	// The owner is not locked out by it.
	if v, err := NewGuard(Caller{Origin: "tap"}, "volume").Volume(ctx, "Kitchen", 55, 20); err != nil || v != 55 {
		t.Fatalf("tap with a broken config: %d %v", v, err)
	}

	// A timezone that does not exist is a broken config too.
	write(`{"agent": {"max_volume": 25, "timezone": "Mars/Olympus"}}`)
	if _, err := LoadConfig(); err == nil {
		t.Fatal("an unknown timezone must break the config")
	}
	g = NewGuard(Caller{Origin: "agent", Interactive: true, Now: at(12, 0)}, "play")
	if err := g.Start(ctx, []string{"Kitchen"}, "play"); !IsRefusal(err) {
		t.Fatalf("a broken timezone must allow the agent nothing: got %v", err)
	}
}

func TestStateRoundTrip(t *testing.T) {
	w := newWorld(t)
	_ = w
	ctx := ctxT(t)
	var got map[string]int
	if found, _, err := LoadState(ctx, "k", &got); err != nil || found {
		t.Fatalf("empty: %v %v", found, err)
	}
	if err := SaveState(ctx, "k", map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if found, _, err := LoadState(ctx, "k", &got); err != nil || !found || got["a"] != 1 {
		t.Fatalf("round trip: %v %v %v", found, err, got)
	}
}
