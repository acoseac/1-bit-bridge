package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// readStatewireGolden reads a golden of the shared listening state contract
// (B1041), which the app's mirror copies with PROTOCOL.md.
func readStatewireGolden(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("statewire", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// compactJSON is raw with its insignificant white space removed: the bytes
// encoding/json writes for the same value in the same order.
func compactJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// historyReadEventBaseDTO is historyReadEventDTO as the base declared it,
// before B1041 PR 1 appended historyEventId: the shape an app that predates
// the field decodes the feed into.
type historyReadEventBaseDTO struct {
	Path         string             `json:"path"`
	StartedAt    int64              `json:"startedAt"`
	DurationUsed float64            `json:"durationUsed"`
	Codec        string             `json:"codec,omitempty"`
	VariantID    string             `json:"variantId,omitempty"`
	OutputTarget *hardwareTargetDTO `json:"outputTarget,omitempty"`
	DeviceID     string             `json:"deviceId,omitempty"`
	DeviceName   string             `json:"deviceName,omitempty"`
}

// TestTheHistoryFeedCarriesAnEventsIDOnlyWhereItHasOne: the read feed of
// history-identified.json, a page mixing identified events with an ordinary
// one, is historyListResponse both ways, historyEventId last in each event
// and absent from the event that has none; and a decoder that predates the
// field reads every other member of every event, its UnixNano starts whole.
func TestTheHistoryFeedCarriesAnEventsIDOnlyWhereItHasOne(t *testing.T) {
	var golden struct {
		Feed json.RawMessage `json:"feed"`
	}
	if err := json.Unmarshal(readStatewireGolden(t, "history-identified.json"), &golden); err != nil {
		t.Fatal(err)
	}
	desk := &hardwareTargetDTO{InterfaceType: "USB-DAC", DeviceName: "Desk DAC", OutputRate: 176400, IsDoP: true}
	want := historyListResponse{Events: []historyReadEventDTO{
		{Path: "Other/05.flac", StartedAt: 1765800300000000001, DurationUsed: 12.5, Codec: "ALAC",
			DeviceID: "2baf1f40105d9501", DeviceName: "Desk Phone", HistoryEventID: "6db4c5d6-e7f8-4091-882a-c4d5e6f70819"},
		{Path: "Artist/Album/02 Track.dsf", StartedAt: 1765432200000000001, DurationUsed: 0, DeviceID: "ffe1b1e1d2668c92"},
		{Path: "Artist/Album/01 Track.flac", StartedAt: 1765800000123456001, DurationUsed: 31.25, Codec: "FLAC", VariantID: "v24",
			OutputTarget: desk, DeviceID: "2baf1f40105d9501", DeviceName: "Desk Phone", HistoryEventID: "4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7"},
	}}

	dec := json.NewDecoder(bytes.NewReader(golden.Feed))
	dec.DisallowUnknownFields()
	var got historyListResponse
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("the feed does not decode strictly: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the feed decodes as\n %+v\nwant\n %+v", got, want)
	}
	if enc, err := json.Marshal(want); err != nil || !bytes.Equal(enc, compactJSON(t, golden.Feed)) {
		t.Errorf("the feed encodes as\n %s (%v)\nwant the golden's\n %s", enc, err, compactJSON(t, golden.Feed))
	}

	var keys struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(golden.Feed, &keys); err != nil {
		t.Fatal(err)
	}
	for i, ev := range keys.Events {
		if _, has := ev["historyEventId"]; has != (want.Events[i].HistoryEventID != "") {
			t.Errorf("event %d: historyEventId present %v, want it only where the event has an ID", i, has)
		}
	}

	var old struct {
		Events     []historyReadEventBaseDTO `json:"events"`
		NextCursor int64                     `json:"nextCursor"`
	}
	if err := json.Unmarshal(golden.Feed, &old); err != nil {
		t.Fatalf("a decoder that predates the field cannot read the feed: %v", err)
	}
	if len(old.Events) != len(want.Events) || old.NextCursor != want.NextCursor {
		t.Fatalf("a decoder that predates the field reads %d events, cursor %d", len(old.Events), old.NextCursor)
	}
	for i, e := range want.Events {
		base := historyReadEventBaseDTO{Path: e.Path, StartedAt: e.StartedAt, DurationUsed: e.DurationUsed, Codec: e.Codec,
			VariantID: e.VariantID, OutputTarget: e.OutputTarget, DeviceID: e.DeviceID, DeviceName: e.DeviceName}
		if !reflect.DeepEqual(old.Events[i], base) {
			t.Errorf("event %d reads as %+v to a decoder that predates the field, want %+v", i, old.Events[i], base)
		}
	}
}

// TestTheLegacyHistoryGoldenIsWhatTheBridgeServes drives history-legacy.json
// through the real handler: each upload as its device, answered with the
// golden's status and exact bytes, then the device's name registered, then
// each read of the feed, answered with the golden's exact bytes. The golden
// is the app's copy of what the ordinary upload and feed send today, and
// stays so beside the identified ones.
func TestTheLegacyHistoryGoldenIsWhatTheBridgeServes(t *testing.T) {
	var g struct {
		Uploads []struct {
			Device string          `json:"device"`
			Status int             `json:"status"`
			Answer json.RawMessage `json:"answer"`
			Body   json.RawMessage `json:"body"`
		} `json:"uploads"`
		DeviceNames []struct {
			Device  string `json:"device"`
			TokenID string `json:"tokenId"`
			Name    string `json:"name"`
		} `json:"deviceNames"`
		Reads []struct {
			Query  string          `json:"query"`
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"reads"`
	}
	dec := json.NewDecoder(bytes.NewReader(readStatewireGolden(t, "history-legacy.json")))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		t.Fatal(err)
	}
	if len(g.Uploads) != 2 || len(g.DeviceNames) != 1 || len(g.Reads) != 5 {
		t.Fatalf("history-legacy.json holds %d uploads, %d names and %d reads, want 2, 1 and 5",
			len(g.Uploads), len(g.DeviceNames), len(g.Reads))
	}
	token, dt, srv, store := newHistoryTestServer(t)
	if g.Uploads[0].Device != dt {
		t.Fatalf("the golden's first device is %q, the test server's %q", g.Uploads[0].Device, dt)
	}
	for _, u := range g.Uploads {
		resp := doReq(t, srv, http.MethodPost, "/v1/history/batch", token, u.Device, string(u.Body))
		want := string(compactJSON(t, u.Answer)) + "\n"
		if got := readBodyString(t, resp); resp.StatusCode != u.Status || got != want {
			t.Errorf("device %s's upload = %d %q, want %d %q", u.Device, resp.StatusCode, got, u.Status, want)
		}
	}
	for _, d := range g.DeviceNames {
		if err := store.UpsertDeviceRegistration(context.Background(), d.Device, d.TokenID, d.Name); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range g.Reads {
		resp := doReq(t, srv, http.MethodGet, "/v1/history"+r.Query, token, "", "")
		want := string(compactJSON(t, r.Body)) + "\n"
		if got := readBodyString(t, resp); resp.StatusCode != r.Status || got != want {
			t.Errorf("GET /v1/history%s = %d\n got: %s\nwant: %s", r.Query, resp.StatusCode, got, want)
		}
	}
}
