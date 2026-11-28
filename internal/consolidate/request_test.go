package consolidate

import (
	"errors"
	"testing"
	"time"
)

func TestConsolidateRequestHashIncludesCurrentVersion(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	first, inserted, err := Enqueue(t.Context(), s.DB(), s, r.ID, "same-request", time.Now())
	if err != nil || !inserted {
		t.Fatalf("enqueue %s %v %v", first, inserted, err)
	}
	second, inserted, err := Enqueue(t.Context(), s.DB(), s, r.ID, "same-request", time.Now())
	if err != nil || inserted || second != first {
		t.Fatalf("replay %s %v %v", second, inserted, err)
	}
	if _, err = UpdateAutoMaintain(t.Context(), s.DB(), r.ID, true, r.Version, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err = Enqueue(t.Context(), s.DB(), s, r.ID, "same-request", time.Now()); !errors.Is(err, ErrRequestConflict) {
		t.Fatalf("changed payload accepted: %v", err)
	}
}

func TestConsolidateAutoDetectsEditedSourceText(t *testing.T) {
	s, req := fixture(t)
	r, err := Create(t.Context(), s.DB(), req, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	execute(t, s, r.ID, "initial", Synthetic{})
	if _, err = s.DB().Exec(`UPDATE notes SET summary='edited synthetic note' WHERE id='na'`); err != nil {
		t.Fatal(err)
	}
	v, err := Current(t.Context(), s, s.DB(), r.ID, time.Now())
	if err != nil || !v.Stale || v.Result != nil {
		t.Fatalf("edited body remains current: %+v %v", v, err)
	}
	jobs, err := ScanAuto(t.Context(), s.DB(), s, time.Now(), 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("edited source not scheduled: %v %v", jobs, err)
	}
}
