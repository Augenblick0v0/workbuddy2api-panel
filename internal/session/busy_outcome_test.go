package session

import (
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/redisstore"
)

type busyBindingStore struct {
	redisstore.Noop
	sets, deletes int
}

func (s *busyBindingStore) SetBind(string, string, time.Duration) { s.sets++ }
func (s *busyBindingStore) DelBind(string)                        { s.deletes++ }

func TestBusySelectForModelIsReadOnly(t *testing.T) {
	store := new(busyBindingStore)
	r := New(Config{
		Store: store,
		AvailableForModel: func(model string) []string {
			switch model {
			case "cn:text":
				return []string{"old", "new"}
			case "cn:image":
				return []string{"new"}
			}
			return nil
		},
		PreferNew: func(uids []string) []string {
			if len(uids) == 0 {
				return nil
			}
			return uids[len(uids)-1:]
		},
	})
	r.Bind("existing", "old")
	before := r.entries["existing"]
	stale := entry{uid: "old", lastActive: time.Now().Add(-2 * r.cfg.TTL)}
	r.entries["expired"] = stale
	for _, tc := range []struct{ key, model, want string }{
		{"fresh", "cn:text", "new"},
		{"existing", "cn:text", "old"}, // existing takes precedence over PreferNew
		{"existing", "cn:image", "new"},
		{"existing", "cn:empty", ""},
		{"expired", "cn:text", "new"},
	} {
		got, ok := r.SelectForModel(tc.key, tc.model)
		if got != tc.want || ok != (tc.want != "") {
			t.Fatalf("%s/%s got %q, %v", tc.key, tc.model, got, ok)
		}
		if r.Count() != 2 || r.entries["existing"] != before || r.entries["expired"] != stale ||
			store.sets != 1 || store.deletes != 0 {
			t.Fatal("selection changed local binding, TTL or mirror")
		}
	}
	r.Bind("existing", "new")
	if uid, ok := r.Peek("existing"); !ok || uid != "new" || store.sets != 2 {
		t.Fatal("successful replacement was not committed")
	}
}

func TestBusySelectForModelFallbackAndResolve(t *testing.T) {
	r := New(Config{Available: func() []string { return []string{"taken", "idle"} }})
	r.Bind("other", "taken")
	if uid, ok := r.SelectForModel("fresh", "cn:text"); !ok || uid != "idle" || r.Count() != 1 {
		t.Fatal("lost idle preference or bound before success")
	}
	if uid, ok := r.ResolveForModel("fresh", "cn:text"); !ok || uid != "idle" || r.Count() != 2 {
		t.Fatal("legacy ResolveForModel must still commit")
	}
	if uid, ok := r.Resolve("other"); !ok || uid != "taken" {
		t.Fatal("legacy Resolve lost existing binding")
	}
}

func TestBusyUnbindIfUID(t *testing.T) {
	store := new(busyBindingStore)
	r := New(Config{Store: store})
	r.Bind("chat", "blocked")
	r.Bind("other", "blocked")
	if !r.UnbindIfUID("chat", "blocked") {
		t.Fatal("blocked sticky binding was not removed")
	}
	if _, ok := r.Peek("chat"); ok || store.deletes != 1 {
		t.Fatal("blocked binding survived locally or in the mirror")
	}
	if r.UnbindIfUID("chat", "blocked") || store.deletes != 1 {
		t.Fatal("duplicate invalidation deleted the binding again")
	}
	if uid, ok := r.Peek("other"); !ok || uid != "blocked" {
		t.Fatal("invalidation affected an unrelated session")
	}
}

func TestBusyUnbindPreservesConcurrentBind(t *testing.T) {
	for _, bindFirst := range []bool{true, false} {
		store := new(busyBindingStore)
		r := New(Config{Store: store})
		r.Bind("chat", "blocked")
		checked, ok := r.Peek("chat")
		if !ok || checked != "blocked" {
			t.Fatal("missing initial binding")
		}
		done := make(chan struct{})
		go func() {
			r.Bind("chat", "ready")
			close(done)
		}()
		if bindFirst {
			// 确定性复现出口检查期间另一请求已成功换绑的情况。
			<-done
		}
		removed := r.UnbindIfUID("chat", checked)
		<-done
		if uid, ok := r.Peek("chat"); !ok || uid != "ready" {
			t.Fatal("stale route check removed a concurrent success")
		}
		if bindFirst && removed {
			t.Fatal("invalidation did not compare the checked UID")
		}
		wantDeletes := 0
		if removed {
			wantDeletes = 1
		}
		if store.sets != 2 || store.deletes != wantDeletes {
			t.Fatal("mirror changed without a matching local removal")
		}
	}
}
