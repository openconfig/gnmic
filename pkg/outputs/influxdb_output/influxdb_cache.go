// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package influxdb_output

import (
	"context"
	"fmt"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"

	"github.com/openconfig/gnmic/pkg/cache"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/outputs"
)

func (i *influxDBOutput) initCache(ctx context.Context, name string) error {
	var err error
	cfg := i.cfg.Load()
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	c, err := cache.New(cfg.CacheConfig, cache.WithLogger(i.logger))
	if err != nil {
		return err
	}
	i.cacheMu.Lock()
	i.gnmiCache = c
	i.cacheTicker = time.NewTicker(cfg.CacheFlushTimer)
	i.done = make(chan struct{})
	i.cacheMu.Unlock()
	go i.runCache(ctx, name)
	return nil
}

func (i *influxDBOutput) stopCache() {
	if i.cache() != nil {
		ctx, cancel := context.WithTimeout(context.Background(), defaultWriteTimeout)
		i.readCache(ctx)
		cancel()
	}
	i.cacheMu.Lock()
	ticker := i.cacheTicker
	done := i.done
	c := i.gnmiCache
	i.cacheTicker = nil
	i.done = nil
	i.gnmiCache = nil
	i.cacheMu.Unlock()

	if ticker != nil {
		ticker.Stop()
	}
	if done != nil {
		close(done)
	}
	if c != nil {
		c.Stop()
	}
}

func (i *influxDBOutput) cache() cache.Cache {
	i.cacheMu.Lock()
	defer i.cacheMu.Unlock()
	return i.gnmiCache
}

func (i *influxDBOutput) runCache(ctx context.Context, name string) {
	i.cacheMu.Lock()
	done := i.done
	ticker := i.cacheTicker
	i.cacheMu.Unlock()
	if done == nil || ticker == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			cfg := i.cfg.Load()
			if cfg == nil {
				continue
			}
			i.logger.Debug("cache timer tick")
			i.readCache(ctx)
		}
	}
}

func (i *influxDBOutput) readCache(ctx context.Context) {
	c := i.cache()
	if c == nil {
		return
	}
	notifications, err := c.ReadAll()
	if err != nil {
		i.logger.Error("failed to read from cache", "err", err)
		return
	}
	cfg := i.cfg.Load()
	dc := i.dynCfg.Load()

	if cfg == nil || dc == nil {
		return
	}

	i.logger.Debug("read notifications", "notifications", notifications)

	events := make([]*formatters.EventMsg, 0, len(notifications))
	for subName, notifs := range notifications {
		// build events without processors
		for _, notif := range notifs {
			ievents, err := formatters.ResponseToEventMsgs(subName,
				&gnmi.SubscribeResponse{
					Response: &gnmi.SubscribeResponse_Update{Update: notif},
				},
				outputs.Meta{"subscription-name": subName})
			if err != nil {
				i.logger.Warn("failed to convert gNMI notifications to events", "err", err)
			}
			events = append(events, ievents...)
		}
	}

	for _, proc := range dc.evps {
		events = proc.Apply(events...)
	}

	resetChan := i.reset.Load()
	if resetChan == nil {
		return
	}
	for _, ev := range events {
		select {
		case <-ctx.Done():
			return
		case <-*resetChan:
			return
		case i.eventChan <- ev:
		}
	}
}

func cacheCfgEqual(a, b *cache.Config) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	// Compare the fields you actually use; example:
	return a.Type == b.Type &&
		a.Expiration == b.Expiration &&
		a.Debug == b.Debug &&
		a.Address == b.Address &&
		a.Timeout == b.Timeout &&
		a.Username == b.Username &&
		a.Password == b.Password &&
		a.MaxBytes == b.MaxBytes &&
		a.MaxMsgsPerSubscription == b.MaxMsgsPerSubscription &&
		a.FetchBatchSize == b.FetchBatchSize &&
		a.FetchWaitTime == b.FetchWaitTime
}
