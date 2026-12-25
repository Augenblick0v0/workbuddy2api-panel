package proxyquality

import (
	"errors"
	"testing"
	"time"
)

func t03MetadataError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != status || (code != "" && ae.Code != code) {
		t.Fatalf("want APIError %d %s, got %v", status, code, err)
	}
}

func TestQualityMetadataPreviewAndCommit(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	row := MetadataRow{ID: "slot-1", Group: "Asia", Tags: []string{"demo", " demo ", "lab"}, ExpiresAt: "2027-01-01T00:00:00+08:00", FixedIPs: []string{"203.0.113.11", "2001:db8::1"}}
	_, noReport := s.Metadata(MetadataRequest{Preview: true, OperationID: "no-baseline", Rows: []MetadataRow{row}})
	t03MetadataError(t, noReport, 409, "fresh_report_required")
	rep := t03FullReport("baseline-1", row.ID, 1, Standard, clock.Now())
	rep.Exits = []Exit{{IP: row.FixedIPs[0], Count: 3}, {IP: row.FixedIPs[1], Count: 2}}
	t03Store(t, s, rep, nil)
	v, err := s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 0, OperationID: "meta-prev-1", Rows: []MetadataRow{row}})
	if err != nil {
		t.Fatal(err)
	}
	pr := v.(*MetadataResponse)
	if pr.PreviewID == "" || pr.Revision != 0 || len(pr.Rows) != 1 {
		t.Fatalf("preview=%+v", pr)
	}
	if pr.Rows[0].Action != "set" || pr.Rows[0].ExpiresAt != "2026-12-31T16:00:00Z" {
		t.Fatalf("preview row=%+v", pr.Rows[0])
	}
	if len(pr.Rows[0].Tags) != 2 || pr.Rows[0].Tags[1] != "lab" {
		t.Fatalf("tags not normalized/deduped: %v", pr.Rows[0].Tags)
	}
	ov, _ := s.Overview()
	if ov.(*OverviewResponse).MetadataRevision != 0 {
		t.Fatal("preview must not bump metadata_revision")
	}
	if ov.(*OverviewResponse).SlotSummaries["slot-1"].Metadata.Group != "" {
		t.Fatal("preview must not apply metadata")
	}
	// commit with same rows
	v2, err := s.Metadata(MetadataRequest{ExpectedRevision: 0, OperationID: "meta-commit-1", PreviewID: pr.PreviewID, Rows: []MetadataRow{row}})
	if err != nil {
		t.Fatal(err)
	}
	cr := v2.(*MetadataResponse)
	if cr.Revision != 1 || cr.PreviewID != pr.PreviewID {
		t.Fatalf("commit=%+v", cr)
	}
	ov2, _ := s.Overview()
	if ov2.(*OverviewResponse).MetadataRevision != 1 {
		t.Fatalf("metadata_revision=%d", ov2.(*OverviewResponse).MetadataRevision)
	}
	m := ov2.(*OverviewResponse).SlotSummaries["slot-1"].Metadata
	if m.Group != "Asia" || len(m.Tags) != 2 || m.ExpiresAt != "2026-12-31T16:00:00Z" || len(m.FixedIPs) != 2 {
		t.Fatalf("applied metadata=%+v", m)
	}
	// Replay of same operation returns the same revision.
	v3, err := s.Metadata(MetadataRequest{ExpectedRevision: 0, OperationID: "meta-commit-1", PreviewID: pr.PreviewID, Rows: []MetadataRow{row}})
	if err != nil || v3.(*MetadataResponse).Revision != 1 {
		t.Fatalf("replay: %v %v", v3, err)
	}
	// Reusing a consumed preview with a new op is rejected.
	_, err = s.Metadata(MetadataRequest{ExpectedRevision: 1, OperationID: "meta-commit-reuse", PreviewID: pr.PreviewID})
	t03MetadataError(t, err, 409, "preview_invalid")
	// preview with stale revision
	_, err = s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 0, OperationID: "meta-prev-stale", Rows: []MetadataRow{row}})
	t03MetadataError(t, err, 409, "metadata_revision_conflict")
	// duplicate and unknown row rejection
	_, err = s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 1, OperationID: "meta-dup", Rows: []MetadataRow{row, row}})
	t03MetadataError(t, err, 400, "duplicate_row")
	_, err = s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 1, OperationID: "meta-unknown",
		Rows: []MetadataRow{{ID: "missing", Group: "x"}}})
	t03MetadataError(t, err, 400, "unknown_slot")
	_, err = s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 1, OperationID: "meta-exp",
		Rows: []MetadataRow{{ID: "slot-1", ExpiresAt: "tomorrow"}}})
	t03MetadataError(t, err, 400, "invalid_expires_at")
}

func TestQualityMetadataPreviewGuards(t *testing.T) {
	clock := newT03Clock()
	s := t03Open(t, t03DefaultInv(), &t03Measurer{}, clock.Now)
	row := MetadataRow{ID: "slot-1", Group: "B"}
	pv, err := s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 0, OperationID: "mg-1", Rows: []MetadataRow{row}})
	if err != nil {
		t.Fatal(err)
	}
	pid := pv.(*MetadataResponse).PreviewID
	// Mismatched rows at commit time must fail.
	_, err = s.Metadata(MetadataRequest{ExpectedRevision: 0, OperationID: "mg-commit-bad", PreviewID: pid,
		Rows: []MetadataRow{{ID: "slot-1", Group: "C"}}})
	t03MetadataError(t, err, 409, "preview_mismatch")
	// The same preview can still be committed with its original rows.
	if _, err := s.Metadata(MetadataRequest{ExpectedRevision: 0, OperationID: "mg-commit-ok", PreviewID: pid,
		Rows: []MetadataRow{row}}); err != nil {
		t.Fatal(err)
	}
	// Expired previews are rejected.
	pv2, err := s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 1, OperationID: "mg-2", Rows: []MetadataRow{row}})
	if err != nil {
		t.Fatal(err)
	}
	clock.Add(6 * time.Minute)
	_, err = s.Metadata(MetadataRequest{ExpectedRevision: 1, OperationID: "mg-commit-expired", PreviewID: pv2.(*MetadataResponse).PreviewID})
	t03MetadataError(t, err, 409, "preview_expired")
	// Clearing metadata.
	pv3, err := s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 1, OperationID: "mg-3",
		Rows: []MetadataRow{{ID: "slot-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if pv3.(*MetadataResponse).Rows[0].Action != "clear" {
		t.Fatalf("clear action=%q", pv3.(*MetadataResponse).Rows[0].Action)
	}
	if _, err := s.Metadata(MetadataRequest{ExpectedRevision: 1, OperationID: "mg-commit-clear",
		PreviewID: pv3.(*MetadataResponse).PreviewID}); err != nil {
		t.Fatal(err)
	}
	ov, _ := s.Overview()
	if ov.(*OverviewResponse).SlotSummaries["slot-1"].Metadata.Group != "" {
		t.Fatal("metadata not cleared")
	}
	// Too many rows -> 413.
	rows := make([]MetadataRow, 501)
	for i := range rows {
		rows[i] = MetadataRow{ID: "slot-1"}
	}
	_, err = s.Metadata(MetadataRequest{Preview: true, ExpectedRevision: 2, OperationID: "mg-big", Rows: rows})
	t03MetadataError(t, err, 413, "metadata_too_large")
}
