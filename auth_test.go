package spot

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// authWorld is a fake Spotify with spot's files in an empty home and no
// token yet.
func authWorld(t *testing.T) (*world, string) {
	t.Helper()
	w := newWorld(t, "Kitchen")
	cfgDir, _ := freshHome(t)
	return w, filepath.Join(cfgDir, "token.json")
}

// freePort finds a port nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// startAuth runs the sign-in and returns the authorize address it
// printed, a writer standing in for the keyboard, and where it ends.
func startAuth(t *testing.T, o AuthOptions) (authURL string, keyboard io.WriteCloser, done chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	o.In, o.Out = inR, outW
	done = make(chan error, 1)
	go func() {
		err := AuthenticateWith(ctxT(t), o)
		_ = outW.Close()
		done <- err
	}()
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(outR)
		sent := false
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !sent && strings.HasPrefix(line, "http") && strings.Contains(line, "/authorize?") {
				found <- line
				sent = true
			}
		}
		if !sent {
			found <- ""
		}
	}()
	select {
	case authURL = <-found:
	case <-time.After(10 * time.Second):
		t.Fatal("no authorize address was printed")
	}
	t.Cleanup(func() { _ = inW.Close() })
	return authURL, inW, done
}

// browserLands follows the authorize address as far as Spotify's answer
// and returns the address a browser would end on, without loading it.
func browserLands(t *testing.T, authURL string) string {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize answered %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

func wait(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(15 * time.Second):
		t.Fatal("the sign-in did not end")
		return nil
	}
}

func savedToken(t *testing.T, path string) map[string]any {
	t.Helper()
	var tok map[string]any
	if err := json.Unmarshal([]byte(readFile(t, path)), &tok); err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestSignInByPasting(t *testing.T) {
	w, tokenFile := authWorld(t)
	authURL, keyboard, done := startAuth(t, AuthOptions{Paste: true})
	if !strings.HasPrefix(authURL, w.spotify.URL()+"/authorize?") {
		t.Fatalf("authorize address %q is not the fake's", authURL)
	}
	landed := browserLands(t, authURL)
	if !strings.HasPrefix(landed, "http://127.0.0.1:8888/callback?") {
		t.Fatalf("the browser landed on %q", landed)
	}
	// Nothing listens in the paste flow.
	if c, err := net.DialTimeout("tcp", "127.0.0.1:8888", 200*time.Millisecond); err == nil {
		c.Close()
		t.Skip("something else listens on 127.0.0.1:8888 on this machine")
	}
	io.WriteString(keyboard, "  "+landed+"\n")
	if err := wait(t, done); err != nil {
		t.Fatal(err)
	}
	tok := savedToken(t, tokenFile)
	eq(t, "access token", tok["access_token"], "fake-access")
	if rt, _ := tok["refresh_token"].(string); !strings.HasPrefix(rt, "fake-refresh-") {
		t.Fatalf("refresh token %q", rt)
	}
	eq(t, "token mode", mode(t, tokenFile), os.FileMode(0o600))
	eq(t, "token dir mode", mode(t, filepath.Dir(tokenFile)), os.FileMode(0o700))
	// The check after signing in went to the fake API, not to Spotify.
	if !hasString(w.spotify.Requests(), "GET me") {
		t.Fatalf("the sign-in was not checked against the fake: %v", w.spotify.Requests())
	}
}

func TestPastingAnAddressFromAnotherSignInIsRefused(t *testing.T) {
	_, tokenFile := authWorld(t)
	authURL, keyboard, done := startAuth(t, AuthOptions{Paste: true})
	landed := browserLands(t, authURL)
	i := strings.Index(landed, "state=")
	io.WriteString(keyboard, landed[:i]+"state=0000000000000000\n")
	err := wait(t, done)
	if err == nil || !strings.Contains(err.Error(), "state does not match") {
		t.Fatalf("wrong state: %v", err)
	}
	if exists(tokenFile) {
		t.Fatal("a token was written")
	}
}

func TestPastingGarbageIsRefused(t *testing.T) {
	for _, pasted := range []string{"hello there", "http://127.0.0.1:8888/callback", "\n", "http://127.0.0.1:8888/callback?state=x"} {
		_, tokenFile := authWorld(t)
		_, keyboard, done := startAuth(t, AuthOptions{Paste: true})
		io.WriteString(keyboard, pasted+"\n")
		err := wait(t, done)
		if err == nil || !(strings.Contains(err.Error(), "not the address") || strings.Contains(err.Error(), "nothing was pasted")) {
			t.Fatalf("pasting %q: %v", pasted, err)
		}
		if exists(tokenFile) {
			t.Fatalf("pasting %q wrote a token", pasted)
		}
	}
}

func TestPastingARefusalSaysSo(t *testing.T) {
	w, _ := authWorld(t)
	w.spotify.DenyAuthorize = true
	authURL, keyboard, done := startAuth(t, AuthOptions{Paste: true})
	io.WriteString(keyboard, browserLands(t, authURL)+"\n")
	err := wait(t, done)
	if err == nil || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("refusal: %v", err)
	}
}

func TestACodeWorksOnce(t *testing.T) {
	_, _ = authWorld(t)
	authURL, keyboard, done := startAuth(t, AuthOptions{Paste: true})
	landed := browserLands(t, authURL)
	io.WriteString(keyboard, landed+"\n")
	if err := wait(t, done); err != nil {
		t.Fatal(err)
	}
	// The same code a second time is refused by the token endpoint.
	q := landed[strings.Index(landed, "?")+1:]
	code := strings.TrimPrefix(strings.Split(q, "&")[0], "code=")
	if _, err := newOAuth2Config().Exchange(ctxT(t), code); err == nil {
		t.Fatal("a used code was taken again")
	}
}

func TestSignInByListening(t *testing.T) {
	w, tokenFile := authWorld(t)
	port := freePort(t)
	t.Setenv("SPOTIFY_REDIRECT_URI", "http://127.0.0.1:"+port+"/callback")
	// As over SSH: the listener must still be used when asked for.
	t.Setenv("SSH_CONNECTION", "192.0.2.10 50000 192.0.2.20 22")
	eq(t, "port from the redirect address", CallbackPort(), port)
	eq(t, "tunnel", TunnelCommand("server"), "ssh -L "+port+":127.0.0.1:"+port+" server")

	authURL, _, done := startAuth(t, AuthOptions{Listen: true})
	// A stray request with another state is refused and does not end it.
	resp, err := http.Get("http://127.0.0.1:" + port + "/callback?code=x&state=wrong")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	eq(t, "stray answer", resp.StatusCode, http.StatusForbidden)

	// The browser follows Spotify's redirect to the listener.
	resp, err = http.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "Signed in") {
		t.Fatalf("the browser saw %d %q", resp.StatusCode, body)
	}
	if err := wait(t, done); err != nil {
		t.Fatal(err)
	}
	eq(t, "access token", savedToken(t, tokenFile)["access_token"], "fake-access")
	if !hasString(w.spotify.Requests(), "GET me") {
		t.Fatal("the sign-in was not checked against the fake")
	}
}

func TestTheWayIsChosenFromTheSession(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "")
	eq(t, "a desktop", pasteByDefault(), false)
	t.Setenv("SSH_TTY", "/dev/pts/0")
	eq(t, "over SSH", pasteByDefault(), true)
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CONNECTION", "192.0.2.10 50000 192.0.2.20 22")
	eq(t, "over SSH without a terminal", pasteByDefault(), true)

	t.Setenv("SPOTIFY_REDIRECT_URI", "https://music.example.com/callback")
	if _, err := CallbackListenAddr(); err == nil || !strings.Contains(err.Error(), "--paste") {
		t.Fatalf("a redirect address elsewhere: %v", err)
	}
	if err := AuthenticateWith(context.Background(), AuthOptions{Paste: true, Listen: true}); err == nil {
		t.Fatal("both ways at once were accepted")
	}
}

func TestAuthStatus(t *testing.T) {
	_, tokenFile := authWorld(t)

	rep := CheckAuth(ctxT(t))
	eq(t, "no token", rep.TokenExists, false)
	eq(t, "no refresh", rep.RefreshOK, false)
	eq(t, "token path", rep.Files.Token, File{Path: tokenFile, Source: "default"})

	// A token whose access part ran out, with a refresh token that works.
	writeFile(t, tokenFile, `{"access_token":"stale","token_type":"Bearer","refresh_token":"fake-refresh","expiry":"2020-01-01T00:00:00Z"}`)
	rep = CheckAuth(ctxT(t))
	eq(t, "token", rep.TokenExists, true)
	eq(t, "refresh", rep.Refresh, "works")
	eq(t, "refresh ok", rep.RefreshOK, true)
	if rep.Expiry == nil || time.Until(*rep.Expiry) < 30*time.Minute {
		t.Fatalf("expiry after the refresh: %v", rep.Expiry)
	}
	// The renewed token was saved, refresh token kept, file private.
	tok := savedToken(t, tokenFile)
	eq(t, "saved access token", tok["access_token"], "fake-access-refreshed")
	eq(t, "saved refresh token", tok["refresh_token"], "fake-refresh")
	eq(t, "mode", mode(t, tokenFile), os.FileMode(0o600))

	// A refresh token Spotify no longer takes.
	writeFile(t, tokenFile, `{"access_token":"stale","token_type":"Bearer","refresh_token":"revoked","expiry":"2020-01-01T00:00:00Z"}`)
	rep = CheckAuth(ctxT(t))
	eq(t, "revoked ok", rep.RefreshOK, false)
	if !strings.HasPrefix(rep.Refresh, "failed: ") {
		t.Fatalf("revoked: %q", rep.Refresh)
	}
	eq(t, "the token file is left alone", savedToken(t, tokenFile)["refresh_token"], "revoked")

	// Set through the environment: said so.
	other := filepath.Join(t.TempDir(), "elsewhere.json")
	t.Setenv("SPOTIFY_TOKEN_PATH", other)
	resetForTest()
	rep = CheckAuth(ctxT(t))
	eq(t, "env", rep.Files.Token.Describe(), "set by SPOTIFY_TOKEN_PATH")
	eq(t, "env token", rep.TokenExists, false)
}

func TestARefreshedTokenIsSavedWhereTheTokenLives(t *testing.T) {
	w, tokenFile := authWorld(t)
	writeFile(t, tokenFile, `{"access_token":"stale","token_type":"Bearer","refresh_token":"fake-refresh","expiry":"2020-01-01T00:00:00Z"}`)
	if err := os.Chmod(tokenFile, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := getClient(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CurrentUser(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	eq(t, "saved", savedToken(t, tokenFile)["access_token"], "fake-access-refreshed")
	eq(t, "mode", mode(t, tokenFile), os.FileMode(0o600))
	_ = w
}
