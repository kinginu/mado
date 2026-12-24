package proto

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestBrowserFramesRoundTrip(t *testing.T) {
	frames := []Frame{
		&BrowserStatus{Users: []BrowserUser{{User: "a@example.org", State: BrowserRunning}}},
		&BrowserStart{RequestID: "r", User: "u", BrowserSessionID: "b", SessionID: "s", Control: ControlAgent,
			Policy: BrowserPolicy{Deny: []string{"example.com"}}},
		&BrowserStop{RequestID: "r", User: "u", ClearProfile: true},
		&BrowserAction{RequestID: "r", User: "u", BrowserSessionID: "b", Action: "click", Args: json.RawMessage(`{"ref":"e1"}`),
			Approved: &BrowserApproved{ApprovalID: "a", Fingerprint: "f"}},
		&BrowserQuery{RequestID: "r", User: "u", Kind: QueryDestinations},
		&BrowserResult{RequestID: "r", Code: BrowserNeedsApproval, Pending: &BrowserPending{Class: "payment", Crop: []byte{1, 2}}},
		&BrowserEvent{BrowserSessionID: "b", Kind: EvNavigated, Host: "example.com", Secure: true},
		&BrowserControl{BrowserSessionID: "b", User: "u", Control: ControlHuman},
		&BrowserCast{BrowserSessionID: "b", User: "u", On: true, MaxWidth: 1280, Quality: 60},
		&BrowserInput{BrowserSessionID: "b", User: "u", Events: []InputEvent{{Kind: InText, Text: "東京"}}},
	}
	for _, f := range frames {
		b, err := Encode(f)
		if err != nil {
			t.Fatal(err)
		}
		g, err := Decode(b)
		if err != nil {
			t.Fatal(err)
		}
		HeaderOf(g).TS = HeaderOf(f).TS
		if !reflect.DeepEqual(f, g) {
			t.Errorf("%T: got %+v want %+v", f, g, f)
		}
	}
}

func TestMediaRoundTrip(t *testing.T) {
	payload := bytes.Repeat([]byte{0xff, 0xd8, 0x00}, 40000)
	h := MediaHeader{BrowserSessionID: "b", Seq: 7, Width: 1280, Height: 800, DeviceWidth: 1280, DeviceHeight: 800}
	b, err := EncodeMedia(MediaFrame, h, payload)
	if err != nil {
		t.Fatal(err)
	}
	k, g, p, err := DecodeMedia(b)
	if err != nil || k != MediaFrame || g != h || !bytes.Equal(p, payload) {
		t.Fatalf("got %d %+v %d bytes %v", k, g, len(p), err)
	}
	for _, bad := range [][]byte{nil, {1}, {9, 0, 2, '{', '}'}, {1, 0xff, 0xff}} {
		if _, _, _, err := DecodeMedia(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := EncodeMedia(MediaFrame, h, make([]byte, MaxMediaPayload+1)); err == nil {
		t.Error("accepted an oversized payload")
	}
}
