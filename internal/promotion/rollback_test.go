package promotion

import (
	"testing"

	"sandman/client"
)

func rollbackTestRecord(id, action, status, completedAt string, rollbackRev *string, resultingHead string) client.PromotionRecord {
	return client.PromotionRecord{
		ID:               id,
		Action:           action,
		Status:           status,
		RollbackRevision: rollbackRev,
		Destination: client.PromotionRecordDestination{
			Ref: "data@production", Repo: "data", Branch: "production",
			PriorHead: "aaaa", ResultingHead: resultingHead,
		},
		CompletedAt: completedAt,
	}
}

func TestSelectRollbackPromotion(t *testing.T) {
	dest := "data@production"
	revA := new("aaaa")

	if _, err := SelectRollbackPromotion(nil, dest, "", "bbbb"); err == nil ||
		err.Code != "rollback_unavailable" || err.Reason != ReasonNoActivePromotion {
		t.Fatalf("no records error = %+v", err)
	}

	p1 := rollbackTestRecord("promo-0001", ActionPromote, StatusCompleted, "2026-12-17T10:00:00Z", revA, "bbbb")
	// In-progress, rejected, and noop records are not completed operations.
	records := []client.PromotionRecord{
		p1,
		rollbackTestRecord("promo-0002", ActionPromote, StatusNoop, "2026-12-17T11:00:00Z", nil, "bbbb"),
		rollbackTestRecord("promo-0003", ActionPromote, StatusConflict, "2026-12-17T12:00:00Z", nil, "bbbb"),
	}
	got, selErr := SelectRollbackPromotion(records, dest, "", "bbbb")
	if selErr != nil || got.ID != p1.ID {
		t.Fatalf("select latest completed = %+v err=%+v", got, selErr)
	}
	got, selErr = SelectRollbackPromotion(records, dest, p1.ID, "bbbb")
	if selErr != nil || got.ID != p1.ID {
		t.Fatalf("select explicit = %+v err=%+v", got, selErr)
	}

	// Head moved externally.
	if _, err := SelectRollbackPromotion(records, dest, "", "cccc"); err == nil ||
		err.Code != "rollback_unavailable" || err.Reason != ReasonDestinationHeadMoved {
		t.Fatalf("head moved implicit error = %+v", err)
	}
	if _, err := SelectRollbackPromotion(records, dest, p1.ID, "cccc"); err == nil ||
		err.Code != "rollback_stale" || err.Reason != ReasonDestinationHeadMoved {
		t.Fatalf("head moved explicit error = %+v", err)
	}

	// A newer completed promotion makes the old explicit id stale; the latest
	// is selected either way.
	p2 := rollbackTestRecord("promo-0004", ActionPromote, StatusCompleted, "2026-12-17T13:00:00Z", new("bbbb"), "cccc")
	withP2 := append(records, p2)
	if _, err := SelectRollbackPromotion(withP2, dest, p1.ID, "cccc"); err == nil ||
		err.Code != "rollback_stale" || err.Reason != ReasonPromotionNotLatest {
		t.Fatalf("old explicit error = %+v", err)
	}
	got, selErr = SelectRollbackPromotion(withP2, dest, "", "cccc")
	if selErr != nil || got.ID != p2.ID {
		t.Fatalf("latest p2 = %+v err=%+v", got, selErr)
	}

	// A later completed rollback marks the destination already rolled back.
	rb := rollbackTestRecord("promo-0005", ActionRollback, StatusCompleted, "2026-12-17T14:00:00Z", nil, "bbbb")
	withRollback := append(withP2, rb)
	if _, err := SelectRollbackPromotion(withRollback, dest, "", "bbbb"); err == nil ||
		err.Code != "rollback_unavailable" || err.Reason != ReasonAlreadyRolledBack {
		t.Fatalf("rolled back implicit error = %+v", err)
	}
	if _, err := SelectRollbackPromotion(withRollback, dest, rb.ID, "bbbb"); err == nil ||
		err.Reason != ReasonAlreadyRolledBack {
		t.Fatalf("rolled back explicit error = %+v", err)
	}
	if _, err := SelectRollbackPromotion(withRollback, dest, p2.ID, "bbbb"); err == nil ||
		err.Code != "rollback_stale" {
		t.Fatalf("old promotion after rollback error = %+v", err)
	}

	// Missing explicit id, destination mismatch, and missing rollback revision.
	if _, err := SelectRollbackPromotion(records, dest, "promo-9999", "bbbb"); err == nil ||
		err.Code != "promotion_not_found" {
		t.Fatalf("missing explicit error = %+v", err)
	}
	if _, err := SelectRollbackPromotion(records, "other@production", p1.ID, "bbbb"); err == nil ||
		err.Code != "rollback_stale" || err.Reason != ReasonDestinationMismatch {
		t.Fatalf("destination mismatch error = %+v", err)
	}
	noRev := rollbackTestRecord("promo-0006", ActionPromote, StatusCompleted, "2026-12-17T15:00:00Z", nil, "bbbb")
	if _, err := SelectRollbackPromotion([]client.PromotionRecord{noRev}, dest, "", "bbbb"); err == nil ||
		err.Code != "rollback_unavailable" || err.Reason != ReasonRollbackRevisionUnavailable {
		t.Fatalf("missing revision error = %+v", err)
	}
}
