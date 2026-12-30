package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStageErrorsRedacted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wait":
			fmt.Fprint(w, `{"code":11217,"msg":"untrusted"}`)
		case "/delay":
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(429)
		default:
			fmt.Fprint(w, `{"code":0,"data":{"uid":"sample"}}`)
		}
	}))
	defer srv.Close()
	for _, tc := range []struct{ stage, path, want string }{{"token", "/wait", "waiting"}, {"account", "/wait", "11217"}, {"token", "/delay", "5s"}, {"account", "/ok", ""}} {
		data, _, err := doJSON(srv.Client(), tc.stage, http.MethodGet, srv.URL+tc.path, nil, nil)
		if tc.want == "" {
			if err != nil || !strings.Contains(string(data), "sample") {
				t.Error(tc, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "untrusted") {
			t.Error(tc, err)
		}
	}
}
