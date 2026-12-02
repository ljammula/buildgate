package requestdriver

import (
	"testing"
	"time"

	"buildgate/internal/request"
)

// A write by an operator that lands after the driver saved the review state and
// before it records the first reminder (an edit)
// survives: the reminder is recorded on the request as it is on disk, not on
// the driver's copy.
func TestTheFirstReminderKeepsAWriteMadeSinceTheReviewWasEntered(t *testing.T) {
	dataDir := t.TempDir()
	r := notifiedRequest(t, dataDir, request.StateSpecReview)
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	// The operator writes from the console; r is now the driver's stale copy.
	written := *r
	written.PlanReview = true
	if err := written.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := remindOnDisk(consoleDeps{}, dataDir, r, time.Now()); err != nil {
		t.Fatal(err)
	}
	loaded, err := request.Load(dataDir, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.PlanReview {
		t.Fatal("the operator's write was lost to the reminder")
	}
	if loaded.NotifyCount != 1 || loaded.LastNotifiedAt == "" {
		t.Fatalf("NotifyCount = %d, LastNotifiedAt = %q; want the reminder recorded", loaded.NotifyCount, loaded.LastNotifiedAt)
	}
	if !r.PlanReview || r.NotifyCount != 1 {
		t.Fatalf("the driver's copy was not refreshed: %+v", r)
	}
}

// A request the operator already moved out of the review gets no reminder.
func TestTheFirstReminderSkipsARequestThatLeftTheReview(t *testing.T) {
	dataDir := t.TempDir()
	r := notifiedRequest(t, dataDir, request.StateSpecReview)
	if err := r.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	moved := *r
	moved.State = request.StateCancelled
	if err := moved.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	if err := remindOnDisk(consoleDeps{}, dataDir, r, time.Now()); err != nil {
		t.Fatal(err)
	}
	loaded, err := request.Load(dataDir, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != request.StateCancelled || loaded.NotifyCount != 0 {
		t.Fatalf("State = %q, NotifyCount = %d; want cancelled and no reminder", loaded.State, loaded.NotifyCount)
	}
}
