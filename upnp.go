package spot

import (
	"context"
	"encoding/xml"
	"fmt"
	"strings"
)

// Small helpers over soapCall for the newer speaker calls (rooms.go,
// handoff.go, state.go): one line per UPnP action instead of a hand-written
// envelope each. The older calls in sonos.go keep their literal envelopes.

// A upnpService is one control endpoint of a speaker.
type upnpService struct {
	path string // control path
	urn  string // service type
}

var (
	svcAVTransport = upnpService{"/MediaRenderer/AVTransport/Control", "urn:schemas-upnp-org:service:AVTransport:1"}
	svcRendering   = upnpService{"/MediaRenderer/RenderingControl/Control", "urn:schemas-upnp-org:service:RenderingControl:1"}
	svcGroupRender = upnpService{"/MediaRenderer/GroupRenderingControl/Control", "urn:schemas-upnp-org:service:GroupRenderingControl:1"}
)

// upnp runs one action on a speaker. kv are argument names and values in
// order; values are escaped here. InstanceID 0 is added first, as every
// action of these services takes it.
func upnp(ctx context.Context, host string, svc upnpService, action string, kv ...string) ([]byte, error) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	b.WriteString(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">` + "\n")
	fmt.Fprintf(&b, `<s:Body><u:%s xmlns:u="%s"><InstanceID>0</InstanceID>`, action, svc.urn)
	for i := 0; i+1 < len(kv); i += 2 {
		fmt.Fprintf(&b, "<%s>%s</%s>", kv[i], escapeXML(kv[i+1]), kv[i])
	}
	fmt.Fprintf(&b, "</u:%s></s:Body>\n</s:Envelope>", action)
	raw, err := soapCall(ctx, host, svc.path, svc.urn+"#"+action, b.String())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", action, err)
	}
	return raw, nil
}

// soapField returns the text of the first element named name (any
// namespace) in a SOAP answer, "" when there is none.
func soapField(raw []byte, name string) string {
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	for {
		tok, err := dec.Token()
		if err != nil {
			return ""
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != name {
			continue
		}
		var text string
		if err := dec.DecodeElement(&text, &start); err != nil {
			return ""
		}
		return text
	}
}

// msToSonosTime renders milliseconds as the h:mm:ss a speaker seeks to.
func msToSonosTime(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	s := ms / 1000
	return fmt.Sprintf("%d:%02d:%02d", s/3600, (s/60)%60, s%60)
}
