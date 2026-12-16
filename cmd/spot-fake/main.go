// spot-fake runs a fake Sonos household and a fake Spotify Web API on
// 127.0.0.1 for demos and end-to-end tests. Everything in it is invented;
// it never talks to a real speaker or to Spotify.
//
// The household it starts shows one of everything the Music page draws:
//
//	Kitchen (+ Den)  a Spotify playlist from the speaker's own queue
//	Porch            a track started in another app: names and a picture
//	                 on the speaker, no Spotify id, not in the catalog
//	Living Room      the television
//	Study            a radio station
//	Office           picked in the Spotify app (Spotify Connect): the
//	                 speaker's queue is empty and Spotify holds what is next
//	Bedroom          nothing
//
// Each of these is a flag; an empty value leaves that room silent.
//
// It prints the environment to run spot against it, writes the same to
// <dir>/env, and puts a stand-in token in <dir>. Stop it with Ctrl-C.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jefflaplante/spot/spottest"
)

func main() {
	dir := flag.String("dir", "", "directory for the stand-in token, spot.db and the env file (required)")
	rooms := flag.String("rooms", "Kitchen,Den,Porch,Study,Bedroom,Living Room,Office", "room names, comma-separated")
	playing := flag.String("playing", "Kitchen", "room that starts out playing the first playlist; empty for silence")
	group := flag.String("group", "Den", "rooms grouped with the playing room, comma-separated")
	containers := flag.Bool("containers", true, "let the speakers load a playlist or album as one container")
	other := flag.String("other", "Porch", "room playing a track from another app, with no Spotify id; empty for none")
	tv := flag.String("tv", "Living Room", "room on its television input; empty for none")
	radio := flag.String("radio", "Study", "room on a radio station; empty for none")
	station := flag.String("station", "Harbour FM", "the station's name; empty for a station the speaker cannot name")
	connect := flag.String("connect", "Office", "room picked in the Spotify app, playing through Spotify Connect; empty for none")
	flag.Parse()
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "spot-fake: -dir is required")
		os.Exit(2)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "spot-fake:", err)
		os.Exit(1)
	}

	clock := spottest.WallClock()
	api := spottest.NewSpotify(clock)
	defer api.Close()
	house := spottest.NewSonos(clock, split(*rooms)...)
	defer house.Close()
	house.TrackLength = api.TrackLength
	// A demo should not fall silent while it is being looked at.
	house.Repeat, api.Repeat = true, true
	has := map[string]bool{}
	for _, r := range split(*rooms) {
		has[r] = true
	}
	for flagName, room := range map[string]string{"playing": *playing, "other": *other, "tv": *tv, "radio": *radio, "connect": *connect} {
		if room != "" && !has[room] {
			fmt.Fprintf(os.Stderr, "spot-fake: -%s names %q, which is not one of -rooms\n", flagName, room)
			os.Exit(2)
		}
	}
	if *containers {
		house.Containers = api.Containers()
	}
	if *playing != "" {
		house.Start(*playing, api.Playlists()[0].TrackIDs...)
		if g := split(*group); len(g) > 0 {
			house.Join(*playing, g...)
		}
	}
	if *other != "" {
		house.PlayOther(*other, "http://192.0.2.10/library/harbor-lights.mp3",
			"Harbor Lights", "The Night Ferry", "Crossing", "/getaa?s=1&u=harbor-lights", 4*time.Minute)
	}
	if *tv != "" {
		house.PlayTV(*tv)
	}
	if *radio != "" {
		house.PlayRadio(*radio, *station)
	}
	if *connect != "" {
		ids := api.TrackIDs()
		api.AddDevice(spottest.Device{ID: "fakedeviceroom", Name: *connect, Type: "Speaker", Volume: 30})
		api.PlayOn(*connect, ids[20:32]...)
		house.PlayConnect(*connect, api)
	}

	token := filepath.Join(*dir, "token.json")
	if err := os.WriteFile(token, []byte(`{"access_token":"fake-access","token_type":"Bearer","refresh_token":"fake-refresh","expiry":"2099-01-01T00:00:00Z"}`), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "spot-fake:", err)
		os.Exit(1)
	}
	env := []string{
		"SONOS_HOST=" + house.AnyHost(),
		"SPOTIFY_API_URL=" + api.URL() + "/v1/",
		"SPOTIFY_TOKEN_URL=" + api.URL() + "/api/token",
		"SPOTIFY_AUTH_URL=" + api.URL() + "/authorize",
		"SPOTIFY_TOKEN_PATH=" + token,
		"SPOT_DB_PATH=" + filepath.Join(*dir, "spot.db"),
		"SPOT_CONFIG=" + filepath.Join(*dir, "config.json"),
		"SPOTIFY_ID=fake-client",
		"SPOTIFY_SECRET=fake-secret",
	}
	if err := os.WriteFile(filepath.Join(*dir, "env"), []byte(strings.Join(env, "\n")+"\n"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "spot-fake:", err)
		os.Exit(1)
	}
	fmt.Println(strings.Join(env, "\n"))
	fmt.Println("# fake household and fake Spotify are up; Ctrl-C to stop")

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
}

func split(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
