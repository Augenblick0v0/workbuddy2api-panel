// Package flowhttp shares the request and response rules of interactive login.
package flowhttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Envelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func New(ctx context.Context, stage, method, endpoint string, body io.Reader, decorate func(*http.Request)) (*http.Request, error) {
	if !((stage == "state" && method == http.MethodPost) || ((stage == "token" || stage == "account") && method == http.MethodGet)) {
		return nil, errors.New("invalid login stage or method")
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errors.New("invalid login request")
	}
	if decorate != nil {
		decorate(req)
	}
	return req, nil
}
func Read(resp *http.Response) (Envelope, error) {
	var env Envelope
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return env, err
	}
	if len(raw) > 1<<20 || json.Unmarshal(raw, &env) != nil {
		return Envelope{}, errors.New("invalid login response")
	}
	return env, nil
}
func RetryAfter(raw string, now time.Time) int {
	raw = strings.TrimSpace(raw)
	if n, err := strconv.Atoi(raw); err == nil {
		return max(n, 0)
	}
	if at, err := http.ParseTime(raw); err == nil && at.After(now) {
		return int(math.Ceil(at.Sub(now).Seconds()))
	}
	return 0
}
func Pending(stage string, e Envelope) bool {
	if stage == "account" {
		return e.Code == 12151
	}
	if stage != "token" {
		return false
	}
	if e.Code == 11217 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(e.Msg)) {
	case "login ing", "login ing...", "pending", "waiting for login", "login pending":
		return true
	}
	return false
}
