package main

import (
	"github.com/linguo2625469/workbuddy2api-panel/internal/egress"
	pq "github.com/linguo2625469/workbuddy2api-panel/internal/proxyquality"
	"log"
)

type qualityRuntime struct {
	service *pq.Service
	sink    pq.BusinessSink
	close   func()
}

func startQuality(file, state string, eg *egress.Manager, hasKey bool) qualityRuntime {
	disabled := qualityRuntime{close: func() {}}
	if file == "" {
		return disabled
	}
	cfg, err := pq.LoadDeployment(file)
	if err != nil || !hasKey {
		log.Print("[quality] disabled: check private registry and admin access")
		return disabled
	}
	if cfg.TrustGatewayKey {
		log.Print("[quality] domestic: all gateway key holders have administrative access; keep the key private")
	}
	s, stop, err := cfg.Start(eg, stateSibling(state, "proxy_quality.db"))
	if err != nil {
		log.Print("[quality] disabled: registry dependencies or quality store unavailable")
		return disabled
	}
	return qualityRuntime{service: s, sink: s, close: stop}
}
