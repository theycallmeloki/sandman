package events

import (
	"errors"
	"testing"

	"sandman/client"
)

func TestSubscriptionPositions(t *testing.T) {
	meta := Meta{LogID: "log", Epoch: 1, HeadSeq: 8}
	all := []Envelope{{ID: "a", Seq: 7}, {ID: "b", Seq: 8}}
	for from, want := range map[string]int64{"": 8, "head": 8, "beginning": 6, "seq:7": 7, EncodeCursor(meta, 7, "filter"): 7} {
		raw, err := SubscriptionCursor(meta, all, from, "")
		if err != nil || raw != EncodeCursor(meta, want, "") {
			t.Errorf("from %q: %q %v", from, raw, err)
		}
	}
	expired := EncodeCursor(meta, 5, "filter")
	_, err := Acknowledgement(meta, all, expired)
	var floor *ExpiredCursorError
	if !errors.As(err, &floor) || floor.OldestAvailableCursor != EncodeCursor(meta, 6, "filter") {
		t.Fatalf("expired cursor: %v", err)
	}
	if _, err := Acknowledgement(meta, all, EncodeCursor(meta, 9, "")); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("future acknowledgement: %v", err)
	}
	seq := int64(7)
	for _, req := range []client.EventReplayRequest{{From: "event:a"}, {Seq: &seq}, {Cursor: EncodeCursor(meta, 7, "")}, {From: "seq:7"}} {
		if got, err := ReplayPosition(meta, all, req); err != nil || got != 7 {
			t.Errorf("%+v: %d %v", req, got, err)
		}
	}
	for _, req := range []client.EventReplayRequest{{}, {From: "head", Seq: &seq}, {From: "event:gone"}, {Cursor: expired}, {From: "seq:5"}, {From: "seq:9"}} {
		if _, err := ReplayPosition(meta, all, req); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
}
