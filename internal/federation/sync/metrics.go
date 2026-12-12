package sync

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"net/http"
)

type metrics struct {
	registry    *prometheus.Registry
	events      *prometheus.CounterVec
	failures    prometheus.Counter
	backlog     prometheus.Gauge
	lastSuccess prometheus.Gauge
}

func newMetrics() *metrics {
	registry := prometheus.NewRegistry()
	m := &metrics{
		registry: registry,
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "atrium",
			Subsystem: "sync",
			Name:      "events_total",
			Help:      "变更事件处理计数，按类型与结果分组。",
		}, []string{"kind", "result"}),
		failures: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "atrium", Subsystem: "sync", Name: "failures_total",
			Help: "变更事件处理失败计数。",
		}),
		backlog: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "atrium", Subsystem: "sync", Name: "backlog",
			Help: "尚未处理的变更事件数量。",
		}),
		lastSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "atrium", Subsystem: "sync", Name: "last_success_timestamp_seconds",
			Help: "最近一次成功处理变更事件的 Unix 时间戳。",
		}),
	}
	registry.MustRegister(m.events, m.failures, m.backlog, m.lastSuccess)
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}
