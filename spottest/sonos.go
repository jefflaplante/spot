package spottest

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sonos is a fake household: one HTTP server per speaker on 127.0.0.1,
// each answering the UPnP actions spot uses. Like a real household, only
// a group's coordinator takes transport calls, and a track ends when the
// clock passes its length.
type Sonos struct {
	mu       sync.Mutex
	clock    *Clock
	speakers []*speaker
	seq      int

	// TrackLength gives a track's length; nil means three minutes each.
	TrackLength func(trackID string) time.Duration
	// Containers maps "spotify:playlist:<id>" or "spotify:album:<id>" to
	// its track ids. A container not listed is refused, as a speaker
	// refuses one it cannot resolve.
	Containers map[string][]string
	// KeepMetadata makes the queue listing return the titles it was
	// given. A real speaker drops them for Spotify tracks, the default.
	KeepMetadata bool

	calls []string
}

type queueItem struct {
	uri  string
	meta string
}

type speaker struct {
	name, uuid string
	invisible  bool
	srv        *httptest.Server
	volume     int
	mute       bool
	coord      *speaker // itself when it coordinates a group

	// Transport, meaningful on a coordinator.
	queue   []queueItem
	uri     string     // transport URI: the queue, or one track
	single  *queueItem // set when one track plays outside the queue
	idx     int        // 0-based place in the queue
	state   string     // PLAYING, PAUSED_PLAYBACK, STOPPED
	pos     time.Duration
	since   time.Time // when pos was last true while playing
	shuffle bool
}

// NewSonos starts a household with one standalone room per name.
func NewSonos(clock *Clock, rooms ...string) *Sonos {
	h := &Sonos{clock: clock}
	for _, name := range rooms {
		h.addSpeaker(name, false)
	}
	return h
}

func (h *Sonos) addSpeaker(name string, invisible bool) *speaker {
	h.seq++
	s := &speaker{name: name, uuid: fmt.Sprintf("RINCON_FAKE%08d01400", h.seq), invisible: invisible,
		volume: 20, state: "STOPPED"}
	s.coord = s
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.serve(s, w, r) }))
	h.speakers = append(h.speakers, s)
	return s
}

// AddSatellite adds a hidden speaker to a room's group (the second
// speaker of a stereo pair): part of the room, never a room of its own.
func (h *Sonos) AddSatellite(room string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	owner := h.find(room)
	s := h.addSpeaker(room, true)
	s.coord = owner.coord
}

// Close stops every speaker.
func (h *Sonos) Close() {
	for _, s := range h.speakers {
		s.srv.Close()
	}
}

// Host is the address (host:port) of a room's speaker.
func (h *Sonos) Host(room string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return hostOf(h.find(room))
}

// AnyHost is the address of one speaker, for SONOS_HOST.
func (h *Sonos) AnyHost() string { return hostOf(h.speakers[0]) }

func hostOf(s *speaker) string { return strings.TrimPrefix(s.srv.URL, "http://") }

func (h *Sonos) find(room string) *speaker {
	for _, s := range h.speakers {
		if s.name == room && !s.invisible {
			return s
		}
	}
	panic("spottest: no room " + room)
}

func (h *Sonos) byUUID(uuid string) *speaker {
	for _, s := range h.speakers {
		if s.uuid == uuid {
			return s
		}
	}
	return nil
}

// ---- what a test sets up and reads back ---------------------------------

// Start queues the tracks on a room's group and plays from the first.
func (h *Sonos) Start(room string, trackIDs ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(room).coord
	c.queue = nil
	for _, id := range trackIDs {
		c.queue = append(c.queue, queueItem{uri: "x-sonos-spotify:spotify%3atrack%3a" + id + "?sid=12&flags=8232&sn=1"})
	}
	c.uri = "x-rincon-queue:" + c.uuid + "#0"
	c.single = nil
	c.idx, c.pos, c.state, c.since = 0, 0, "PLAYING", h.clock.Now()
}

// Join puts rooms into the group of another room.
func (h *Sonos) Join(coordinator string, rooms ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(coordinator).coord
	for _, r := range rooms {
		h.join(h.find(r), c)
	}
}

// SetVolume sets a room's volume without a call.
func (h *Sonos) SetVolume(room string, level int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.find(room).volume = level
}

// Volume is a room's volume; Muted whether it is muted.
func (h *Sonos) Volume(room string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.find(room).volume
}

func (h *Sonos) Muted(room string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.find(room).mute
}

// Groups lists the groups as room names, coordinator first then sorted,
// the groups sorted by coordinator.
func (h *Sonos) Groups() [][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out [][]string
	for _, c := range h.speakers {
		if c.coord != c || c.invisible {
			continue
		}
		g := []string{c.name}
		var rest []string
		for _, s := range h.speakers {
			if s != c && s.coord == c && !s.invisible {
				rest = append(rest, s.name)
			}
		}
		sort.Strings(rest)
		out = append(out, append(g, rest...))
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// Playing reports what the group of a room plays now: the Spotify track
// id ("" when nothing is loaded), the position in it and the transport
// state (PLAYING, PAUSED_PLAYBACK, STOPPED).
func (h *Sonos) Playing(room string) (trackID string, pos time.Duration, state string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(room).coord
	h.settle(c)
	if it := c.current(); it != nil {
		trackID = TrackIDOf(it.uri)
	}
	return trackID, c.pos, c.state
}

// Queue is the track ids in the queue of a room's group.
func (h *Sonos) Queue(room string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(room).coord
	out := make([]string, len(c.queue))
	for i, it := range c.queue {
		out[i] = TrackIDOf(it.uri)
	}
	return out
}

// Calls lists the actions the household received, as "Room Action", in
// order.
func (h *Sonos) Calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...)
}

// TrackIDOf pulls the Spotify track id out of a speaker's track URI, in
// either spelling of the colons.
func TrackIDOf(uri string) string {
	u := strings.ReplaceAll(strings.ReplaceAll(uri, "%3a", ":"), "%3A", ":")
	const prefix = "x-sonos-spotify:spotify:track:"
	if !strings.HasPrefix(u, prefix) {
		return ""
	}
	u = strings.TrimPrefix(u, prefix)
	if i := strings.Index(u, "?"); i >= 0 {
		u = u[:i]
	}
	return u
}

// ---- transport model -----------------------------------------------------

func (s *speaker) current() *queueItem {
	if s.single != nil {
		return s.single
	}
	if strings.HasPrefix(s.uri, "x-rincon-queue:") && s.idx < len(s.queue) {
		return &s.queue[s.idx]
	}
	return nil
}

func (h *Sonos) length(it *queueItem) time.Duration {
	if h.TrackLength != nil {
		if d := h.TrackLength(TrackIDOf(it.uri)); d > 0 {
			return d
		}
	}
	return 3 * time.Minute
}

// settle moves a playing coordinator to where the clock says it is.
func (h *Sonos) settle(c *speaker) {
	if c.state != "PLAYING" {
		return
	}
	now := h.clock.Now()
	c.pos += now.Sub(c.since)
	c.since = now
	for {
		it := c.current()
		if it == nil {
			c.state, c.pos = "STOPPED", 0
			return
		}
		d := h.length(it)
		if c.pos < d {
			return
		}
		c.pos -= d
		if c.single != nil || c.idx+1 >= len(c.queue) {
			c.state, c.pos, c.idx = "STOPPED", 0, 0
			return
		}
		c.idx++
	}
}

func (h *Sonos) members(c *speaker) []*speaker {
	var out []*speaker
	for _, s := range h.speakers {
		if s != c && s.coord == c {
			out = append(out, s)
		}
	}
	return out
}

// moveTransport hands the queue and what plays from one speaker to another.
func (h *Sonos) moveTransport(from, to *speaker) {
	h.settle(from)
	to.queue, to.single, to.idx, to.state, to.pos, to.since, to.shuffle =
		from.queue, from.single, from.idx, from.state, from.pos, from.since, from.shuffle
	if strings.HasPrefix(from.uri, "x-rincon-queue:") {
		to.uri = "x-rincon-queue:" + to.uuid + "#0"
	} else {
		to.uri = from.uri
	}
	from.queue, from.single, from.idx, from.state, from.pos, from.uri = nil, nil, 0, "STOPPED", 0, ""
}

// leave takes a speaker out of whatever group it is in, as a standalone
// room with nothing loaded. A coordinator that leaves hands its group to
// its first member.
func (h *Sonos) leave(s *speaker) {
	if s.coord != s {
		s.coord = s
		s.queue, s.single, s.uri, s.state, s.pos, s.idx = nil, nil, "", "STOPPED", 0, 0
		return
	}
	var next *speaker
	for _, m := range h.members(s) {
		if !m.invisible {
			next = m
			break
		}
	}
	if next == nil {
		return // alone already (its hidden satellites stay with it)
	}
	h.moveTransport(s, next)
	for _, m := range h.members(s) {
		if !m.invisible {
			m.coord = next
		}
	}
	next.coord = next
}

func (h *Sonos) join(s, target *speaker) {
	target = target.coord
	if s == target || s.coord == target {
		return
	}
	h.leave(s)
	s.coord = target
	for _, m := range h.members(s) { // its satellites follow
		m.coord = target
	}
}

// ---- HTTP ---------------------------------------------------------------

type soapFault struct {
	code int
	text string
}

func (h *Sonos) serve(s *speaker, w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	action := strings.Trim(r.Header.Get("SOAPAction"), `"`)
	urn, name, ok := strings.Cut(action, "#")
	if r.Method != http.MethodPost || !ok {
		http.Error(w, "not a SOAP call", http.StatusBadRequest)
		return
	}
	args := soapArgs(body)

	h.mu.Lock()
	h.calls = append(h.calls, s.name+" "+name)
	out, fault := h.dispatch(s, r.URL.Path, name, args)
	h.mu.Unlock()

	w.Header().Set("Content-Type", `text/xml; charset="utf-8"`)
	if fault != nil {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><s:Fault><faultcode>s:Client</faultcode><faultstring>UPnPError</faultstring><detail><UPnPError xmlns="urn:schemas-upnp-org:control-1-0"><errorCode>%d</errorCode><errorDescription>%s</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`,
			fault.code, esc(fault.text))
		return
	}
	var b strings.Builder
	b.WriteString(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>`)
	fmt.Fprintf(&b, `<u:%sResponse xmlns:u="%s">`, name, urn)
	for i := 0; i+1 < len(out); i += 2 {
		fmt.Fprintf(&b, "<%s>%s</%s>", out[i], esc(out[i+1]), out[i])
	}
	fmt.Fprintf(&b, `</u:%sResponse></s:Body></s:Envelope>`, name)
	_, _ = io.WriteString(w, b.String())
}

// soapArgs reads the arguments of a call: the children of the action
// element inside the body.
func soapArgs(body []byte) map[string]string {
	args := map[string]string{}
	dec := xml.NewDecoder(bytes.NewReader(body))
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return args
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 4 { // Envelope > Body > action > argument
				var v string
				if dec.DecodeElement(&v, &t) == nil {
					args[t.Name.Local] = v
				}
				depth--
			}
		case xml.EndElement:
			depth--
		}
	}
}

func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func sonosTime(d time.Duration) string {
	sec := int(d / time.Second)
	return fmt.Sprintf("%d:%02d:%02d", sec/3600, (sec/60)%60, sec%60)
}

func parseSonosTime(s string) time.Duration {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0
	}
	hh, _ := strconv.Atoi(parts[0])
	mm, _ := strconv.Atoi(parts[1])
	ss, _ := strconv.Atoi(parts[2])
	return time.Duration(hh)*time.Hour + time.Duration(mm)*time.Minute + time.Duration(ss)*time.Second
}

func (h *Sonos) dispatch(s *speaker, path, name string, a map[string]string) ([]string, *soapFault) {
	switch path {
	case "/ZoneGroupTopology/Control":
		if name == "GetZoneGroupState" {
			return []string{"ZoneGroupState", h.topologyXML()}, nil
		}
	case "/MusicServices/Control":
		if name == "ListAvailableServices" {
			return []string{
				"AvailableServiceDescriptorList", `<Services SchemaVersion="1"><Service Id="12" Name="Spotify" Version="1.1" Uri="https://example.invalid/smapi" SecureUri="https://example.invalid/smapi" ContainerType="MService" Capabilities="1"/></Services>`,
				"AvailableServiceTypeList", "3079",
			}, nil
		}
	case "/MediaRenderer/RenderingControl/Control":
		return h.rendering(s, name, a)
	case "/MediaRenderer/GroupRenderingControl/Control":
		return h.groupRendering(s, name, a)
	case "/MediaServer/ContentDirectory/Control":
		if name == "Browse" && a["ObjectID"] == "Q:0" {
			c := s.coord
			return []string{"Result", h.queueDIDL(c), "NumberReturned", strconv.Itoa(len(c.queue)),
				"TotalMatches", strconv.Itoa(len(c.queue)), "UpdateID", "1"}, nil
		}
	case "/MediaRenderer/AVTransport/Control":
		return h.transport(s, name, a)
	}
	return nil, &soapFault{401, "Invalid Action " + name}
}

func (h *Sonos) topologyXML() string {
	var b strings.Builder
	b.WriteString(`<ZoneGroupState><ZoneGroups>`)
	for _, c := range h.speakers {
		if c.coord != c {
			continue
		}
		fmt.Fprintf(&b, `<ZoneGroup Coordinator="%s" ID="%s:1">`, c.uuid, c.uuid)
		for _, m := range h.speakers {
			if m.coord != c {
				continue
			}
			inv := ""
			if m.invisible {
				inv = ` Invisible="1"`
			}
			fmt.Fprintf(&b, `<ZoneGroupMember UUID="%s" Location="%s/xml/device_description.xml" ZoneName="%s"%s/>`,
				m.uuid, m.srv.URL, esc(m.name), inv)
		}
		b.WriteString(`</ZoneGroup>`)
	}
	b.WriteString(`</ZoneGroups></ZoneGroupState>`)
	return b.String()
}

func (h *Sonos) queueDIDL(c *speaker) string {
	var b strings.Builder
	b.WriteString(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">`)
	for i, it := range c.queue {
		fmt.Fprintf(&b, `<item id="Q:0/%d" parentID="Q:0" restricted="true"><res>%s</res>`, i+1, esc(it.uri))
		if h.KeepMetadata {
			title, creator, album := didlFields(it.meta)
			fmt.Fprintf(&b, `<dc:title>%s</dc:title><dc:creator>%s</dc:creator><upnp:album>%s</upnp:album>`, esc(title), esc(creator), esc(album))
		}
		b.WriteString(`<upnp:class>object.item.audioItem.musicTrack</upnp:class></item>`)
	}
	b.WriteString(`</DIDL-Lite>`)
	return b.String()
}

func didlFields(meta string) (title, creator, album string) {
	var d struct {
		Item struct {
			Title   string `xml:"title"`
			Creator string `xml:"creator"`
			Album   string `xml:"album"`
		} `xml:"item"`
	}
	_ = xml.Unmarshal([]byte(meta), &d)
	return d.Item.Title, d.Item.Creator, d.Item.Album
}

func (h *Sonos) rendering(s *speaker, name string, a map[string]string) ([]string, *soapFault) {
	switch name {
	case "GetVolume":
		return []string{"CurrentVolume", strconv.Itoa(s.volume)}, nil
	case "SetVolume":
		v, err := strconv.Atoi(a["DesiredVolume"])
		if err != nil || v < 0 || v > 100 {
			return nil, &soapFault{402, "Invalid Args"}
		}
		s.volume = v
		return nil, nil
	case "GetMute":
		return []string{"CurrentMute", b01(s.mute)}, nil
	case "SetMute":
		s.mute = a["DesiredMute"] == "1"
		return nil, nil
	}
	return nil, &soapFault{401, "Invalid Action " + name}
}

func b01(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func (h *Sonos) groupRendering(s *speaker, name string, a map[string]string) ([]string, *soapFault) {
	if s.coord != s {
		return nil, &soapFault{701, "not the group coordinator"}
	}
	rooms := []*speaker{s}
	for _, m := range h.members(s) {
		if !m.invisible {
			rooms = append(rooms, m)
		}
	}
	avg := func() int {
		sum := 0
		for _, r := range rooms {
			sum += r.volume
		}
		return (sum + len(rooms)/2) / len(rooms)
	}
	switch name {
	case "SnapshotGroupVolume":
		return nil, nil
	case "GetGroupVolume":
		return []string{"CurrentVolume", strconv.Itoa(avg())}, nil
	case "SetGroupVolume":
		v, err := strconv.Atoi(a["DesiredVolume"])
		if err != nil || v < 0 || v > 100 {
			return nil, &soapFault{402, "Invalid Args"}
		}
		delta := v - avg()
		for _, r := range rooms {
			r.volume = min(100, max(0, r.volume+delta))
		}
		return nil, nil
	}
	return nil, &soapFault{401, "Invalid Action " + name}
}

func (h *Sonos) transport(s *speaker, name string, a map[string]string) ([]string, *soapFault) {
	// Two calls are for a member; every other is the coordinator's.
	switch name {
	case "SetAVTransportURI":
		if uri := a["CurrentURI"]; strings.HasPrefix(uri, "x-rincon:") {
			target := h.byUUID(strings.TrimPrefix(uri, "x-rincon:"))
			if target == nil {
				return nil, &soapFault{714, "Illegal MIME-Type"}
			}
			h.join(s, target)
			return nil, nil
		}
	case "BecomeCoordinatorOfStandaloneGroup":
		h.leave(s)
		return nil, nil
	}
	if s.coord != s {
		return nil, &soapFault{800, "not the group coordinator"}
	}
	h.settle(s)
	switch name {
	case "GetTransportInfo":
		return []string{"CurrentTransportState", s.state, "CurrentTransportStatus", "OK", "CurrentSpeed", "1"}, nil
	case "GetMediaInfo":
		return []string{"NrTracks", strconv.Itoa(len(s.queue)), "CurrentURI", s.uri, "CurrentURIMetaData", ""}, nil
	case "GetPositionInfo":
		it := s.current()
		if it == nil {
			return []string{"Track", "0", "TrackDuration", "0:00:00", "TrackMetaData", "", "TrackURI", "", "RelTime", "0:00:00"}, nil
		}
		track := 1
		if s.single == nil {
			track = s.idx + 1
		}
		return []string{"Track", strconv.Itoa(track), "TrackDuration", sonosTime(h.length(it)),
			"TrackMetaData", it.meta, "TrackURI", it.uri, "RelTime", sonosTime(s.pos)}, nil
	case "SetAVTransportURI":
		uri := a["CurrentURI"]
		switch {
		case strings.HasPrefix(uri, "x-rincon-queue:"):
			s.uri, s.single, s.idx, s.pos = uri, nil, 0, 0
		case TrackIDOf(uri) != "":
			s.uri, s.single, s.pos = uri, &queueItem{uri: uri, meta: a["CurrentURIMetaData"]}, 0
		default:
			return nil, &soapFault{714, "Illegal MIME-Type"}
		}
		if s.state == "PLAYING" {
			s.since = h.clock.Now()
		}
		return nil, nil
	case "Play":
		if s.current() == nil {
			return nil, &soapFault{701, "Transition not available"}
		}
		if s.state != "PLAYING" {
			s.state, s.since = "PLAYING", h.clock.Now()
		}
		return nil, nil
	case "Pause":
		if s.current() == nil {
			return nil, &soapFault{701, "Transition not available"}
		}
		s.state = "PAUSED_PLAYBACK"
		return nil, nil
	case "Stop":
		s.state, s.pos = "STOPPED", 0
		return nil, nil
	case "Next":
		if s.single != nil || s.idx+1 >= len(s.queue) {
			return nil, &soapFault{711, "Illegal seek target"}
		}
		s.idx, s.pos, s.since = s.idx+1, 0, h.clock.Now()
		return nil, nil
	case "Previous":
		if s.single != nil || s.idx == 0 {
			return nil, &soapFault{711, "Illegal seek target"}
		}
		s.idx, s.pos, s.since = s.idx-1, 0, h.clock.Now()
		return nil, nil
	case "Seek":
		switch a["Unit"] {
		case "REL_TIME":
			it := s.current()
			if it == nil {
				return nil, &soapFault{701, "Transition not available"}
			}
			t := parseSonosTime(a["Target"])
			if t >= h.length(it) {
				return nil, &soapFault{711, "Illegal seek target"}
			}
			s.pos, s.since = t, h.clock.Now()
		case "TRACK_NR":
			n, err := strconv.Atoi(a["Target"])
			if err != nil || n < 1 || n > len(s.queue) {
				return nil, &soapFault{711, "Illegal seek target"}
			}
			s.single, s.uri = nil, "x-rincon-queue:"+s.uuid+"#0"
			s.idx, s.pos, s.since = n-1, 0, h.clock.Now()
		default:
			return nil, &soapFault{710, "Seek mode not supported"}
		}
		return nil, nil
	case "SetPlayMode":
		s.shuffle = strings.HasPrefix(a["NewPlayMode"], "SHUFFLE")
		return nil, nil
	case "GetTransportSettings":
		mode := "NORMAL"
		if s.shuffle {
			mode = "SHUFFLE_NOREPEAT"
		}
		return []string{"PlayMode", mode, "RecQualityMode", "NOT_IMPLEMENTED"}, nil
	case "RemoveAllTracksFromQueue":
		s.queue, s.idx = nil, 0
		if s.single == nil {
			s.state, s.pos = "STOPPED", 0
		}
		return nil, nil
	case "AddURIToQueue":
		var items []queueItem
		uri := a["EnqueuedURI"]
		switch {
		case TrackIDOf(uri) != "":
			items = []queueItem{{uri: uri, meta: a["EnqueuedURIMetaData"]}}
		case strings.HasPrefix(uri, "x-rincon-cpcontainer:"):
			ids, ok := h.Containers[containerKey(uri)]
			if !ok {
				return nil, &soapFault{714, "Illegal MIME-Type"}
			}
			for _, id := range ids {
				items = append(items, queueItem{uri: "x-sonos-spotify:spotify%3atrack%3a" + id + "?sid=12&flags=8232&sn=1"})
			}
		default:
			return nil, &soapFault{714, "Illegal MIME-Type"}
		}
		at := len(s.queue)
		if n, _ := strconv.Atoi(a["DesiredFirstTrackNumberEnqueued"]); n >= 1 && n <= len(s.queue) {
			at = n - 1
		} else if a["EnqueueAsNext"] == "1" && len(s.queue) > 0 {
			at = s.idx + 1
		}
		s.queue = append(s.queue[:at:at], append(items, s.queue[at:]...)...)
		if at <= s.idx && len(s.queue) > len(items) && s.single == nil && s.uri != "" {
			s.idx += len(items)
		}
		return []string{"FirstTrackNumberEnqueued", strconv.Itoa(at + 1), "NumTracksAdded", strconv.Itoa(len(items)),
			"NewQueueLength", strconv.Itoa(len(s.queue))}, nil
	case "RemoveTrackFromQueue":
		n, err := strconv.Atoi(strings.TrimPrefix(a["ObjectID"], "Q:0/"))
		if err != nil || n < 1 || n > len(s.queue) {
			return nil, &soapFault{402, "Invalid Args"}
		}
		i := n - 1
		s.queue = append(s.queue[:i:i], s.queue[i+1:]...)
		switch {
		case i < s.idx:
			s.idx--
		case i == s.idx:
			s.pos, s.since = 0, h.clock.Now()
			if s.idx >= len(s.queue) {
				s.idx, s.state = 0, "STOPPED"
			}
		}
		return nil, nil
	case "ReorderTracksInQueue":
		from, err1 := strconv.Atoi(a["StartingIndex"])
		before, err2 := strconv.Atoi(a["InsertBefore"])
		if err1 != nil || err2 != nil || from < 1 || from > len(s.queue) || before < 1 || before > len(s.queue)+1 || a["NumberOfTracks"] != "1" {
			return nil, &soapFault{402, "Invalid Args"}
		}
		playing := s.idx
		it := s.queue[from-1]
		rest := append(s.queue[:from-1:from-1], s.queue[from:]...)
		to := before - 1
		if from < before {
			to--
		}
		s.queue = append(rest[:to:to], append([]queueItem{it}, rest[to:]...)...)
		// Keep playing the same track.
		switch {
		case playing == from-1:
			s.idx = to
		case from-1 < playing && to >= playing:
			s.idx--
		case from-1 > playing && to <= playing:
			s.idx++
		}
		return nil, nil
	case "DelegateGroupCoordinationTo":
		next := h.byUUID(a["NewCoordinator"])
		if next == nil || next.coord != s || next == s {
			return nil, &soapFault{1023, "the new coordinator is not in this group"}
		}
		h.moveTransport(s, next)
		for _, m := range h.members(s) {
			if m != next && !(m.invisible && m.name == s.name) {
				m.coord = next
			}
		}
		next.coord = next
		if a["RejoinGroup"] == "1" {
			s.coord = next
			for _, m := range h.members(s) {
				m.coord = next
			}
		}
		return nil, nil
	}
	return nil, &soapFault{401, "Invalid Action " + name}
}

// containerKey turns a container URI into "spotify:playlist:<id>".
func containerKey(uri string) string {
	u := strings.TrimPrefix(uri, "x-rincon-cpcontainer:")
	if i := strings.Index(u, "?"); i >= 0 {
		u = u[:i]
	}
	u = strings.ReplaceAll(strings.ReplaceAll(u, "%3a", ":"), "%3A", ":")
	if i := strings.Index(u, "spotify:"); i >= 0 {
		u = u[i:]
	}
	return u
}
