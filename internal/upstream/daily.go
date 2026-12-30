package upstream

import (
	"context"
	"encoding/json"
	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"io"
	"net/http"
	"strings"
)

type DailyResult struct {
	State  string
	Credit *int64
}

func dailyState(msg string) string {
	m := strings.ToLower(msg)
	for _, rule := range []struct {
		state string
		words []string
	}{
		{"unsupported", []string{"不支持", "unsupported", "not supported"}},
		{"ended", []string{"已结束", "未开始", "未开启", "not started", "activity ended"}},
		{"failed", []string{"失败", "fail", "未签到", "not checked"}},
		{"pending", []string{"处理中", "发放中", "processing", "pending"}},
		{"already", []string{"已签到", "已签过", "already checked", "already signed", "already check-in", "already checkin", "already claimed"}},
	} {
		for _, word := range rule.words {
			if strings.Contains(m, word) {
				return rule.state
			}
		}
	}
	return ""
}
func classifyDaily(raw []byte, status int) DailyResult {
	var v struct {
		Code         *int
		Msg, Message string
		Credit       *int64
		Data         *struct {
			Credit       *int64
			Msg, Message string
			Code         *int
		}
	}
	if status >= 500 || status == 429 || status == 408 {
		return DailyResult{State: "retryable"}
	}
	if status == 401 || status == 403 {
		return DailyResult{State: "failed"}
	}
	if json.Unmarshal(raw, &v) != nil {
		return DailyResult{State: "retryable"}
	}
	msg := v.Msg + " " + v.Message
	if v.Data != nil {
		msg += " " + v.Data.Msg + " " + v.Data.Message
		if v.Data.Code != nil && (v.Code == nil || *v.Code == 0) {
			v.Code = v.Data.Code
		}
		if v.Data.Credit != nil {
			v.Credit = v.Data.Credit
		}
	}
	if state := dailyState(msg); state != "" {
		return DailyResult{State: state}
	}
	if status < 200 || status >= 300 || v.Code != nil && *v.Code != 0 {
		return DailyResult{State: "failed"}
	}
	if v.Code == nil && v.Credit == nil {
		return DailyResult{State: "retryable"}
	}
	if v.Credit != nil && *v.Credit < 0 {
		v.Credit = nil
	}
	return DailyResult{State: "checked", Credit: v.Credit}
}

// A probe never changes account state. Missing or malformed fields mean unknown.
func (c *Client) DailyActivity(ctx context.Context, a *auth.Auth) (active, checked, known, blocked bool) {
	paths := []string{"/v2/billing/meter/checkin-activity-status"}
	if c.globalOn(a) {
		paths = append([]string{"/billing/meter/checkin-activity-status"}, paths...)
	}
	raw, status := c.dailyRequest(ctx, a, paths)
	if status != 200 {
		blocked = status != http.StatusNotFound && status != http.StatusMethodNotAllowed
		return
	}
	type flags struct {
		Active  *bool `json:"active"`
		Checked *bool `json:"today_checked_in"`
	}
	var v struct {
		Code int
		flags
		Data *flags
	}
	if json.Unmarshal(raw, &v) != nil || v.Code != 0 {
		blocked = true
		return
	}
	f := v.flags
	if v.Data != nil {
		f = *v.Data
	}
	if f.Active == nil || f.Checked == nil {
		blocked = f.Active != nil || f.Checked != nil
		return
	}
	return *f.Active, *f.Checked, true, false
}

// SubmitDaily performs one write. A lost receipt must be reconciled by a read.
func (c *Client) SubmitDaily(ctx context.Context, a *auth.Auth) DailyResult {
	raw, status := c.dailyRequest(ctx, a, c.checkinMeterPaths(a))
	return classifyDaily(raw, status)
}
func (c *Client) dailyRequest(ctx context.Context, a *auth.Auth, paths []string) ([]byte, int) {
	for i, path := range paths {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.billingBase(a)+path, strings.NewReader("{}"))
		if err != nil {
			return nil, 0
		}
		c.BillingHeaders(req, a)
		resp, err := c.sendAccount(req, a, false)
		if err != nil {
			return nil, 0
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
		resp.Body.Close()
		if err != nil || len(raw) > 1<<20 {
			return nil, 0
		}
		if resp.StatusCode == 404 && i+1 < len(paths) {
			continue
		}
		return raw, resp.StatusCode
	}
	return nil, 0
}
