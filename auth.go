package spot

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sp "github.com/zmb3/spotify/v2"
	"golang.org/x/oauth2"
)

// Signing in to Spotify, once. Spotify sends the browser back to the
// redirect address (RedirectURI) with a code, and there are two ways to
// catch it:
//
//   - listen: spot listens on the redirect address's port on this machine.
//     Right when the browser runs here, or when an SSH tunnel carries the
//     port here from the machine the browser is on.
//   - paste: nothing listens. The browser ends on a page that fails to
//     load; its address still holds the code, and the user pastes that
//     address back. Right for a server with no browser.
//
// Paste is chosen by itself over SSH and where there is no display.

// AuthOptions say how to sign in.
type AuthOptions struct {
	// Paste and Listen force a way; with neither, spot chooses.
	Paste  bool
	Listen bool
	// In is where a pasted address is read from (default os.Stdin), Out
	// where the instructions go (default os.Stdout).
	In  io.Reader
	Out io.Writer
}

// Authenticate signs in, choosing the way by itself, and writes the token.
func Authenticate(ctx context.Context) error { return AuthenticateWith(ctx, AuthOptions{}) }

// pasteByDefault reports whether this run has no browser to send to the
// listener: an SSH session, or a Linux machine without a display.
func pasteByDefault() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return true
	}
	return runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == ""
}

// CallbackListenAddr is the host:port the listener takes, read from the
// redirect address. It is an error when that address is not on this
// machine (then only the paste way works).
func CallbackListenAddr() (string, error) {
	u, err := url.Parse(RedirectURI())
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("the redirect address %q is not an address", RedirectURI())
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return "", fmt.Errorf("the redirect address %s is not on this machine, so spot cannot listen for it; use --paste", RedirectURI())
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(host, port), nil
}

// CallbackPort is the port of the redirect address, "" when it has none
// that can be read.
func CallbackPort() string {
	addr, err := CallbackListenAddr()
	if err != nil {
		return ""
	}
	_, port, _ := net.SplitHostPort(addr)
	return port
}

// TunnelCommand is the SSH command that carries the listener's port from
// the machine with the browser to this one.
func TunnelCommand(server string) string {
	port := CallbackPort()
	if port == "" {
		port = "<port>"
	}
	return fmt.Sprintf("ssh -L %s:127.0.0.1:%s %s", port, port, server)
}

// AuthenticateWith runs the one-time sign-in and writes the token file.
func AuthenticateWith(ctx context.Context, o AuthOptions) error {
	if os.Getenv("SPOTIFY_ID") == "" || os.Getenv("SPOTIFY_SECRET") == "" {
		return errors.New("SPOTIFY_ID and SPOTIFY_SECRET must be set")
	}
	if o.Paste && o.Listen {
		return errors.New("choose one of --paste and --listen")
	}
	if o.In == nil {
		o.In = os.Stdin
	}
	if o.Out == nil {
		o.Out = os.Stdout
	}
	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		return fmt.Errorf("random state: %w", err)
	}
	state := hex.EncodeToString(stateBytes)
	cfg := newOAuth2Config()
	authURL := cfg.AuthCodeURL(state)

	// finish trades the code for a token and saves it.
	finish := func(ctx context.Context, code string) (*oauth2.Token, error) {
		tok, err := cfg.Exchange(ctx, code)
		if err != nil {
			//lint:ignore ST1005 Spotify is a name
			return nil, fmt.Errorf("Spotify did not take the code: %w", err)
		}
		if err := writeToken(tok); err != nil {
			return nil, fmt.Errorf("write the token: %w", err)
		}
		return tok, nil
	}

	var tok *oauth2.Token
	var err error
	if o.Paste || (!o.Listen && pasteByDefault()) {
		tok, err = authByPaste(ctx, o, state, authURL, finish)
	} else {
		tok, err = authByListener(ctx, o, state, authURL, finish)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(o.Out, "Token saved to", tildePath(tokenPath()))

	client := sp.New(cfg.Client(ctx, tok), apiOptions()...)
	user, err := client.CurrentUser(ctx)
	if err != nil {
		return fmt.Errorf("signed in, but Spotify did not answer with the token: %w", err)
	}
	fmt.Fprintln(o.Out, "Signed in as:", user.DisplayName)
	return nil
}

type finishFunc func(ctx context.Context, code string) (*oauth2.Token, error)

func authByPaste(ctx context.Context, o AuthOptions, state, authURL string, finish finishFunc) (*oauth2.Token, error) {
	fmt.Fprintf(o.Out, `Open this address in a browser, on any device, and sign in to Spotify:

  %s

When you agree, the browser goes to an address that starts with
  %s
and shows a page that cannot be loaded. That is expected: nothing listens
there. Copy the whole address from the browser's address bar, paste it
here and press Enter:
`, authURL, RedirectURI())

	type line struct {
		text string
		err  error
	}
	got := make(chan line, 1)
	go func() {
		text, err := bufio.NewReader(o.In).ReadString('\n')
		if text != "" {
			err = nil
		}
		got <- line{text, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case l := <-got:
		if l.err != nil {
			return nil, errors.New("nothing was pasted")
		}
		code, err := parseCallback(l.text, state)
		if err != nil {
			return nil, err
		}
		return finish(ctx, code)
	}
}

// parseCallback takes the code out of the address the browser ended on,
// after checking it belongs to this sign-in.
func parseCallback(pasted, state string) (string, error) {
	s := strings.Trim(strings.TrimSpace(pasted), `"'<>`)
	if s == "" {
		return "", errors.New("nothing was pasted")
	}
	notIt := fmt.Errorf("that is not the address the browser ended on: it starts with %s and has code= in it. Run spot auth again", RedirectURI())
	query := s
	if i := strings.Index(s, "?"); i >= 0 {
		query = s[i+1:]
	} else if !strings.Contains(s, "code=") && !strings.Contains(s, "error=") {
		return "", notIt
	}
	if i := strings.Index(query, "#"); i >= 0 {
		query = query[:i]
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		return "", notIt
	}
	return codeFrom(q, state, notIt)
}

// codeFrom checks the answer Spotify sent through the browser.
func codeFrom(q url.Values, state string, missing error) (string, error) {
	if e := q.Get("error"); e != "" {
		//lint:ignore ST1005 Spotify is a name
		return "", fmt.Errorf("Spotify did not sign you in: %s", e)
	}
	code := q.Get("code")
	if code == "" {
		return "", missing
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
		return "", errors.New("that address is not from this sign-in (its state does not match). Run spot auth again and use the address from that run")
	}
	return code, nil
}

func authByListener(ctx context.Context, o AuthOptions, state, authURL string, finish finishFunc) (*oauth2.Token, error) {
	addr, err := CallbackListenAddr()
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(RedirectURI())
	path := u.Path
	if path == "" {
		path = "/"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s for Spotify's answer: %w (is another spot auth running? or use --paste)", addr, err)
	}

	type result struct {
		tok *oauth2.Token
		err error
	}
	done := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("error") == "" && subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			// Not this sign-in's answer: refuse it and keep waiting.
			http.Error(w, "This is not the answer to the sign-in spot is waiting for.", http.StatusForbidden)
			return
		}
		//lint:ignore ST1005 Spotify is a name
		code, err := codeFrom(q, state, errors.New("Spotify's answer held no code"))
		var tok *oauth2.Token
		if err == nil {
			tok, err = finish(r.Context(), code)
		}
		if err != nil {
			http.Error(w, "Sign-in failed: "+err.Error(), http.StatusForbidden)
		} else {
			fmt.Fprintln(w, "Signed in. You can close this tab.")
		}
		select {
		case done <- result{tok, err}:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shut, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()

	fmt.Fprintf(o.Out, `Listening on %s for Spotify's answer.
Open this address in a browser on this machine and sign in to Spotify:

  %s

No browser on this machine? On the computer that has one, run
  %s
leave it open, and open the address above in that computer's browser.
Or stop this and run: spot auth --paste
`, addr, authURL, TunnelCommand("<this server>"))

	select {
	case r := <-done:
		return r.tok, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ---- the token file

// readToken reads the saved sign-in.
func readToken() (*oauth2.Token, error) {
	path := tokenPath()
	raw, err := os.ReadFile(path)
	if err != nil && isMember() {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errNotSignedIn()
		}
		fmt.Fprintln(os.Stderr, "spot: read the token:", err)
		return nil, errors.New("the Spotify sign-in cannot be read: sign in again with " + signInCommand)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("spot is not signed in to Spotify: there is no token at %s (run spot auth)", path)
		}
		return nil, fmt.Errorf("read the token %s: %w", path, err)
	}
	var tok oauth2.Token
	if err := json.Unmarshal(raw, &tok); err != nil {
		if isMember() {
			return nil, errors.New("the Spotify sign-in cannot be read: sign in again with " + signInCommand)
		}
		return nil, fmt.Errorf("the token %s cannot be read: %w (run spot auth)", path, err)
	}
	return &tok, nil
}

// writeToken saves a sign-in where spot keeps it: the file 0600, written
// whole or not at all, its directory 0700 when it is spot's own.
func writeToken(tok *oauth2.Token) error {
	file := Paths().Token
	if err := privateDirFor(file); err != nil {
		return err
	}
	raw, err := json.Marshal(tok)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(file.Path)
	tmp, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		// A directory spot may not add files to: write the file in place.
		return os.WriteFile(file.Path, raw, 0o600)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file.Path)
}

// ---- spot auth status

// AuthReport is what `spot auth status` says.
type AuthReport struct {
	Files Files `json:"files"`
	// TokenExists, ConfigExists and DBExists say which files are there.
	TokenExists  bool `json:"token_exists"`
	ConfigExists bool `json:"config_exists"`
	DBExists     bool `json:"db_exists"`
	// TokenError is why a token file that exists cannot be used.
	TokenError string `json:"token_error,omitempty"`
	// Expiry is when the access token runs out (after a refresh that
	// worked: the new one's).
	Expiry          *time.Time `json:"expiry,omitempty"`
	HasRefreshToken bool       `json:"has_refresh_token"`
	// RefreshOK is true when Spotify gave a new access token just now.
	// Refresh says what happened in words.
	RefreshOK bool   `json:"refresh_ok"`
	Refresh   string `json:"refresh"`
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// CheckAuth reports where spot's files are and whether the sign-in works.
// It asks Spotify's token endpoint for a new access token, and saves it.
func CheckAuth(ctx context.Context) AuthReport {
	rep := AuthReport{Files: Paths()}
	rep.TokenExists = exists(rep.Files.Token.Path)
	rep.ConfigExists = exists(rep.Files.Config.Path)
	rep.DBExists = exists(rep.Files.DB.Path)
	if !rep.TokenExists {
		rep.Refresh = "not tried: there is no token (run spot auth)"
		return rep
	}
	tok, err := readToken()
	if err != nil {
		rep.TokenError = err.Error()
		rep.Refresh = "not tried: the token cannot be read (run spot auth)"
		return rep
	}
	if !tok.Expiry.IsZero() {
		exp := tok.Expiry
		rep.Expiry = &exp
	}
	rep.HasRefreshToken = tok.RefreshToken != ""
	switch {
	case !rep.HasRefreshToken:
		rep.Refresh = "not possible: the token holds no refresh token (run spot auth)"
		return rep
	case os.Getenv("SPOTIFY_ID") == "" || os.Getenv("SPOTIFY_SECRET") == "":
		rep.Refresh = "not tried: SPOTIFY_ID and SPOTIFY_SECRET are not set"
		return rep
	}
	// A token with no access token makes the source refresh at once.
	fresh, err := newOAuth2Config().TokenSource(ctx, &oauth2.Token{RefreshToken: tok.RefreshToken}).Token()
	if err != nil {
		rep.Refresh = "failed: " + shortReason(err)
		return rep
	}
	rep.RefreshOK = true
	rep.Refresh = "works"
	if !fresh.Expiry.IsZero() {
		exp := fresh.Expiry
		rep.Expiry = &exp
	}
	if err := writeToken(fresh); err != nil {
		rep.Refresh = "works, but the new token could not be saved: " + err.Error()
	}
	return rep
}

// shortReason is an error in one short line, for a tile or a status line.
func shortReason(err error) string {
	if err == nil {
		return ""
	}
	s := strings.Join(strings.Fields(err.Error()), " ")
	if strings.Contains(s, "not signed in to Spotify") {
		if isMember() {
			return s
		}
		return "spot is not signed in to Spotify (run spot auth on the machine it runs on)"
	}
	const max = 140
	if len(s) > max {
		cut := max
		for cut > 0 && s[cut]&0xC0 == 0x80 { // not inside a character
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}
