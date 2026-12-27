package cluster_manager

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	defaultClusterMetricsUpdatePeriod = 10 * time.Second
)

type clusterStats struct {
	numberOfLockedTargets prometheus.Gauge
	isLeader              prometheus.Gauge
	lockerListFailed      *prometheus.CounterVec
}

func newClusterStats() *clusterStats {
	return &clusterStats{
		numberOfLockedTargets: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "gnmic",
			Subsystem: "cluster",
			Name:      "number_of_locked_targets",
			Help:      "number of locked targets",
		}),
		isLeader: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "gnmic",
			Subsystem: "cluster",
			Name:      "is_leader",
			Help:      "Has value 1 if this gnmic instance is the cluster leader, 0 otherwise",
		}),
		lockerListFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "cluster",
			Name:      "locker_list_failed_total",
			Help:      "Number of failed locker List queries while updating cluster gauges",
		}, []string{"query"}),
	}
}

func (c *ClusterManager) registerMetrics() {
	if c.reg == nil || c.stats == nil {
		return
	}
	for _, col := range []prometheus.Collector{
		c.stats.numberOfLockedTargets,
		c.stats.isLeader,
		c.stats.lockerListFailed,
	} {
		if err := c.reg.Register(col); err != nil {
			var are prometheus.AlreadyRegisteredError
			if errors.As(err, &are) {
				continue
			}
			if c.logger != nil {
				c.logger.Error("failed to register cluster metric", "error", err)
			}
		}
	}
}

func (c *ClusterManager) runClusterMetrics(ctx context.Context) {
	c.updateClusterMetrics(ctx)

	period := c.metricsUpdatePeriod
	if period <= 0 {
		period = defaultClusterMetricsUpdatePeriod
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.updateClusterMetrics(ctx)
		}
	}
}

func (c *ClusterManager) updateClusterMetrics(ctx context.Context) {
	if c.stats == nil || c.locker == nil || c.clusteringConfig == nil {
		return
	}
	period := c.metricsUpdatePeriod
	if period <= 0 {
		period = defaultClusterMetricsUpdatePeriod
	}
	timeout := period / 2

	leaderKey := fmt.Sprintf("gnmic/%s/leader", c.clusteringConfig.ClusterName)
	leaderCtx, cancel := context.WithTimeout(ctx, timeout)
	leader, err := c.locker.List(leaderCtx, leaderKey)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			if c.logger != nil {
				c.logger.Error("failed to get leader key", "error", err)
			}
			c.stats.lockerListFailed.WithLabelValues("leader").Inc()
		}
	} else if leader[leaderKey] == c.clusteringConfig.InstanceName {
		c.stats.isLeader.Set(1)
	} else {
		c.stats.isLeader.Set(0)
	}

	if ctx.Err() != nil {
		return
	}

	lockedNodesPrefix := targetsLockPrefix(c.clusteringConfig.ClusterName)
	lockedCtx, cancel := context.WithTimeout(ctx, timeout)
	lockedNodes, err := c.locker.List(lockedCtx, lockedNodesPrefix)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			if c.logger != nil {
				c.logger.Error("failed to get locked nodes key", "error", err)
			}
			c.stats.lockerListFailed.WithLabelValues("targets").Inc()
		}
		return
	}
	numLockedNodes := 0
	for _, v := range lockedNodes {
		if v == c.clusteringConfig.InstanceName {
			numLockedNodes++
		}
	}
	c.stats.numberOfLockedTargets.Set(float64(numLockedNodes))
}
