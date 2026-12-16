package spot

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jefflaplante/spot/spottest"
)

// TestMain keeps every test away from the real world: no real token, no
// real database, no real speakers, no Spotify. A test that needs a
// household or the API builds a fake one with newWorld.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "spot-test-")
	if err != nil {
		panic(err)
	}
	os.Setenv("SPOTIFY_TOKEN_PATH", filepath.Join(dir, "no-token"))
	os.Setenv("SPOT_DB_PATH", filepath.Join(dir, "spot.db"))
	os.Setenv("SPOT_CONFIG", filepath.Join(dir, "no-config.json"))
	os.Setenv("SONOS_HOST", "127.0.0.1:1")              // nothing listens there
	os.Setenv("SPOTIFY_API_URL", "http://127.0.0.1:1/") // nor there
	os.Setenv("SPOTIFY_TOKEN_URL", "http://127.0.0.1:1/token")
	// Nothing may read or write the developer's own ~/.config/spot or
	// ~/.local/share/spot, even a test that clears the three paths above.
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg-config"))
	os.Setenv("XDG_DATA_HOME", filepath.Join(dir, "xdg-data"))
	os.Setenv("SPOTIFY_AUTH_URL", "http://127.0.0.1:1/authorize")
	os.Unsetenv("CONDUIT_PLUGIN_DATA")
	os.Unsetenv("SPOTIFY_REDIRECT_URI")
	settleDelay, confirmWait = 0, 0
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// world is a fake household and a fake Spotify with spot pointed at both.
type world struct {
	clock   *spottest.Clock
	sonos   *spottest.Sonos
	spotify *spottest.Spotify
	dir     string
}

// newWorld starts the fakes with the given rooms, standing at a fixed
// afternoon so quiet hours do not get in the way.
func newWorld(t *testing.T, rooms ...string) *world {
	t.Helper()
	if len(rooms) == 0 {
		rooms = []string{"Kitchen", "Den", "Porch", "Study"}
	}
	w := &world{clock: spottest.NewClock(time.Date(2026, 12, 12, 15, 0, 0, 0, time.Local)), dir: t.TempDir()}
	w.spotify = spottest.NewSpotify(w.clock)
	w.sonos = spottest.NewSonos(w.clock, rooms...)
	w.sonos.TrackLength = w.spotify.TrackLength
	t.Cleanup(func() {
		resetForTest()
		w.sonos.Close()
		w.spotify.Close()
	})

	token := filepath.Join(w.dir, "token.json")
	if err := os.WriteFile(token, []byte(`{"access_token":"fake-access","token_type":"Bearer","refresh_token":"fake-refresh","expiry":"2099-01-01T00:00:00Z"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPOTIFY_TOKEN_PATH", token)
	t.Setenv("SPOT_DB_PATH", filepath.Join(w.dir, "spot.db"))
	t.Setenv("SPOT_CONFIG", filepath.Join(w.dir, "config.json"))
	t.Setenv("SONOS_HOST", w.sonos.AnyHost())
	t.Setenv("SPOTIFY_API_URL", w.spotify.URL()+"/v1/")
	t.Setenv("SPOTIFY_TOKEN_URL", w.spotify.URL()+"/api/token")
	t.Setenv("SPOTIFY_AUTH_URL", w.spotify.URL()+"/authorize")
	t.Setenv("SPOTIFY_ID", "fake-client")
	t.Setenv("SPOTIFY_SECRET", "fake-secret")
	resetForTest()
	return w
}

// resetForTest drops the cached client, database and file places so the
// next call reads the environment again.
func resetForTest() {
	homeOnce = sync.Once{}
	homeFiles = Files{}
	clientOnce = sync.Once{}
	cachedClient, cachedErr = nil, nil
	if dbConn != nil {
		_ = dbConn.Close()
	}
	dbOnce = sync.Once{}
	dbConn, dbErr = nil, nil
}

// tracks returns n catalog track ids starting at from.
func (w *world) tracks(from, n int) []string {
	return w.spotify.TrackIDs()[from : from+n]
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflectEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}
