package events

import (
	"fmt"
	"strconv"
	"strings"

	"sandman/client"
)

// SubscriptionCursor resolves a creation position. The subscription will
// bind the position to its own filter when it advances.
func SubscriptionCursor(meta Meta, all []Envelope, from, cursor string) (string, error) {
	from = strings.TrimSpace(from)
	if cursor == "" && strings.HasPrefix(from, cursorPrefix) {
		cursor = from
	}
	var seq int64
	if cursor != "" {
		claims, err := retainedCursor(meta, all, cursor)
		if err != nil {
			return "", err
		}
		seq = claims.Seq
	} else {
		if from == "" {
			from = "head"
		}
		n, err := fromPosition(meta, all, from)
		if err != nil {
			return "", err
		}
		seq = n
	}
	return EncodeCursor(meta, seq, ""), nil
}

func checkFloor(meta Meta, all []Envelope, seq int64, filter string) error {
	if len(all) > 0 && seq < all[0].Seq-1 {
		oldest := all[0].Seq
		return &ExpiredCursorError{OldestSeq: oldest, OldestAvailableCursor: EncodeCursor(meta, oldest-1, filter)}
	}
	return nil
}

func retainedCursor(meta Meta, all []Envelope, raw string) (CursorClaims, error) {
	claims, err := DecodeCursor(raw, meta)
	if err != nil {
		return CursorClaims{}, err
	}
	return claims, checkFloor(meta, all, claims.Seq, claims.FilterHash)
}

func fromPosition(meta Meta, all []Envelope, from string) (int64, error) {
	switch from {
	case "head":
		return meta.HeadSeq, nil
	case "beginning":
		if len(all) == 0 {
			return 0, nil
		}
		return all[0].Seq - 1, nil
	}
	if strings.HasPrefix(from, "seq:") {
		n, err := strconv.ParseInt(strings.TrimPrefix(from, "seq:"), 10, 64)
		if err == nil && n >= 0 {
			return n, checkFloor(meta, all, n, "")
		}
	}
	return 0, fmt.Errorf("%w: invalid from %q", ErrInvalidCursor, from)
}

func Acknowledgement(meta Meta, all []Envelope, raw string) (CursorClaims, error) {
	claims, err := retainedCursor(meta, all, raw)
	if err != nil {
		return CursorClaims{}, err
	}
	if claims.Seq > meta.HeadSeq {
		return CursorClaims{}, fmt.Errorf("%w: cursor seq %d is beyond head %d", ErrInvalidCursor, claims.Seq, meta.HeadSeq)
	}
	return claims, nil
}

func ReplayPosition(meta Meta, all []Envelope, req client.EventReplayRequest) (int64, error) {
	from := strings.TrimSpace(req.From)
	cursor := strings.TrimSpace(req.Cursor)
	targets := 0
	if from != "" {
		targets++
	}
	if cursor != "" {
		targets++
	}
	if req.Seq != nil {
		targets++
	}
	if targets != 1 {
		return 0, fmt.Errorf("exactly one of cursor, seq, or from is required")
	}
	var seq int64
	var err error
	switch {
	case cursor != "":
		var claims CursorClaims
		claims, err = retainedCursor(meta, all, cursor)
		seq = claims.Seq
	case req.Seq != nil:
		seq = *req.Seq
		if seq < 0 {
			return 0, fmt.Errorf("%w: seq must be >= 0", ErrInvalidCursor)
		}
		err = checkFloor(meta, all, seq, "")
	case strings.HasPrefix(from, "event:"):
		id := strings.TrimPrefix(from, "event:")
		for _, ev := range all {
			if ev.ID == id {
				return ev.Seq, nil
			}
		}
		return 0, fmt.Errorf("%w: event %q is not retained", ErrInvalidCursor, id)
	default:
		seq, err = fromPosition(meta, all, from)
	}
	if err != nil {
		return 0, err
	}
	if seq > meta.HeadSeq {
		return 0, fmt.Errorf("%w: seq %d is beyond head %d", ErrInvalidCursor, seq, meta.HeadSeq)
	}
	return seq, nil
}
