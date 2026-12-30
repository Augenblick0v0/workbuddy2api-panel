package panel

import (
	"fmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDailyPanelAndHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/daily-checkin"):
			fmt.Fprint(w, `{"code":0,"msg":"synthetic private detail","data":{"credit":0}}`)
		case strings.HasSuffix(r.URL.Path, "/get-user-resource"):
			fmt.Fprint(w, `{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CapacitySize":20,"CapacityRemain":7}]}}}}`)
		default:
			fmt.Fprint(w, `{"code":0,"data":{"active":true,"today_checked_in":false}}`)
		}
	}))
	defer srv.Close()
	po := pool.New("")
	po.Add(&auth.Auth{UID: "sample"})
	p := New(Config{APIKey: "fixture", Pool: po, Upstream: &upstream.Client{HTTP: srv.Client(), BillingBaseCN: srv.URL}})
	request := func(path string, auth bool, code int) string {
		method := "GET"
		if path == "checkin" {
			method = "POST"
		}
		r := httptest.NewRequest(method, "/panel/api/accounts/sample/"+path, nil)
		w := httptest.NewRecorder()
		if auth {
			r.Header.Set("Authorization", "Bearer fixture")
		}
		p.ServeHTTP(w, r)
		if w.Code != code || strings.Contains(w.Body.String(), "private detail") {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	request("history", false, 401)
	if got := request("checkin", true, 200); !strings.Contains(got, `"checkin_credit":0`) || !strings.Contains(got, `"credits":7`) {
		t.Fatal(got)
	}
	if got := request("checkin", true, 200); !strings.Contains(got, `"checkin_state":"already"`) || !strings.Contains(got, `"checkin_credit":null`) {
		t.Fatal(got)
	}
	if got := request("history", true, 200); strings.Count(got, `"credit":0`) != 1 {
		t.Fatal(got)
	}
	for i := 0; i < 60; i++ {
		po.NoteOperation("sample", "refresh", "success")
	}
	if len(po.Maintenance("sample").History) != 50 {
		t.Fatal("history limit")
	}
}
