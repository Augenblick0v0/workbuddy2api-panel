package session

import "testing"

func TestSpeedTentativeSelection(t *testing.T) {
	r := New(Config{PreferNew: func(ids []string) []string {
		if len(ids) > 1 {
			return ids[:1]
		}
		return ids
	}})
	r.Bind("k", "slow")
	if _, ok := r.SelectEligible("k", nil); ok {
		t.Fatal("empty")
	}
	if id, ok := r.SelectEligible("k", []string{"fast1", "fast2"}); !ok || id != "fast1" {
		t.Fatal(id)
	}
	if id, _ := r.Peek("k"); id != "slow" {
		t.Fatal("changed before success")
	}
	r.Bind("k", "fast2")
	if id, _ := r.SelectEligible("k", []string{"fast1", "fast2"}); id != "fast2" {
		t.Fatal("lost eligible binding")
	}
}
