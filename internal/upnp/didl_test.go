package upnp

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/dlna"
)

// wrapBrowse builds a Browse SOAP response with the DIDL document
// entity-escaped inside <Result>, exactly as a server emits it — so the
// test exercises the real two-pass un-escape (SOAP Result, then DIDL).
func wrapBrowse(didl string, numberReturned, totalMatches int) []byte {
	var esc bytes.Buffer
	_ = xml.EscapeText(&esc, []byte(didl))
	return []byte(`<?xml version="1.0"?>` +
		`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body>` +
		`<u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">` +
		`<Result>` + esc.String() + `</Result>` +
		fmt.Sprintf(`<NumberReturned>%d</NumberReturned><TotalMatches>%d</TotalMatches><UpdateID>1</UpdateID>`,
			numberReturned, totalMatches) +
		`</u:BrowseResponse></s:Body></s:Envelope>`)
}

// TestVerifyXMLDepth pins B16: the iterative depth pre-scan accepts input up
// to maxXMLDepth and rejects anything deeper BEFORE the recursive decode runs.
// A malformed payload is NOT this pass's concern — it returns nil so the real
// decoder surfaces the canonical parse error.
func TestVerifyXMLDepth(t *testing.T) {
	nested := func(depth int) string {
		return strings.Repeat("<a>", depth) + strings.Repeat("</a>", depth)
	}
	if err := verifyXMLDepth(strings.NewReader(nested(10)), maxXMLDepth); err != nil {
		t.Fatalf("shallow doc: %v", err)
	}
	// depth == maxXMLDepth is accepted (only "exceeds" rejects).
	if err := verifyXMLDepth(strings.NewReader(nested(maxXMLDepth)), maxXMLDepth); err != nil {
		t.Fatalf("at-limit doc: %v", err)
	}
	if err := verifyXMLDepth(strings.NewReader(nested(maxXMLDepth+1)), maxXMLDepth); !errors.Is(err, ErrXMLTooDeep) {
		t.Fatalf("over-limit doc: got %v, want ErrXMLTooDeep", err)
	}
	// Malformed input passes through (real decode reports it).
	if err := verifyXMLDepth(strings.NewReader("<a><b></a>"), maxXMLDepth); err != nil {
		t.Fatalf("malformed input must not be rejected here: %v", err)
	}
}

// TestParseDIDL_RejectsDeeplyNested pins the depth guard end-to-end through the
// DIDL parser: a hostile payload nested past the cap is refused with
// ErrXMLTooDeep rather than driving unbounded recursion in the decoder.
func TestParseDIDL_RejectsDeeplyNested(t *testing.T) {
	deep := "<DIDL-Lite>" + strings.Repeat("<c>", maxXMLDepth) + strings.Repeat("</c>", maxXMLDepth) + "</DIDL-Lite>"
	if _, err := parseDIDL(deep); !errors.Is(err, ErrXMLTooDeep) {
		t.Fatalf("deeply-nested DIDL: got %v, want ErrXMLTooDeep", err)
	}
}

// TestParseBrowseResponse_RejectsDeeplyNested pins the same guard on the SOAP
// envelope decode path.
func TestParseBrowseResponse_RejectsDeeplyNested(t *testing.T) {
	deep := "<Envelope><Body>" + strings.Repeat("<x>", maxXMLDepth) + strings.Repeat("</x>", maxXMLDepth) + "</Body></Envelope>"
	if _, err := ParseBrowseResponse([]byte(deep)); !errors.Is(err, ErrXMLTooDeep) {
		t.Fatalf("deeply-nested SOAP: got %v, want ErrXMLTooDeep", err)
	}
}

func TestParseDIDL_RootContainers(t *testing.T) {
	// The validated 2Go root under Browse Folders' parent.
	didl := `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/">` +
		`<container id="64" parentID="0" childCount="2"><dc:title>Browse Folders</dc:title><upnp:class>object.container.storageFolder</upnp:class></container>` +
		`<container id="1" parentID="0" childCount="7"><dc:title>Music</dc:title><upnp:class>object.container.storageFolder</upnp:class></container>` +
		`</DIDL-Lite>`
	res, err := parseDIDL(didl)
	if err != nil {
		t.Fatalf("parseDIDL: %v", err)
	}
	if len(res.Items) != 0 || len(res.Containers) != 2 {
		t.Fatalf("got %d containers / %d items; want 2 / 0", len(res.Containers), len(res.Items))
	}
	if res.Containers[0].ID != "64" || res.Containers[0].Title != "Browse Folders" || res.Containers[0].ChildCount != 2 {
		t.Fatalf("container[0] = %+v", res.Containers[0])
	}
	if res.Containers[0].Class != "object.container.storageFolder" {
		t.Fatalf("container[0].Class = %q", res.Containers[0].Class)
	}
	if res.Containers[1].Title != "Music" || res.Containers[1].ChildCount != 7 {
		t.Fatalf("container[1] = %+v", res.Containers[1])
	}
}

func TestParseDIDL_RealItem_AllFields(t *testing.T) {
	// Verbatim shape captured from the live 2Go ("Browse Folders" leaf).
	didl := `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/" xmlns:dlna="urn:schemas-dlna-org:metadata-1-0/">` +
		`<item id="64$0$C7$1$0" parentID="64$0$C7$1">` +
		`<dc:title>What's Up?</dc:title>` +
		`<upnp:class>object.item.audioItem.musicTrack</upnp:class>` +
		`<dc:creator>4 Non Blondes</dc:creator>` +
		`<dc:date>2019-01-01</dc:date>` +
		`<upnp:artist>4 Non Blondes</upnp:artist>` +
		`<upnp:album>What's Up?</upnp:album>` +
		`<upnp:originalTrackNumber>1</upnp:originalTrackNumber>` +
		`<res size="34486815" duration="0:04:52.162" bitrate="944326" sampleFrequency="44100" nrAudioChannels="2" protocolInfo="http-get:*:audio/x-flac:*">http://192.168.0.62:8200/MediaItems/64.flac</res>` +
		`<upnp:albumArtURI dlna:profileID="JPEG_TN">http://192.168.0.62:8200/AlbumArt/2-25.jpg</upnp:albumArtURI>` +
		`</item></DIDL-Lite>`
	res, err := parseDIDL(didl)
	if err != nil {
		t.Fatalf("parseDIDL: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("got %d items; want 1", len(res.Items))
	}
	it := res.Items[0]
	checks := []struct {
		field string
		got   any
		want  any
	}{
		{"ID", it.ID, "64$0$C7$1$0"},
		{"ParentID", it.ParentID, "64$0$C7$1"},
		{"Title", it.Title, "What's Up?"},
		{"Artist", it.Artist, "4 Non Blondes"},
		{"Album", it.Album, "What's Up?"},
		{"Creator", it.Creator, "4 Non Blondes"},
		{"Class", it.Class, "object.item.audioItem.musicTrack"},
		{"Date", it.Date, "2019-01-01"},
		{"TrackNumber", it.TrackNumber, 1},
		{"Res", it.Res, "http://192.168.0.62:8200/MediaItems/64.flac"},
		{"ProtocolInfo", it.ProtocolInfo, "http-get:*:audio/x-flac:*"},
		{"Size", it.Size, int64(34486815)},
		{"Duration", it.Duration, "0:04:52.162"},
		{"SampleRate", it.SampleRate, 44100},
		{"Channels", it.Channels, 2},
		{"AlbumArtURI", it.AlbumArtURI, "http://192.168.0.62:8200/AlbumArt/2-25.jpg"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v; want %v", c.field, c.got, c.want)
		}
	}
	if it.BitsPerSample != 0 {
		t.Errorf("BitsPerSample = %d; want 0 (absent for FLAC)", it.BitsPerSample)
	}
}

// TestParseDIDL_ReadsBothArtistCreditsByRole: an item may name its artists in
// several elements, and only a role says which of them is the album's. Each
// case holds the track's credit and the album's.
func TestParseDIDL_ReadsBothArtistCreditsByRole(t *testing.T) {
	plain := func(name string) string { return `<upnp:artist>` + name + `</upnp:artist>` }
	as := func(role, name string) string {
		return `<upnp:artist role="` + role + `">` + name + `</upnp:artist>`
	}
	for _, c := range []struct{ name, elements, artist, albumArtist string }{
		{"a name, then the album's artist",
			plain("Ana") + as("AlbumArtist", "Various Artists"), "Ana", "Various Artists"},
		{"the album's artist, then a name",
			as("AlbumArtist", "Various Artists") + plain("Ana"), "Ana", "Various Artists"},
		{"a Performer, then a name", as("Performer", "Bo") + plain("Ana"), "Ana", ""},
		{"a name, then a Performer", plain("Ana") + as("Performer", "Bo"), "Ana", ""},
		{"a Performer, then the album's artist",
			as("Performer", "Ana") + as("AlbumArtist", "Various Artists"), "Ana", "Various Artists"},
		{"the album's artist, then a Performer",
			as("AlbumArtist", "Various Artists") + as("Performer", "Ana"), "Ana", "Various Artists"},
		{"an unknown role, then the album's artist",
			as("Author", "Ana") + as("AlbumArtist", "Various Artists"), "Ana", "Various Artists"},
		{"the album's artist, then an unknown role",
			as("AlbumArtist", "Various Artists") + as("Author", "Ana"), "Ana", "Various Artists"},
		{"an unknown role, then an empty name", as("Author", "Ana") + plain(""), "Ana", ""},
		{"several names", plain("Ana") + plain("Bo") + plain("Cy"), "Ana; Bo; Cy", ""},
		{"several Performers", as("Performer", "Ana") + as("Performer", "Bo"), "Ana; Bo", ""},
		{"several artists of the album",
			plain("Cy") + as("AlbumArtist", "Ana") + as("AlbumArtist", "Bo"), "Cy", "Ana; Bo"},
		{"several unknown roles", as("Author", "Ana") + as("Composer", "Bo"), "Bo", ""},
		{"a name repeated within each credit",
			plain("Ana") + plain("Bo") + plain(" Ana ") + as("AlbumArtist", "Cy") + as("AlbumArtist", "Cy"),
			"Ana; Bo", "Cy"},
		{"a name in both credits", plain("Ana") + plain("Bo") + as("AlbumArtist", "Ana"), "Ana; Bo", "Ana"},
		{"roles in another letter case and with spaces",
			as(" PERFORMER ", "Ana") + as(" albumartist ", "Bo"), "Ana", "Bo"},
		{"a Performer in another letter case, then an unknown role",
			as("PERFORMER", "Ana") + as("Author", "Bo"), "Ana", ""},
		{"a role of spaces is no role", as(" ", "Ana") + as("Performer", "Bo"), "Ana", ""},
		{"an empty name after a name", plain("Ana") + plain(" ") + as("AlbumArtist", ""), "Ana", ""},
		{"names with an escaped character",
			plain("Ana &amp; Bo") + as("AlbumArtist", "Cy &amp; Di"), "Ana & Bo", "Cy & Di"},
		{"a name is never split at a semicolon or a comma",
			plain("Ana; Bo") + plain("Ana") + as("AlbumArtist", "Cy, Di") + as("AlbumArtist", "Cy"),
			"Ana; Bo; Ana", "Cy, Di; Cy"},
		{"only the album's artist", as("AlbumArtist", "Ana"), "Ana", "Ana"},
		{"only the album's artists", as("AlbumArtist", "Ana") + as("AlbumArtist", "Bo"), "Ana; Bo", "Ana; Bo"},
		{"only an unknown role", as("Author", "Ana"), "Ana", ""},
		{"no artist, only a creator", `<dc:creator>Ana</dc:creator>`, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, err := parseDIDL(`<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">` +
				`<item id="1" parentID="0"><dc:title>T</dc:title>` + c.elements + `</item></DIDL-Lite>`)
			if err != nil {
				t.Fatalf("parseDIDL: %v", err)
			}
			if len(res.Items) != 1 {
				t.Fatalf("got %d items; want 1", len(res.Items))
			}
			if it := res.Items[0]; it.Artist != c.artist || it.AlbumArtist != c.albumArtist {
				t.Errorf("artist %q, album artist %q; want %q, %q", it.Artist, it.AlbumArtist, c.artist, c.albumArtist)
			}
		})
	}
}

// TestParseDIDL_ReadsBackTheCreditsOurServerWrites: a bridge that reads
// another bridge's MediaServer gets both credits that one wrote.
func TestParseDIDL_ReadsBackTheCreditsOurServerWrites(t *testing.T) {
	track := dlna.TrackInfo{
		TrackID: "t1", Title: "One", Artist: "Ana & Bo", AlbumArtist: "Various Artists",
		Album: "Compilation", FileExtension: ".flac", Size: 999,
	}
	item := track.DIDLItem(dlna.DIDLItemOpts{TrackBase: "http://h:7790", ParentID: "0"})
	res, err := parseDIDL(dlna.WrapDIDLLite(item))
	if err != nil {
		t.Fatalf("parseDIDL: %v", err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("got %d items; want 1", len(res.Items))
	}
	if it := res.Items[0]; it.Artist != track.Artist || it.AlbumArtist != track.AlbumArtist {
		t.Errorf("artist %q, album artist %q; want %q, %q", it.Artist, it.AlbumArtist, track.Artist, track.AlbumArtist)
	}
}

func TestParseBrowseResponse_RoundTrip(t *testing.T) {
	didl := `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/">` +
		`<item id="x1" parentID="0"><dc:title>Lilac Wine</dc:title>` +
		`<res protocolInfo="http-get:*:audio/x-dsf:*" size="192389345">http://192.168.0.62:8200/MediaItems/6936.dsf</res></item>` +
		`</DIDL-Lite>`
	res, err := ParseBrowseResponse(wrapBrowse(didl, 1, 1))
	if err != nil {
		t.Fatalf("ParseBrowseResponse: %v", err)
	}
	if res.NumberReturned != 1 || res.TotalMatches != 1 {
		t.Fatalf("counts = %d/%d; want 1/1", res.NumberReturned, res.TotalMatches)
	}
	if len(res.Items) != 1 || res.Items[0].Res != "http://192.168.0.62:8200/MediaItems/6936.dsf" {
		t.Fatalf("items = %+v", res.Items)
	}
	if res.Items[0].ProtocolInfo != "http-get:*:audio/x-dsf:*" || res.Items[0].Size != 192389345 {
		t.Fatalf("DSF res = %+v", res.Items[0])
	}
}

func TestParseBrowseResponse_DoubleEscapedTitle(t *testing.T) {
	// Title with '&' is single-escaped in the DIDL; wrapBrowse escapes
	// the whole DIDL again. The two un-escape passes must compose to the
	// literal "Rock & Roll".
	didl := `<DIDL-Lite xmlns:dc="http://purl.org/dc/elements/1.1/"><item id="1" parentID="0"><dc:title>Rock &amp; Roll</dc:title></item></DIDL-Lite>`
	res, err := ParseBrowseResponse(wrapBrowse(didl, 1, 1))
	if err != nil {
		t.Fatalf("ParseBrowseResponse: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Title != "Rock & Roll" {
		t.Fatalf("title = %q; want %q", res.Items[0].Title, "Rock & Roll")
	}
}

func TestParseBrowseResponse_Fault(t *testing.T) {
	fault := []byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body>` +
		`<s:Fault><faultcode>s:Client</faultcode><detail><UPnPError><errorCode>701</errorCode>` +
		`<errorDescription>No such object</errorDescription></UPnPError></detail></s:Fault>` +
		`</s:Body></s:Envelope>`)
	_, err := ParseBrowseResponse(fault)
	if !errors.Is(err, ErrSOAPFault) {
		t.Fatalf("err = %v; want ErrSOAPFault", err)
	}
}

func TestParseBrowseResponse_LowercaseFault(t *testing.T) {
	// A loose server that emits a lowercase <s:fault> must still surface as
	// ErrSOAPFault, not a falsely-empty result.
	fault := []byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body>` +
		`<s:fault><faultcode>s:Client</faultcode></s:fault>` +
		`</s:Body></s:Envelope>`)
	_, err := ParseBrowseResponse(fault)
	if !errors.Is(err, ErrSOAPFault) {
		t.Fatalf("err = %v; want ErrSOAPFault", err)
	}
}

func TestParseSystemUpdateID_LowercaseFault(t *testing.T) {
	fault := []byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body>` +
		`<s:fault><faultcode>s:Client</faultcode></s:fault>` +
		`</s:Body></s:Envelope>`)
	_, err := parseSystemUpdateID(fault)
	if !errors.Is(err, ErrSOAPFault) {
		t.Fatalf("err = %v; want ErrSOAPFault", err)
	}
}

func TestParseBrowseResponse_MissingResponse(t *testing.T) {
	empty := []byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body></s:Body></s:Envelope>`)
	_, err := ParseBrowseResponse(empty)
	if !errors.Is(err, ErrMissingResponseElement) {
		t.Fatalf("err = %v; want ErrMissingResponseElement", err)
	}
}

func TestParseDIDL_Empty(t *testing.T) {
	res, err := parseDIDL("")
	if err != nil {
		t.Fatalf("parseDIDL(empty): %v", err)
	}
	if len(res.Containers) != 0 || len(res.Items) != 0 {
		t.Fatalf("empty DIDL produced %d/%d", len(res.Containers), len(res.Items))
	}
}

func TestPickAudioRes_PrefersAudioMIME(t *testing.T) {
	// A non-audio res first (e.g. a thumbnail), then the audio res:
	// the audio one must win.
	res := []didlRes{
		{ProtocolInfo: "http-get:*:image/jpeg:*", URL: "http://h/thumb.jpg"},
		{ProtocolInfo: "http-get:*:audio/x-flac:*", URL: "http://h/MediaItems/1.flac"},
	}
	r, ok := pickAudioRes(res)
	if !ok || r.URL != "http://h/MediaItems/1.flac" {
		t.Fatalf("pickAudioRes = (%+v, %v); want the FLAC res", r, ok)
	}
}

func TestPickAudioRes_FallsBackToFirstNonEmpty(t *testing.T) {
	res := []didlRes{
		{ProtocolInfo: "", URL: ""},
		{ProtocolInfo: "http-get:*:application/octet-stream:*", URL: "http://h/MediaItems/2.bin"},
	}
	r, ok := pickAudioRes(res)
	if !ok || r.URL != "http://h/MediaItems/2.bin" {
		t.Fatalf("pickAudioRes = (%+v, %v); want the octet-stream fallback", r, ok)
	}
}
