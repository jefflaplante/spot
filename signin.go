package spot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	sp "github.com/zmb3/spotify/v2"
)

// A household member has no shell on the server, so they sign in from
// their own chat: the gateway runs this tool only for the member's own
// `/plugins signin spot <text>`, and neither the text nor the answer
// reaches the model or the history.
//
//	/plugins signin spot                 begin: answers with a Spotify link
//	/plugins signin spot <address>       finish, with the last page's address
//	/plugins signin spot speakers        tell the speakers whose account is whose
//	/plugins signin spot speakers <room> finish that, while the song plays

const signInTool = "sign_in"

const (
	signInFile   = "signin.json"
	speakersFile = "speakers.json"
	// signInTime is how long a link, or a song to play, is good for.
	signInTime = 10 * time.Minute
)

// pendingSignIn is a sign-in that was begun. State ties the answer to it,
// Verifier (PKCE) makes the code useless to anyone but this spot.
type pendingSignIn struct {
	State    string    `json:"state"`
	Verifier string    `json:"verifier"`
	At       time.Time `json:"at"`
}

// pendingSpeakers is the song a person was asked to play from the Sonos
// app, to show which linked account is theirs.
type pendingSpeakers struct {
	Track  string    `json:"track"`
	Title  string    `json:"title"`
	Artist string    `json:"artist"`
	At     time.Time `json:"at"`
}

func errNotSignedIn() error {
	if os.Getenv("SPOTIFY_ID") == "" || os.Getenv("SPOTIFY_SECRET") == "" {
		return errors.New("signing in to Spotify is not set up here yet; whoever runs the server does that once")
	}
	return errors.New("not signed in to Spotify yet: send " + signInCommand + " in your own chat")
}

// signInNote is what a member's tile says until they have signed in.
func signInNote() string {
	if !isMember() || exists(tokenPath()) {
		return ""
	}
	msg := errNotSignedIn().Error()
	return strings.ToUpper(msg[:1]) + msg[1:] + "."
}

func toolSignIn(ctx context.Context, c *pluginCall) (string, any, error) {
	var a struct {
		Text string `json:"text"`
	}
	if err := c.decode(&a); err != nil {
		return "", nil, err
	}
	if !isMember() {
		return "", nil, errors.New("this is for household members; run `spot auth` on the server")
	}
	text := strings.TrimSpace(a.Text)
	word, rest, _ := strings.Cut(text, " ")
	var out string
	var err error
	switch {
	case strings.Contains(text, "://"):
		out, err = finishSignIn(ctx, text)
	case text == "":
		out, err = beginSignIn()
	case strings.EqualFold(word, "speakers"):
		out, err = signInSpeakers(ctx, c, strings.TrimSpace(rest))
	default:
		err = errors.New("send " + signInCommand + " to begin, or the whole address of the last page to finish")
	}
	return out, nil, err
}

func writePending(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := makePrivateDir(memberDir()); err != nil {
		return local(err)
	}
	return local(os.WriteFile(filepath.Join(memberDir(), name), raw, 0o600))
}

// takePending reads what was begun. With once it is gone afterwards.
func takePending(name string, v any, once bool) bool {
	path := filepath.Join(memberDir(), name)
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if once && os.Remove(path) != nil {
		return false
	}
	return json.Unmarshal(raw, v) == nil
}

func fresh(at time.Time) bool {
	age := pluginNow().Sub(at)
	return age >= 0 && age < signInTime
}

func beginSignIn() (string, error) {
	if os.Getenv("SPOTIFY_ID") == "" || os.Getenv("SPOTIFY_SECRET") == "" {
		return "", errNotSignedIn()
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	p := pendingSignIn{State: hex.EncodeToString(b), Verifier: oauth2.GenerateVerifier(), At: pluginNow()}
	if err := writePending(signInFile, p); err != nil {
		return "", err
	}
	link := newOAuth2Config().AuthCodeURL(p.State, oauth2.S256ChallengeOption(p.Verifier), oauth2.SetAuthURLParam("show_dialog", "true"))
	was := ""
	if exists(tokenPath()) {
		was = "You are signed in already; this signs you in again.\n\n"
	}
	return was + "Open this page within 10 minutes and sign in to your own Spotify account:\n\n" + link +
		"\n\nAt the end the browser shows a page that does not load. That is right. Copy that page's whole address and send:\n\n" +
		signInCommand + " <the address>\n\n" +
		"Only you can finish this sign-in. Do not open a sign-in link that somebody else sends you.", nil
}

func finishSignIn(ctx context.Context, address string) (string, error) {
	var p pendingSignIn
	again := errors.New("that is not the last page of the sign-in you began here, or it took longer than 10 minutes. Send " + signInCommand + " to begin again")
	if !takePending(signInFile, &p, false) || p.State == "" || !fresh(p.At) {
		return "", again
	}
	code, err := parseCallback(address, p.State)
	if err != nil {
		if strings.HasPrefix(err.Error(), "Spotify did not sign you in") {
			_ = os.Remove(filepath.Join(memberDir(), signInFile))
			return "", errors.New("not signed in: Spotify was not given permission")
		}
		return "", again
	}
	// The answer is this sign-in's: it is used up now, whatever follows.
	if !takePending(signInFile, &p, true) {
		return "", again
	}
	cfg := newOAuth2Config()
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(p.Verifier))
	if err != nil {
		fmt.Fprintln(os.Stderr, "spot: Spotify did not take the code:", shortReason(err))
		return "", errors.New("not signed in: Spotify did not take the answer. Send " + signInCommand + " to begin again")
	}
	user, err := sp.New(cfg.Client(ctx, tok), apiOptions()...).CurrentUser(ctx)
	if err != nil {
		// The usual reason: a development app only lets in the accounts
		// its owner listed.
		fmt.Fprintln(os.Stderr, "spot: Spotify refused the new sign-in:", shortReason(err))
		return "", errors.New("not signed in: Spotify let you agree but does not answer for your account. Whoever runs the server has to add your Spotify account to the app's users first")
	}
	if err := writeToken(tok); err != nil {
		return "", local(err)
	}
	clientOnce, cachedClient, cachedErr = sync.Once{}, nil, nil
	name := user.DisplayName
	if name == "" {
		name = user.ID
	}
	out := "Signed in to Spotify as " + name + ". Your playlists and your listening are yours alone here."
	if a, err := loadAccounts(); err == nil && a.People[protocol.PrincipalOwner] != 0 && a.People[person()] == 0 {
		out += "\n\nTo play in the rooms, the speakers have to know your account: send " + signInCommand + " speakers."
	}
	return out, nil
}

// signInSpeakers finds out which of the Spotify accounts linked in the
// Sonos app is this person's. The speakers number the accounts and tell
// nobody whose is whose, so the person shows it: they play a song that
// spot names, with their own account, from the Sonos app. A song somebody
// else happens to be playing is not that song.
func signInSpeakers(ctx context.Context, c *pluginCall, room string) (string, error) {
	a, err := loadAccounts()
	if err != nil || houseDir() == "" || a.People[protocol.PrincipalOwner] == 0 {
		return "", errNoSpeakers()
	}
	if room == "" {
		t, err := someSong(ctx)
		if err != nil {
			return "", err
		}
		if err := writePending(speakersFile, pendingSpeakers{Track: t.TrackID, Title: t.Title, Artist: t.Artist, At: pluginNow()}); err != nil {
			return "", err
		}
		return "The speakers have to know which Spotify account is yours, so that what you play there counts as yours and not as somebody else's.\n\n" +
			"1. In the Sonos app, add your own Spotify account under Services, if it is not there yet.\n" +
			"2. In the Sonos app, search with that account and play this song in any room:\n\n   " + t.Title + " by " + t.Artist + "\n\n" +
			"3. While it plays, within 10 minutes, send:\n\n" + signInCommand + " speakers <the room>", nil
	}
	var p pendingSpeakers
	if !takePending(speakersFile, &p, false) || !fresh(p.At) {
		return "", errors.New("first send " + signInCommand + " speakers: it names the song to play")
	}
	h, err := loadTopology(ctx)
	if err != nil {
		return "", err
	}
	r, err := h.FindRoom(room)
	if err != nil {
		return "", err
	}
	host := h.GroupOf(r.UUID).coordinator().Host
	pi, err := getPositionInfo(ctx, host)
	if err != nil {
		return "", err
	}
	n, spotify := spotifyNumber(pi.URI)
	if !spotify || n == 0 || !sameSong(ctx, pi, &p) {
		return "", fmt.Errorf("%s is not playing %s by %s from the Sonos app. Play it there with your own account, not from the Spotify app, and send this again", r.Name, p.Title, p.Artist)
	}
	err = changeAccounts(func(a *accounts) error {
		if who := a.holder(n); who != "" && who != person() {
			return errors.New("that song is playing with a Spotify account that is already somebody else's here. Choose your own account in the Sonos app and play it again")
		}
		a.People[person()] = n
		return nil
	})
	if err != nil {
		return "", err
	}
	_ = os.Remove(filepath.Join(memberDir(), speakersFile))
	c.stale()
	return "The speakers know your account now. What you play in the rooms is yours; the others only see that somebody's music is playing.", nil
}

// sameSong reports whether a speaker plays the song that was asked for:
// by its id, else by its name, since Spotify keeps the same song under
// several ids.
func sameSong(ctx context.Context, pi *positionInfo, p *pendingSpeakers) bool {
	id := extractSpotifyTrackID(pi.URI)
	if id == "" {
		return false
	}
	if id == p.Track {
		return true
	}
	c, err := getClient(ctx)
	if err != nil {
		return false
	}
	t, err := c.GetTrack(ctx, sp.ID(id))
	if err != nil {
		return false
	}
	info := makeTrackInfo(t)
	return strings.EqualFold(info.Title, p.Title) && strings.EqualFold(info.Artist, p.Artist)
}

// someSong picks a song to ask for: one of the person's top tracks, else
// one out of a search.
func someSong(ctx context.Context) (*trackInfo, error) {
	b := make([]byte, 1)
	_, _ = rand.Read(b)
	var from []*trackInfo
	top, err := TopTracks(ctx, TopLong, 20)
	if err == nil {
		for i := range top {
			from = append(from, makeTrackInfo(&top[i]))
		}
	}
	if len(from) == 0 {
		if from, err = SearchTracks(ctx, "love", 20); err != nil {
			return nil, err
		}
	}
	if len(from) == 0 {
		//lint:ignore ST1005 Spotify is a name
		return nil, errors.New("Spotify gave no song to use; try again in a moment")
	}
	return from[int(b[0])%len(from)], nil
}
