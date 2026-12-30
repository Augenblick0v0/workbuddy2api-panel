// Package healthview derives a display label without changing account eligibility.
package healthview

type Input struct {
	Paused, Disabled, Expired, LowBalance, Cooling, Limited, Network, Upstream, Reauth bool
	InFlight, Limit                                                                    int
}

func Classify(s Input) string {
	switch {
	case s.Paused:
		return "paused"
	case s.Disabled && s.Reauth:
		return "reauth"
	case s.Disabled:
		return "disabled"
	case s.Expired:
		return "expired"
	case s.LowBalance:
		return "low_balance"
	case s.Network:
		return "network"
	case s.Upstream:
		return "upstream"
	case s.Cooling:
		return "cooling"
	case s.Limit > 0 && s.InFlight >= s.Limit:
		return "full"
	case s.Limited:
		return "model_limited"
	default:
		return "ready"
	}
}

var labels = map[string]string{"paused": "已暂停", "disabled": "已禁用", "reauth": "需重新授权", "expired": "登录已过期", "low_balance": "余额不足", "network": "近期网络异常", "upstream": "近期上游异常", "cooling": "冷却中", "full": "并发已满", "model_limited": "部分模型限流", "ready": "可用"}

func Label(code string) string {
	if s := labels[code]; s != "" {
		return s
	}
	return "未知"
}
