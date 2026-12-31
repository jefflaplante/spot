package spot

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"

	"github.com/jefflaplante/spot/spottest"
)

// home is a household: the owner's spot and members' own ones, one set of
// speakers, and a Spotify account each.
type home struct {
	*world
	house    string
	accounts map[string]*spottest.Spotify
	dirs     map[string]string
}

func newHome(t *testing.T) *home {
	t.Helper()
	h := &home{world: newWorld(t), accounts: map[string]*spottest.Spotify{}, dirs: map[string]string{}}
	setNow(t, at(15, 0))
	h.house = filepath.Join(t.TempDir(), "house")
	for _, who := range []string{"m_alice", "m_bob"} {
		s := spottest.NewSpotify(h.clock)
		t.Cleanup(s.Close)
		h.accounts[who], h.dirs[who] = s, t.TempDir()
	}
	h.as(t, "")
	t.Setenv(houseDirEnv, h.house)
	return h
}

// as makes the next calls those of one person's spot. The owner's own
// variables stay set, as if they had leaked: a member's spot must not
// look at them.
func (h *home) as(t *testing.T, who string) {
	t.Helper()
	api := h.spotify
	if who != "" {
		api = h.accounts[who]
	}
	t.Setenv(protocol.EnvMember, who)
	t.Setenv(protocol.EnvDataDir, h.dirs[who])
	t.Setenv("SPOTIFY_API_URL", api.URL()+"/v1/")
	t.Setenv("SPOTIFY_TOKEN_URL", api.URL()+"/api/token")
	t.Setenv("SPOTIFY_AUTH_URL", api.URL()+"/authorize")
	resetForTest()
}

func signin(t *testing.T, text string) (string, string) {
	t.Helper()
	res := call(t, signInTool, "cli", true, map[string]any{"text": text})
	return res.Content, res.Error
}

// follow opens a sign-in link as a browser does and gives the address of
// the page that does not load.
func follow(t *testing.T, answer string) string {
	t.Helper()
	i := strings.Index(answer, "http")
	if i < 0 {
		t.Fatalf("no link in %q", answer)
	}
	link := strings.Fields(answer[i:])[0]
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := c.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.Header.Get("Location")
}

func (h *home) signIn(t *testing.T, who string) {
	t.Helper()
	h.as(t, who)
	begun, bad := signin(t, "")
	if bad != "" {
		t.Fatal(bad)
	}
	if done, bad := signin(t, follow(t, begun)); bad != "" || !strings.Contains(done, "Signed in to Spotify as") {
		t.Fatalf("finish: %q %q", done, bad)
	}
}

// ready signs a member in and gives the speakers their number.
func (h *home) ready(t *testing.T, who string, number int) {
	t.Helper()
	h.as(t, "")
	tick(t) // the owner's spot notes that it knows of the others
	h.signIn(t, who)
	if err := changeAccounts(func(a *accounts) error { a.People[who] = number; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestAMemberKeepsToTheirOwnDirectory(t *testing.T) {
	h := newHome(t)
	h.as(t, "m_alice")
	f := Paths()
	for _, p := range []string{f.Token.Path, f.Config.Path, f.DB.Path, ConfigDir(), DataDir()} {
		if !strings.HasPrefix(p, h.dirs["m_alice"]) {
			t.Fatalf("a member's file is at %s", p)
		}
	}
	// Signed out although the owner's token is right there in the
	// environment, and told what to send, with no path on the server.
	res := call(t, "find", "agent", true, map[string]any{"q": "night"})
	mustRefuse(t, res, signInCommand)
	if strings.Contains(res.Error, "/token") || strings.Contains(res.Error, "spot auth") {
		t.Fatalf("a member was told about the server: %s", res.Error)
	}
	if v := viewRich(t, "now", nil); !strings.Contains(v, signInCommand) {
		t.Fatalf("the tile does not say how to sign in: %s", v)
	}
	// Without a directory there is no place at all, not the owner's.
	t.Setenv(protocol.EnvDataDir, "")
	resetForTest()
	if p := Paths().Token.Path; !strings.HasPrefix(p, os.DevNull) {
		t.Fatalf("a member without a directory reads %s", p)
	}
}

func TestSignInFromTheChat(t *testing.T) {
	h := newHome(t)
	h.as(t, "m_alice")
	begun, _ := signin(t, "")
	if !strings.Contains(begun, "code_challenge=") || !strings.Contains(begun, "Only you can finish") {
		t.Fatalf("begin: %s", begun)
	}
	back := follow(t, begun)

	// Bob cannot finish what Alice began, nor she with another state.
	h.as(t, "m_bob")
	if _, bad := signin(t, back); !strings.Contains(bad, "to begin again") {
		t.Fatalf("somebody else's answer: %q", bad)
	}
	h.as(t, "m_alice")
	if _, bad := signin(t, strings.Replace(back, "state=", "state=x", 1)); !strings.Contains(bad, "to begin again") {
		t.Fatalf("another state: %q", bad)
	}
	setNow(t, at(15, 11))
	if _, bad := signin(t, back); !strings.Contains(bad, "10 minutes") {
		t.Fatalf("too late: %q", bad)
	}
	setNow(t, at(15, 5))
	if _, bad := signin(t, back); bad != "" {
		t.Fatal(bad)
	}
	if _, bad := signin(t, back); bad == "" {
		t.Fatal("the same answer worked twice")
	}
	info, err := os.Stat(filepath.Join(h.dirs["m_alice"], tokenFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("token: %v %v", info, err)
	}
	mustOK(t, call(t, "find", "agent", true, map[string]any{"q": "night"}))

	// A refusal on Spotify's page, and the owner's spot has no such thing.
	h.as(t, "m_bob")
	h.accounts["m_bob"].DenyAuthorize = true
	begun, _ = signin(t, "")
	if _, bad := signin(t, follow(t, begun)); !strings.Contains(bad, "not given permission") {
		t.Fatalf("denied: %q", bad)
	}
	h.as(t, "")
	if _, bad := signin(t, ""); !strings.Contains(bad, "spot auth") {
		t.Fatalf("the owner's: %q", bad)
	}
	// Never by the agent or a tap.
	for _, origin := range []string{"agent", "tap", "device"} {
		if res := call(t, signInTool, origin, true, map[string]any{}); res.OK {
			t.Fatalf("%s reached the sign-in", origin)
		}
	}
}

func TestTheSpeakersLearnAnAccount(t *testing.T) {
	h := newHome(t)
	h.signIn(t, "m_alice")
	// Until the owner's spot has noted itself nobody plays in a room.
	if _, bad := signin(t, "speakers"); !strings.Contains(bad, "not set up") {
		t.Fatalf("no owner: %q", bad)
	}
	h.as(t, "")
	tick(t)
	h.as(t, "m_alice")
	mustRefuse(t, call(t, "play", "tap", true, map[string]any{"room": "Kitchen", "what": "mix"}), "speakers")

	said, bad := signin(t, "speakers")
	if bad != "" {
		t.Fatal(bad)
	}
	var p pendingSpeakers
	if !takePending(speakersFile, &p, false) || !strings.Contains(said, p.Title) {
		t.Fatalf("no song named: %s", said)
	}
	other := h.tracks(0, 1)
	if other[0] == p.Track {
		other = h.tracks(1, 1)
	}
	h.sonos.StartAs(3, "Den", other...)
	if _, bad = signin(t, "speakers Den"); !strings.Contains(bad, "is not playing") {
		t.Fatalf("another song: %q", bad)
	}
	h.sonos.StartAs(1, "Den", p.Track)
	if _, bad = signin(t, "speakers Den"); !strings.Contains(bad, "already somebody else's") {
		t.Fatalf("the owner's account: %q", bad)
	}
	h.sonos.StartAs(3, "Den", p.Track)
	if _, bad = signin(t, "speakers Den"); bad != "" {
		t.Fatal(bad)
	}
	raw, _ := os.ReadFile(filepath.Join(h.house, accountsFile))
	if strings.Contains(string(raw), p.Track) || !strings.Contains(string(raw), `"m_alice": 3`) {
		t.Fatalf("the shared file: %s", raw)
	}
}

// everything is all a person's spot can say: each tile and sheet, the
// agent's answers, and its database file.
func everything(t *testing.T, h *home, who string) string {
	t.Helper()
	h.as(t, who)
	tick(t)
	var b strings.Builder
	for _, v := range NewPlugin(ctxT(t)).Views {
		args := []map[string]any{nil}
		if v.Sheet {
			args = sheetArgs[v.Name]
		}
		for _, a := range args {
			b.WriteString(viewRich(t, v.Name, a))
			b.WriteString(viewCompact(t, v.Name, a))
		}
	}
	for tool, args := range map[string]map[string]any{"now": nil, "history": nil, "stats": nil,
		"queue": {"action": "show", "room": "Kitchen"}} {
		res := call(t, tool, "agent", true, args)
		b.WriteString(res.Content + res.Error)
		raw, _ := json.Marshal(res.Data)
		b.Write(raw)
	}
	rows, err := History(context.Background(), HistoryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rows)
	b.Write(raw)
	path := Paths().DB.Path
	resetForTest()
	for _, f := range []string{path, path + "-wal"} {
		raw, _ := os.ReadFile(f)
		b.Write(raw)
	}
	return b.String()
}

func TestNobodySeesWhatSomebodyElsePlays(t *testing.T) {
	h := newHome(t)
	h.ready(t, "m_alice", 2)
	h.ready(t, "m_bob", 3)
	numbers := map[string]int{"": 1, "m_alice": 2, "m_bob": 3}
	// The fakes share one catalog, so tracks are used that nobody's own
	// lists name.
	before := ""
	for who := range numbers {
		before += everything(t, h, who)
	}
	var ids []string
	for _, id := range h.spotify.TrackIDs() {
		tr := h.spotify.Track(id)
		if len(ids) < 4 && !strings.Contains(before, id) && !strings.Contains(before, "spotify:album:"+tr.AlbumID) && !strings.Contains(before, tr.Name) {
			ids = append(ids, id)
		}
	}
	if len(ids) < 4 {
		t.Fatalf("only %d tracks nobody has", len(ids))
	}
	// The check itself works: whoever plays them does see them.
	h.sonos.StartAs(2, "Kitchen", ids[3])
	if said := everything(t, h, "m_alice"); !strings.Contains(said, ids[3]) {
		t.Fatal("alice does not see her own music")
	}
	ids = ids[:3]
	for player, n := range numbers {
		h.sonos.StartAs(n, "Kitchen", ids...)
		h.clock.Advance(40 * time.Second)
		for who := range numbers {
			if who == player {
				continue
			}
			said := everything(t, h, who)
			if !strings.Contains(said, otherName) {
				t.Errorf("%q is not told that somebody's music plays", who)
			}
			for _, id := range ids {
				if strings.Contains(said, id) || strings.Contains(said, "spotify:album:"+h.spotify.Track(id).AlbumID) || strings.Contains(said, h.spotify.Track(id).Name) {
					t.Errorf("%q can see track %s that %q plays", who, id, player)
				}
			}
		}
	}
}

func TestTakingOverIsAsked(t *testing.T) {
	h := newHome(t)
	h.ready(t, "m_alice", 2)
	h.as(t, "")
	h.sonos.Start("Kitchen", h.tracks(0, 3)...)
	tick(t)

	h.as(t, "m_alice")
	tick(t)
	play := map[string]any{"room": "Kitchen", "playlist": h.accounts["m_alice"].Playlists()[0].Name}
	for tool, args := range map[string]map[string]any{
		"play":       play,
		"transport":  {"action": "next", "room": "Kitchen"},
		"rooms_set":  {"from": "Kitchen", "toggle": "Den"},
		"rooms_move": {"to": []string{"Kitchen"}, "from": "Den"},
	} {
		mustRefuse(t, call(t, tool, "agent", true, args), "take_over")
		mustRefuse(t, call(t, tool, "tap", true, args), "take_over")
	}
	for _, args := range []map[string]any{{"action": "show"}, {"action": "remove", "position": 2}, {"action": "add", "uri": "spotify:track:" + h.tracks(5, 1)[0]}} {
		args["room"] = "Kitchen"
		mustRefuse(t, call(t, "queue", "agent", true, args), "someone else's")
	}
	eq(t, "the owner's queue is whole", h.sonos.Queue("Kitchen"), h.tracks(0, 3))

	// The tile asks before it does it.
	v := viewRich(t, "rooms_sheet", map[string]any{"mode": "group"})
	if !strings.Contains(v, `"confirm":"Kitchen: someone else's music is playing. Take over?"`) && !strings.Contains(v, `Take over?`) {
		t.Fatalf("no question on the sheet: %s", v)
	}

	// Pausing and the volume need no asking.
	mustOK(t, call(t, "volume", "tap", true, map[string]any{"room": "Kitchen", "level": 12}))

	play["take_over"] = true
	mustOK(t, call(t, "play", "agent", true, play))
	for _, n := range h.sonos.Accounts("Kitchen") {
		if n != 2 {
			t.Fatalf("a member's music plays as account %d", n)
		}
	}
	if len(h.sonos.Accounts("Kitchen")) == 0 {
		t.Fatal("nothing was queued")
	}
	// It is hers now: seen by her, and the owner is asked in turn.
	if v := viewRich(t, "now", nil); strings.Contains(v, otherName) {
		t.Fatalf("her own music is not hers: %s", v)
	}
	h.as(t, "")
	tick(t)
	mustRefuse(t, call(t, "play", "tap", true, map[string]any{"room": "Kitchen", "what": "mix"}), "take_over")
	mustOK(t, call(t, "transport", "tap", true, map[string]any{"room": "Kitchen", "action": "pause"}))
	mustOK(t, call(t, "play", "tap", true, map[string]any{"room": "Kitchen", "what": "mix"}))
	for _, n := range h.sonos.Accounts("Kitchen") {
		if n != 1 {
			t.Fatalf("the owner's music plays as account %d", n)
		}
	}
}

// A room driven by the Spotify app names no account: it is whose app it
// is.
func TestARoomDrivenByTheSpotifyApp(t *testing.T) {
	h := newHome(t)
	h.ready(t, "m_alice", 2)
	alice := h.accounts["m_alice"]
	ids := alice.TrackIDs()[7:9]
	alice.AddDevice(spottest.Device{ID: "den", Name: "Den", Type: "Speaker", Volume: 30})
	alice.PlayOn("Den", ids...)
	h.sonos.PlayConnect("Den", alice)
	title := alice.Track(ids[0]).Name

	h.as(t, "m_alice")
	if a := mustOK(t, call(t, "now", "agent", true, nil)); !strings.Contains(a.Content, title) {
		t.Fatalf("her own app: %s", a.Content)
	}
	for _, who := range []string{"", "m_bob"} {
		h.as(t, who)
		if a := mustOK(t, call(t, "now", "agent", true, nil)); strings.Contains(a.Content, title) || !strings.Contains(a.Content, "someone else") {
			t.Fatalf("%q sees: %s", who, a.Content)
		}
	}
}

// A member's assistant is not told about "the owner", and the manifest a
// member's instance gives is sound.
func TestAMembersManifest(t *testing.T) {
	h := newHome(t)
	h.as(t, "m_alice")
	p := NewPlugin(ctxT(t))
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	m := p.Manifest()
	raw, _ := json.Marshal(m)
	if s := strings.ToLower(string(raw)); strings.Contains(s, "owner") {
		i := strings.Index(s, "owner")
		t.Fatalf("a member's manifest speaks of the owner: …%s…", s[max(0, i-80):min(len(s), i+80)])
	}
	if m.SignIn != signInTool {
		t.Fatalf("sign_in: %q", m.SignIn)
	}
	for _, v := range m.Views {
		if !v.Personal {
			t.Errorf("view %s is not marked personal", v.Name)
		}
	}
}
