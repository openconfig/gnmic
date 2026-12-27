package targets_manager

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	targetMetricsUpdatePeriod = 10 * time.Second
)

type targetConnectionState int

const (
	targetConnectionStateUnknown targetConnectionState = iota
	targetConnectionStateIdle
	targetConnectionStateConnecting
	targetConnectionStateReady
	targetConnectionStateTransientFailure
	targetConnectionStateShutdown
)

const (
	targetConnectionStateUnknownStr          = "UNKNOWN"
	targetConnectionStateIdleStr             = "IDLE"
	targetConnectionStateConnectingStr       = "CONNECTING"
	targetConnectionStateReadyStr            = "READY"
	targetConnectionStateTransientFailureStr = "TRANSIENT_FAILURE"
	targetConnectionStateShutdownStr         = "SHUTDOWN"
)

func targetConnectionStateFromStr(str string) targetConnectionState {
	switch str {
	case targetConnectionStateUnknownStr:
		return targetConnectionStateUnknown
	case targetConnectionStateIdleStr:
		return targetConnectionStateIdle
	case targetConnectionStateConnectingStr:
		return targetConnectionStateConnecting
	case targetConnectionStateReadyStr:
		return targetConnectionStateReady
	case targetConnectionStateTransientFailureStr:
		return targetConnectionStateTransientFailure
	case targetConnectionStateShutdownStr:
		return targetConnectionStateShutdown
	}
	return targetConnectionStateUnknown
}

func (tcs targetConnectionState) String() string {
	switch tcs {
	case targetConnectionStateUnknown:
		return targetConnectionStateUnknownStr
	case targetConnectionStateIdle:
		return targetConnectionStateIdleStr
	case targetConnectionStateConnecting:
		return targetConnectionStateConnectingStr
	case targetConnectionStateReady:
		return targetConnectionStateReadyStr
	case targetConnectionStateTransientFailure:
		return targetConnectionStateTransientFailureStr
	case targetConnectionStateShutdown:
		return targetConnectionStateShutdownStr
	}
	return ""
}

type targetsStats struct {
	subscribeResponseReceived      *prometheus.CounterVec
	subscribeResponseReceivedTotal *prometheus.CounterVec
	droppedSubscribeResponses      *prometheus.CounterVec
	subscriptionFailedCount        *prometheus.CounterVec
	targetStartRetries             *prometheus.CounterVec
	targetUPMetric                 *prometheus.GaugeVec
	targetConnStateMetric          *prometheus.GaugeVec
}

const (
	subscriptionRequestErrorTypeUnknown string = "UNKNOWN"
	subscriptionRequestErrorTypeCONFIG  string = "CONFIG_ERROR"
	subscriptionRequestErrorTypeGRPC    string = "GRPC_ERROR"
)

func newTargetsStats() *targetsStats {
	return &targetsStats{
		subscribeResponseReceived: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "targets",
			Name:      "subscribe_response_received_count",
			Help:      "Number of subscribe responses received",
		}, []string{"target", "subscription"}),
		subscribeResponseReceivedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "subscribe",
			Name:      "number_of_received_subscribe_response_messages_total",
			Help:      "Total number of received subscribe response messages",
		}, []string{"source", "subscription"}),
		droppedSubscribeResponses: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "targets",
			Name:      "dropped_subscribe_responses_count",
			Help:      "Number of dropped subscribe responses",
		}, []string{"target", "subscription"}),
		subscriptionFailedCount: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "subscribe",
			Name:      "number_of_failed_subscribe_request_messages_total",
			Help:      "Total number of failed subscribe requests",
		}, []string{"target", "subscription", "error_type"}),
		targetStartRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "target",
			Name:      "start_retries_total",
			Help:      "Number of attempts to start a target whose start failed.",
		}, []string{"name"}),
		targetUPMetric: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "gnmic",
			Subsystem: "target",
			Name:      "up",
			Help:      "Has value 1 if the gNMI target is configured; otherwise, 0.",
		}, []string{"name"}),
		targetConnStateMetric: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "gnmic",
			Subsystem: "target",
			Name:      "connection_state",
			Help:      "The current gRPC connection state to the target. The value can be one of the following: 0(UNKNOWN), 1 (IDLE), 2 (CONNECTING), 3 (READY), 4 (TRANSIENT_FAILURE), or 5 (SHUTDOWN).",
		}, []string{"name"}),
	}
}

func (tm *TargetsManager) registerMetrics() {
	if tm.reg == nil {
		return
	}
	tm.reg.MustRegister(tm.stats.targetUPMetric)
	tm.reg.MustRegister(tm.stats.targetConnStateMetric)
	tm.reg.MustRegister(tm.stats.subscribeResponseReceived)
	tm.reg.MustRegister(tm.stats.subscribeResponseReceivedTotal)
	tm.reg.MustRegister(tm.stats.droppedSubscribeResponses)
	tm.reg.MustRegister(tm.stats.subscriptionFailedCount)
	tm.reg.MustRegister(tm.stats.targetStartRetries)

	tm.mu.RLock()
	for _, mt := range tm.targets {
		tm.updateTargetMetrics(mt)
	}

	tm.mu.RUnlock()
	go func() {
		ticker := time.NewTicker(targetMetricsUpdatePeriod)
		defer ticker.Stop()
		for {
			select {
			case <-tm.ctx.Done():
				return
			case <-ticker.C:
				tm.mu.RLock()
				for _, mt := range tm.targets {
					tm.updateTargetMetrics(mt)
				}
				tm.mu.RUnlock()
			}
		}
	}()
}

func (tm *TargetsManager) updateTargetMetrics(mt *ManagedTarget) {
	if mt.T == nil {
		tm.stats.targetUPMetric.WithLabelValues(mt.Name).Set(0)
		tm.stats.targetConnStateMetric.WithLabelValues(mt.Name).Set(0)
		return
	}
	tm.stats.targetUPMetric.WithLabelValues(mt.Name).Set(1)
	targetConnState := targetConnectionStateFromStr(mt.T.ConnState())
	tm.stats.targetConnStateMetric.WithLabelValues(mt.Name).Set(float64(targetConnState))
}

// deleteTargetMetrics removes every per-target metric series belonging to the
// named target from the registry. It is called when a target is removed from
// this instance (deleted, or reassigned to another cluster member) so that a
// decommissioned target does not linger forever as a phantom series (e.g.
// gnmic_target_up == 0, indistinguishable from a live-but-down target) and so
// that per-target metric cardinality does not grow unbounded with add/delete
// churn.
func (tm *TargetsManager) deleteTargetMetrics(name string) {
	// Gauges keyed by the single "name" label.
	tm.stats.targetUPMetric.DeleteLabelValues(name)
	tm.stats.targetConnStateMetric.DeleteLabelValues(name)
	tm.stats.targetStartRetries.DeleteLabelValues(name)
	// Counters keyed by "target" (or "source") plus additional labels
	// (subscription, error_type); delete every series that matches the target.
	tm.stats.subscribeResponseReceived.DeletePartialMatch(prometheus.Labels{"target": name})
	tm.stats.subscribeResponseReceivedTotal.DeletePartialMatch(prometheus.Labels{"source": name})
	tm.stats.droppedSubscribeResponses.DeletePartialMatch(prometheus.Labels{"target": name})
	tm.stats.subscriptionFailedCount.DeletePartialMatch(prometheus.Labels{"target": name})
}
