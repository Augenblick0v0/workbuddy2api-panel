package pool

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/credits"
)

func TestStrictSelection(t *testing.T) {
	p := priorityPool(t)
	p.SetExpiryStrategy("strict", true)
	now := time.Now()
	p.SetCreditsDetailed("high", 1000, 1000, 0, now.Add(30*24*time.Hour), 500)
	p.SetCreditsDetailed("low", 1000, 1000, 0, now.Add(10*24*time.Hour), 500)
	p.NoteModelCost("high", "m", 0, 1000)
	p.NoteModelCost("low", "m", 1, 1000)
	check := func(want string) {
		t.Helper()
		if got := p.PickExcludingForModel(nil, "m"); got == nil || got.UID != want {
			t.Fatalf("want %s got %v", want, got)
		}
		if got := p.PreferNew(p.WeightedAvailableUIDsForModelRealm("m", "cn")); !reflect.DeepEqual(got, []string{want}) {
			t.Fatal(got)
		}
	}
	check("high")
	p.SetPriority("low", 10)
	p.ClearExpiringSnapshots()
	for i := 0; i < 20; i++ {
		check("low")
	}
	if got := p.PickExcluding(map[string]bool{"low": true}); got.UID != "high" {
		t.Fatal(got)
	}
	p.Pause("low")
	check("high")
	p.Resume("low")
	p.SetCreditsDetailed("low", 1000, 1000, 0, now.Add(-time.Hour), 900)
	check("high")
	p.SetCreditsDetailed("low", 1000, 1000, 900, now.Add(time.Hour), 900)
	if got := p.WeightedAvailableUIDsForModelRealm("m", "cn"); len(got) != 2 {
		t.Fatal(got)
	}
	p.SetExpiryStrategy("off", true)
	if got := p.PickExcludingForModel(nil, "m"); got.UID != "high" {
		t.Fatal(got)
	}
	p.SetExpiryStrategy("weighted", false)
	if got := p.WeightedAvailableUIDsForModelRealm("m", "cn"); len(got) != 4 {
		t.Fatal(got)
	}
}

func TestStrictBatchSpendAndRestore(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "state.json")
	p := New(fp)
	p.Add(&auth.Auth{UID: "a"})
	p.Add(&auth.Auth{UID: "b"})
	now := time.Now()
	at := now.Add(time.Hour)
	last := now.Add(24 * time.Hour)
	p.ApplyCreditBatches("a", 12, 12, 2, []credits.Batch{
		{At: last, Remaining: 10}, {At: at, Remaining: 1}, {At: at, Remaining: 1},
		{At: now, Remaining: 100}, {At: time.Time{}, Remaining: 99},
	}, false)
	p.SetCreditsDetailed("b", 100, 100, 0, now.Add(3*time.Hour), 10)
	for i := 0; i < 49; i++ {
		p.NoteModelCost("a", "m", 0.04, 100)
	}
	if s, _ := p.Status("a"); s.Credits != 11 || s.CreditsEarliestRemaining != 1 {
		t.Fatal(s)
	}
	p.Flush()
	p.Close()
	q := New(fp)
	defer q.Close()
	q.Add(&auth.Auth{UID: "a"})
	q.Add(&auth.Auth{UID: "b"})
	q.SetExpiryStrategy("strict", false)
	if got := q.Pick(); got.UID != "a" {
		t.Fatal(got)
	}
	q.NoteModelCost("a", "m", 0.04, 100)
	if got := q.Pick(); got.UID != "b" {
		t.Fatal(got)
	}
	if s, _ := q.Status("a"); s.Credits != 10 || s.CreditsEarliestRemaining != 10 || !s.CreditsEarliestExpiry.Equal(last) {
		t.Fatal(s)
	}
	q.NoteModelCost("a", "m", 10, 100)
	if s, _ := q.Status("a"); s.Credits != 0 || !s.CreditsEarliestExpiry.IsZero() {
		t.Fatal(s)
	}
}

func TestStrictLegacySnapshotAndTie(t *testing.T) {
	p := New("")
	at := time.Now().Add(time.Hour)
	p.applyAccountsLocked(map[string]stateAccount{"old": {Credits: 100, CreditsEarliestExpiry: at, CreditsEarliestRemaining: 8}})
	p.Add(&auth.Auth{UID: "old"})
	p.Add(&auth.Auth{UID: "new"})
	p.SetExpiryStrategy("strict", false)
	p.ApplyCreditBatches("new", 20, 20, 0, []credits.Batch{{At: at, Remaining: 3}, {At: at.Add(time.Hour), Remaining: 17}}, false)
	if got := p.PreferNew([]string{"old", "new"}); len(got) != 2 {
		t.Fatal(got)
	}
	p.NoteModelCost("new", "m", 5, 40)
	if s, _ := p.Status("new"); s.CreditsEarliestRemaining != 15 {
		t.Fatal(s)
	}
	if got := p.Pick(); got.UID != "old" {
		t.Fatal(got)
	}
}
