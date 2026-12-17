package spot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

// Plugin calls are separate processes that overlap. These tests stand in
// for that with goroutines and with two states built from one stale read.

// freshStore gives a test its own empty database and config file.
func freshStore(t *testing.T) context.Context {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SPOT_DB_PATH", dir+"/spot.db")
	t.Setenv("SPOT_CONFIG", dir+"/config.json")
	resetForTest()
	t.Cleanup(resetForTest)
	return context.Background()
}

func TestUpdateStateLosesNothing(t *testing.T) {
	ctx := freshStore(t)
	key := "test.counter." + t.Name()
	const writers, each = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				var n struct{ N int }
				if err := UpdateState(ctx, key, &n, func(bool) error { n.N++; return nil }); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var n struct{ N int }
	if found, _, err := LoadState(ctx, key, &n); err != nil || !found || n.N != writers*each {
		t.Fatalf("got %d of %d updates (found=%v, err=%v)", n.N, writers*each, found, err)
	}
}

func TestUpdateStateSavesNothingOnError(t *testing.T) {
	ctx := freshStore(t)
	key := "test.keep." + t.Name()
	if err := SaveState(ctx, key, map[string]int{"n": 1}); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop")
	var v map[string]int
	if err := UpdateState(ctx, key, &v, func(bool) error { v["n"] = 2; return stop }); !errors.Is(err, stop) {
		t.Fatalf("want the change's error, got %v", err)
	}
	var got map[string]int
	if _, _, err := LoadState(ctx, key, &got); err != nil || got["n"] != 1 {
		t.Fatalf("a failed change was saved: %v %v", got, err)
	}
	// And the write lock is free again.
	if err := UpdateState(ctx, key, &v, func(bool) error { v["n"] = 3; return nil }); err != nil {
		t.Fatal(err)
	}
}

// Two searches that both began before either was saved: both queries stay
// in the list of recent searches.
func TestOverlappingSearchesBothKept(t *testing.T) {
	ctx := freshStore(t)
	if err := SaveState(ctx, findKey, findState{Query: "oats", Searches: []string{"oats"}}); err != nil {
		t.Fatal(err)
	}
	first := &findState{Query: "barley", At: time.Now()}
	second := &findState{Query: "rye", At: time.Now()}
	if err := saveFind(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := saveFind(ctx, second); err != nil {
		t.Fatal(err)
	}
	got := loadFind(ctx)
	if want := []string{"rye", "barley", "oats"}; fmt.Sprint(got.Searches) != fmt.Sprint(want) || got.Query != "rye" {
		t.Fatalf("searches %v (query %q), want %v", got.Searches, got.Query, want)
	}
	// Clearing keeps the list and drops the results.
	if err := saveFind(ctx, &findState{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := loadFind(ctx); got.Query != "" || len(got.Searches) != 3 {
		t.Fatalf("after clearing: %+v", got)
	}
}

// A reading of the rooms that finishes after a later one does not replace
// it.
func TestOlderReadingDoesNotReplaceNewer(t *testing.T) {
	ctx := freshStore(t)
	base := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	older := &PluginState{Household: &Household{ReadAt: base}, Focus: "Den"}
	newer := &PluginState{Household: &Household{ReadAt: base.Add(3 * time.Second)}, Focus: "Kitchen",
		Playlists: []string{"Morning"}, PlaylistsAt: base.Add(3 * time.Second)}
	if _, err := saveRefreshed(ctx, newer); err != nil {
		t.Fatal(err)
	}
	kept, err := saveRefreshed(ctx, older)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Focus != "Kitchen" || loadPluginState(ctx).Focus != "Kitchen" {
		t.Fatalf("the older reading replaced the newer one: kept %q, stored %q", kept.Focus, loadPluginState(ctx).Focus)
	}
	// A later reading that did not read the playlists keeps the later list.
	latest := &PluginState{Household: &Household{ReadAt: base.Add(9 * time.Second)}, Focus: "Porch", PlaylistsAt: base}
	if _, err := saveRefreshed(ctx, latest); err != nil {
		t.Fatal(err)
	}
	if st := loadPluginState(ctx); st.Focus != "Porch" || len(st.Playlists) != 1 {
		t.Fatalf("stored %q with playlists %v", st.Focus, st.Playlists)
	}
}

// A shelf build that fails notes the failure on the shelf stored now, and
// keeps a shelf another process saved while it was building.
func TestShelfStepsKeepALaterShelf(t *testing.T) {
	ctx := freshStore(t)
	now := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	later := shelfState{Six: []Pick{{Name: "Harvest"}}, BuiltAt: now.Add(time.Minute)}
	if err := SaveState(ctx, shelfKey, later); err != nil {
		t.Fatal(err)
	}
	// Nothing answers for Spotify here, so the build fails.
	if err := rebuildShelf(ctx, now); err == nil {
		t.Fatal("the build should have failed with no Spotify")
	}
	got := loadShelf(ctx)
	if len(got.Six) != 1 || got.Six[0].Name != "Harvest" || got.Error == "" || !got.TriedAt.Equal(now) {
		t.Fatalf("stored shelf: %+v", got)
	}
}

func TestSetDefaultRoomKeepsEveryWrite(t *testing.T) {
	freshStore(t)
	path := os.Getenv("SPOT_CONFIG")
	if err := os.WriteFile(path, []byte(`{"agent":{"max_volume":40}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := SetDefaultRoom(fmt.Sprintf("Room %d", i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("the config file is not whole: %v\n%s", err, raw)
	}
	if doc["agent"] == nil || doc["default_room"] == nil {
		t.Fatalf("a key was lost: %s", raw)
	}
}
