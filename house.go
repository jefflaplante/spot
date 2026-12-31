package spot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/jefflaplante/aegis-plugin-sdk/lock"
	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// One house, several people. The speakers belong to everybody; what a
// person plays on them does not. Each member of the household runs a spot
// of their own (a Conduit plugin entry with members "own"), with their own
// sign-in, settings and history, and every spot in the house asks one
// question about each group of rooms: is this my music?
//
// The speakers answer it. A Spotify track on a Sonos speaker is played
// with one of the Spotify accounts linked in the Sonos app, and its
// address carries that account's number (sn). So each person's number is
// written down once, in a small file all the spots share
// (SPOT_HOUSE_DIR/accounts.json): who has which number, and nothing else,
// never a track. Music that is not one's own is "Someone else's music":
// that it plays is said, what it is never leaves readGroupPlayback, so it
// reaches no tile, no history, no cache and no agent.
//
// The owner's spot without SPOT_HOUSE_DIR works as it always did. A
// member's spot shows as its own only what it knows to be its own.

const (
	houseDirEnv   = "SPOT_HOUSE_DIR"
	accountsFile  = "accounts.json"
	sourceOther   = "other"
	otherName     = "Someone else's music"
	signInCommand = "/plugins signin spot"
)

// person is who this spot belongs to: a member's id, or the owner.
func person() string {
	if m := protocol.InstanceMember(); m != "" {
		return m
	}
	return protocol.PrincipalOwner
}

// isMember reports whether this is a household member's own spot.
func isMember() bool { return protocol.InstanceMember() != "" }

// accounts is the shared file: each person's Spotify account number in
// Sonos.
type accounts struct {
	People map[string]int `json:"people"`
}

func houseDir() string {
	if d := os.Getenv(houseDirEnv); filepath.IsAbs(d) {
		return d
	}
	return ""
}

// loadAccounts reads the shared file. No directory or no file is nobody;
// a file that cannot be read is an error, and the caller must then take
// nothing for its own that it cannot be sure of.
func loadAccounts() (accounts, error) {
	var a accounts
	dir := houseDir()
	if dir == "" {
		return a, nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, accountsFile))
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return accounts{}, fmt.Errorf("%s: %w", accountsFile, err)
	}
	return a, nil
}

// others reports whether anybody but this person has a number.
func (a accounts) others() bool {
	for who := range a.People {
		if who != person() {
			return true
		}
	}
	return false
}

// holder is who has a number, "" for nobody.
func (a accounts) holder(sn int) string {
	for who, n := range a.People {
		if n == sn {
			return who
		}
	}
	return ""
}

// changeAccounts changes the shared file, one spot at a time.
func changeAccounts(change func(*accounts) error) error {
	dir := houseDir()
	if dir == "" {
		return errors.New(houseDirEnv + " is not set")
	}
	if err := makePrivateDir(dir); err != nil {
		return local(err)
	}
	path := filepath.Join(dir, accountsFile)
	unlock, err := lock.Acquire(path+".lock", 0)
	if errors.Is(err, lock.ErrBusy) {
		return errors.New("spot is busy; try again in a moment")
	}
	if err != nil {
		return local(err)
	}
	defer unlock()
	a, err := loadAccounts()
	if err != nil {
		return local(err)
	}
	if a.People == nil {
		a.People = map[string]int{}
	}
	if err := change(&a); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".accounts-*")
	if err != nil {
		return local(err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return local(err)
	}
	if err := tmp.Close(); err != nil {
		return local(err)
	}
	return local(os.Rename(tmp.Name(), path))
}

// ownerNumber is the owner's account number: SONOS_SN, else 1.
func ownerNumber() int {
	if n, err := strconv.Atoi(os.Getenv("SONOS_SN")); err == nil {
		return n
	}
	return 1
}

// noteOwner writes the owner's number into the shared file when it is
// missing or has changed. Until it is there no member can play in a room:
// it is the sign that the owner's spot knows of the others and leaves
// their music alone.
func noteOwner() {
	if isMember() || houseDir() == "" {
		return
	}
	n := ownerNumber()
	if a, err := loadAccounts(); err != nil || a.People[person()] == n {
		if err != nil {
			fmt.Fprintln(os.Stderr, "spot: the household's account numbers cannot be read:", err)
		}
		return
	}
	err := changeAccounts(func(a *accounts) error {
		if who := a.holder(n); who != "" && who != person() {
			return fmt.Errorf("the owner's Spotify account number in Sonos (%d) is already %s's", n, who)
		}
		a.People[person()] = n
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "spot: the owner's account number was not noted:", err)
	}
}

// SpeakerAccounts lists who has which Spotify account number in Sonos,
// for the owner's command line.
func SpeakerAccounts() ([]string, error) {
	a, err := loadAccounts()
	if err != nil {
		return nil, err
	}
	var out []string
	for who, n := range a.People {
		out = append(out, fmt.Sprintf("%s: %d", who, n))
	}
	sort.Strings(out)
	return out, nil
}

// ForgetSpeakerAccount takes a person's number out of the shared file.
func ForgetSpeakerAccount(who string) error {
	return changeAccounts(func(a *accounts) error {
		if _, ok := a.People[who]; !ok {
			return fmt.Errorf("%s has no number here", who)
		}
		delete(a.People, who)
		return nil
	})
}

// errNoSpeakers says how a member gets to play in the rooms.
func errNoSpeakers() error {
	a, err := loadAccounts()
	if err != nil || houseDir() == "" || a.People[protocol.PrincipalOwner] == 0 {
		return errors.New("playing in the rooms is not set up for the household yet; whoever runs the server does that once. Music can be played on a phone or computer")
	}
	return errors.New("the speakers do not know this person's Spotify account yet: send " + signInCommand + " speakers in your own chat. Until then music can be played on a phone or computer")
}

// speakerNumber is the account number this spot plays with in the rooms.
func speakerNumber() (int, error) {
	if !isMember() {
		return ownerNumber(), nil
	}
	a, err := loadAccounts()
	n := a.People[person()]
	if err != nil || n == 0 || a.People[protocol.PrincipalOwner] == 0 {
		return 0, errNoSpeakers()
	}
	return n, nil
}

// spotifyNumber is the account number a speaker's track address carries;
// ok is false for an address that is not a Spotify track's.
func spotifyNumber(uri string) (int, bool) {
	if !strings.HasPrefix(uri, "x-sonos-spotify:") {
		return 0, false
	}
	_, query, _ := strings.Cut(uri, "?")
	q, err := url.ParseQuery(query)
	if err != nil {
		return 0, true
	}
	n, _ := strconv.Atoi(q.Get("sn"))
	return n, true
}

// playedByApp reports a room driven by the Spotify app itself (Spotify
// Connect): its address names no account.
func playedByApp(uri string) bool { return strings.HasPrefix(uri, "x-sonos-vli:") }

// mine reports whether what a speaker plays, or holds in its queue, is
// this person's. connect answers for a room the Spotify app drives.
func mine(uri string, connect func() bool) bool {
	a, err := loadAccounts()
	if !isMember() {
		if err != nil {
			return false
		}
		if n, ok := spotifyNumber(uri); ok {
			who := a.holder(n)
			return who == "" || who == person()
		}
		return !a.others() || !playedByApp(uri) || connect()
	}
	if n, ok := spotifyNumber(uri); ok {
		return err == nil && n != 0 && a.People[person()] == n
	}
	return playedByApp(uri) && connect()
}

// connectIs reports whether this person's own Spotify player is what
// plays in a group: its active device is the group, in the same state and
// on the same track.
func connectIs(ctx context.Context, g *Group, title string, playing bool) bool {
	c, err := getClient(ctx)
	if err != nil {
		return false
	}
	st, err := c.PlayerState(ctx)
	if err != nil || st == nil || st.Item == nil || !st.Device.Active || !deviceIsGroup(st.Device.Name, g) {
		return false
	}
	return st.Playing == playing && title != "" && strings.EqualFold(strings.TrimSpace(st.Item.Name), strings.TrimSpace(title))
}

// groupNamed is a group known only by its room's name.
func groupNamed(room string) *Group { return &Group{Coordinator: room, Rooms: []Room{{Name: room}}} }

// maskQueue blanks the tracks of a speaker's queue that are not this
// person's. Their places stay, so that a place still means the same track
// to the speaker.
func maskQueue(tracks []QueueTrack) {
	for i := range tracks {
		if !mine(tracks[i].URI, func() bool { return false }) && (isMember() || strings.HasPrefix(tracks[i].URI, "x-sonos-spotify:")) {
			tracks[i] = QueueTrack{Title: "Someone else's track"}
		}
	}
}

// taken reports a group that is playing somebody else's music.
func (g *Group) taken() bool { return g != nil && g.Source == sourceOther && g.State == "playing" }

// takeOver is the household's one rule for the shared speakers: music
// somebody else is playing is changed or replaced only by a person who was
// asked and said yes, which take_over says. It holds for everybody, the
// owner's taps included. Pausing and the volume are free to all.
func takeOver(g *Group, yes bool) error {
	if !g.taken() || yes {
		return nil
	}
	return &Refusal{Reason: strings.Join(g.RoomNames(), ", ") + " is playing someone else's music. Ask before taking it over, and on a yes call again with take_over true."}
}

// othersQueue refuses a change to a queue that is somebody else's.
func othersQueue(g *Group) error {
	if g == nil || g.Source != sourceOther {
		return nil
	}
	return &Refusal{Reason: "The queue in " + strings.Join(g.RoomNames(), ", ") + " is someone else's. Play something there instead, or use another room."}
}

// ---- the tiles

// askFirst goes over a finished scene and makes every button that would
// take over somebody else's music ask before it does. One place for all
// the tiles: a button that is forgotten is refused by the tool.
func (v *viewCall) askFirst(ctx context.Context, n any) {
	h := v.state.Household
	if h == nil {
		return
	}
	taken := false
	for i := range h.Groups {
		taken = taken || h.Groups[i].taken()
	}
	if taken {
		v.walk(n, v.aim(ctx))
	}
}

func (v *viewCall) walk(n any, at aim) {
	switch n := n.(type) {
	case node:
		if n == nil {
			return
		}
		if call, ok := n["plugin"].(node); ok {
			tool, _ := call["tool"].(string)
			args, _ := call["args"].(node)
			if opts, ok := n["options"].([]node); ok {
				// "Play on…": the choice of a room says what it does.
				for _, o := range opts {
					to, _ := o["args"].(node)
					if v.takes(tool, to, aim{}) != nil {
						to["take_over"] = true
						o["label"] = fmt.Sprint(o["label"], " (take over)")
					}
				}
			} else if g := v.takes(tool, args, at); g != nil {
				with := node{"take_over": true}
				for k, a := range args {
					with[k] = a
				}
				n["plugin"] = node{"tool": tool, "args": with}
				n["confirm"] = strings.Join(g.RoomNames(), " and ") + ": someone else's music is playing. Take over?"
			}
		}
		for k, c := range n {
			if k != "plugin" {
				v.walk(c, at)
			}
		}
	case []node:
		for _, c := range n {
			v.walk(c, at)
		}
	case []any:
		for _, c := range n {
			v.walk(c, at)
		}
	}
}

// takes is the group whose music a button's call would take over, nil for
// none.
func (v *viewCall) takes(tool string, args node, at aim) *Group {
	h := v.state.Household
	in := func(room string) *Group {
		if r, err := h.FindRoom(room); err == nil {
			if g := h.GroupOf(r.UUID); g.taken() {
				return g
			}
		}
		return nil
	}
	group := func(key string) *Group {
		name, _ := args[key].(string)
		return in(name)
	}
	if d, _ := args["device"].(string); d != "" {
		return nil
	}
	switch tool {
	case "play":
		if room, _ := args["room"].(string); room != "" {
			return in(room)
		}
		return in(at.Room)
	case "transport":
		if a, _ := args["action"].(string); a != "pause" {
			return group("room")
		}
	case "rooms_set":
		if g := group("from"); g != nil {
			return g
		}
		return group("toggle")
	case "rooms_move":
		return group("to")
	}
	return nil
}

// ---- words

// memberWords turns the plugin's words about the owner into words about
// whoever it belongs to: a member's assistant must not think it plays the
// owner's playlists.
var memberWords = strings.NewReplacer(
	"it is for the owner's checks", "it is for checks",
	"The owner's", "The person's", "the owner's", "the person's",
	"The owner", "The person", "the owner", "the person",
	"in spot's config file", "in spot's settings",
	"spot's config file", "spot's settings file",
)

// forPerson is a text as this spot's person's assistant should read it.
func forPerson(s string) string {
	if !isMember() {
		return s
	}
	return memberWords.Replace(s)
}

// personalize fits the plugin to a member's own spot: the words of its
// tools, and no spot_paths, which names places on the server.
func personalize(p *plugin.Plugin) {
	if !isMember() {
		return
	}
	p.Description, p.Guide, p.Paths = forPerson(p.Description), forPerson(p.Guide), nil
	for i := range p.Tools {
		t := &p.Tools[i]
		t.Description = forPerson(t.Description)
		var in map[string]any
		if raw, err := json.Marshal(t.Input); err == nil && json.Unmarshal([]byte(forPerson(string(raw))), &in) == nil {
			t.Input = in
		}
	}
}
