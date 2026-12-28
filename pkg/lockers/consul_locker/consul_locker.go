// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package consul_locker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hashicorp/consul/api"

	"github.com/openconfig/gnmic/pkg/lockers"
	"github.com/openconfig/gnmic/pkg/logging"
)

const (
	defaultSessionTTL      = 10 * time.Second
	defaultRetryTimer      = 2 * time.Second
	defaultDelay           = 5 * time.Second
	defaultServerLockDelay = 15 * time.Second
)

func init() {
	lockers.Register("consul", func() lockers.Locker {
		return &ConsulLocker{
			Cfg:             &config{},
			m:               new(sync.Mutex),
			acquiredlocks:   make(map[string]*locks),
			attemptinglocks: make(map[string]*locks),
			logger:          logging.DiscardLogger(),
			services:        make(map[string]context.CancelFunc),
		}
	})
}

type ConsulLocker struct {
	Cfg             *config
	client          *api.Client
	logger          *slog.Logger
	m               *sync.Mutex
	acquiredlocks   map[string]*locks
	attemptinglocks map[string]*locks
	services        map[string]context.CancelFunc
}

type config struct {
	Address     string        `mapstructure:"address,omitempty" json:"address,omitempty"`
	Datacenter  string        `mapstructure:"datacenter,omitempty" json:"datacenter,omitempty"`
	Username    string        `mapstructure:"username,omitempty" json:"username,omitempty"`
	Password    string        `mapstructure:"password,omitempty" json:"password,omitempty"`
	Token       string        `mapstructure:"token,omitempty" json:"token,omitempty"`
	SessionTTL  time.Duration `mapstructure:"session-ttl,omitempty" json:"session-ttl,omitempty"`
	Delay       time.Duration `mapstructure:"delay,omitempty" json:"delay,omitempty"`
	RetryTimer  time.Duration `mapstructure:"retry-timer,omitempty" json:"retry-timer,omitempty"`
	RenewPeriod time.Duration `mapstructure:"renew-period,omitempty" json:"renew-period,omitempty"`
	Debug       bool          `mapstructure:"debug,omitempty" json:"debug,omitempty"`
}

type locks struct {
	sessionID string
	doneChan  chan struct{}
}

func (c *ConsulLocker) Init(ctx context.Context, cfg map[string]interface{}, opts ...lockers.Option) error {
	err := lockers.DecodeConfig(cfg, c.Cfg)
	if err != nil {
		return err
	}
	for _, opt := range opts {
		opt(c)
	}
	err = c.setDefaults()
	if err != nil {
		return err
	}
	clientConfig := &api.Config{
		Address:    c.Cfg.Address,
		Scheme:     "http",
		Datacenter: c.Cfg.Datacenter,
		Token:      c.Cfg.Token,
	}
	if c.Cfg.Username != "" && c.Cfg.Password != "" {
		clientConfig.HttpAuth = &api.HttpBasicAuth{
			Username: c.Cfg.Username,
			Password: c.Cfg.Password,
		}
	}
	c.client, err = api.NewClient(clientConfig)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(c.Cfg)
	c.logger.Debug("initialized consul locker", "config", string(b))
	return nil
}

func (c *ConsulLocker) Lock(ctx context.Context, key string, val []byte) (bool, error) {
	var err error
	var acquired bool
	writeOpts := new(api.WriteOptions)
	writeOpts = writeOpts.WithContext(ctx)
	kvPair := &api.KVPair{Key: key, Value: val}
	doneChan := make(chan struct{})
	defer func() {
		c.m.Lock()
		defer c.m.Unlock()
		delete(c.attemptinglocks, key)
	}()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-doneChan:
			return false, lockers.ErrCanceled
		default:
			acquired = false
			kvPair.Session, _, err = c.client.Session().Create(
				&api.SessionEntry{
					Behavior:  "delete",
					TTL:       c.Cfg.SessionTTL.String(),
					LockDelay: c.Cfg.Delay,
				},
				writeOpts,
			)
			if err != nil {
				c.logger.Warn("failed creating session", "err", err)
				time.Sleep(c.Cfg.RetryTimer)
				continue
			}
			c.m.Lock()
			c.attemptinglocks[key] = &locks{sessionID: kvPair.Session, doneChan: doneChan}
			c.m.Unlock()
			acquired, _, err = c.client.KV().Acquire(kvPair, writeOpts)
			if err != nil {
				c.logger.Warn("failed acquiring lock", "key", kvPair.Key, "err", err)
				time.Sleep(c.Cfg.RetryTimer)
				continue
			}

			if acquired {
				c.m.Lock()
				c.acquiredlocks[key] = &locks{sessionID: kvPair.Session, doneChan: doneChan}
				c.m.Unlock()
				return true, nil
			}
			if c.Cfg.Debug {
				c.logger.Debug("failed acquiring lock: already locked", "key", kvPair.Key)
			}
			time.Sleep(c.Cfg.RetryTimer)
		}
	}
}

func (c *ConsulLocker) KeepLock(ctx context.Context, key string) (chan struct{}, chan error) {
	writeOpts := new(api.WriteOptions)
	writeOpts = writeOpts.WithContext(ctx)

	c.m.Lock()
	sessionID := ""
	doneChan := make(chan struct{})
	if l, ok := c.acquiredlocks[key]; ok {
		sessionID = l.sessionID
		doneChan = l.doneChan
	}
	c.m.Unlock()
	// errChan is buffered so the goroutine below can always deliver its (single)
	// error and return, even after the consumer has stopped reading errChan
	// (e.g. once the target it belongs to is deleted and its context is canceled).
	// With an unbuffered channel the send blocks forever and the goroutine leaks,
	// accumulating one leaked goroutine per deleted target over time.
	errChan := make(chan error, 1)
	go func() {
		if sessionID == "" {
			errChan <- fmt.Errorf("unknown key")
			close(doneChan)
			return
		}
		err := c.client.Session().RenewPeriodic(c.Cfg.RenewPeriod.String(), sessionID, writeOpts, doneChan)
		if err != nil {
			errChan <- err
		}
	}()

	return doneChan, errChan
}

func (c *ConsulLocker) Unlock(ctx context.Context, key string) error {
	c.m.Lock()
	defer c.m.Unlock()
	wrOpts := new(api.WriteOptions).WithContext(ctx)
	// The entry is removed before calling consul so that a failed call
	// cannot leave behind an entry whose doneChan is already closed.
	if lock, ok := c.acquiredlocks[key]; ok {
		delete(c.acquiredlocks, key)
		closeDone(lock.doneChan)
		_, kvErr := c.client.KV().Delete(key, wrOpts)
		// Destroying the session also releases the key (Behavior "delete"),
		// so it is attempted even if the key delete failed.
		_, sErr := c.client.Session().Destroy(lock.sessionID, wrOpts)
		return errors.Join(kvErr, sErr)
	}
	if lock, ok := c.attemptinglocks[key]; ok {
		delete(c.attemptinglocks, key)
		closeDone(lock.doneChan)
		_, err := c.client.Session().Destroy(lock.sessionID, wrOpts)
		return err
	}
	return fmt.Errorf("unlock failed: unknown key %q", key)
}

// closeDone closes ch if it hasn't already been closed.
//
// ch must be non-nil and used exclusively for close-based signaling.
// All callers must hold c.m to serialize attempts to close ch.
func closeDone(ch chan struct{}) {
	select {
	case <-ch:
	default:
		close(ch)
	}
}

func (c *ConsulLocker) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Snapshot the acquired keys, then release the mutex before calling
	// Unlock: Unlock acquires c.m itself and sync.Mutex is not reentrant,
	// so calling it while holding c.m self-deadlocks the caller.
	c.m.Lock()
	keys := make([]string, 0, len(c.acquiredlocks))
	for k := range c.acquiredlocks {
		keys = append(keys, k)
	}
	c.m.Unlock()
	for _, k := range keys {
		if err := c.Unlock(ctx, k); err != nil {
			c.logger.Warn("failed to release lock on stop", "key", k, "err", err)
		}
	}
	return nil
}

func (c *ConsulLocker) SetLogger(logger *slog.Logger) {
	c.logger = lockers.BindLogger(logger, "consul")
}

// helpers

func (c *ConsulLocker) setDefaults() error {
	if c.Cfg.SessionTTL <= 0 {
		c.Cfg.SessionTTL = defaultSessionTTL
	}
	if c.Cfg.RetryTimer <= 0 {
		c.Cfg.RetryTimer = defaultRetryTimer
	}
	if c.Cfg.RenewPeriod <= 0 || c.Cfg.RenewPeriod >= c.Cfg.SessionTTL {
		c.Cfg.RenewPeriod = c.Cfg.SessionTTL / 2
	}
	if c.Cfg.Delay < 0 {
		c.Cfg.Delay = defaultDelay
	}
	if c.Cfg.Delay > 60*time.Second {
		c.Cfg.Delay = 60 * time.Second
	}
	return nil
}

func (c *ConsulLocker) String() string {
	b, err := json.Marshal(c.Cfg)
	if err != nil {
		return ""
	}
	return string(b)
}

func (c *ConsulLocker) LeaseDuration() time.Duration {
	ttl := defaultSessionTTL
	// When SessionEntry.LockDelay is 0, Consul's API omits lock_delay and the
	// server applies its built-in 15s default.
	delay := defaultServerLockDelay
	if c.Cfg != nil {
		if c.Cfg.SessionTTL > 0 {
			ttl = c.Cfg.SessionTTL
		}
		switch {
		case c.Cfg.Delay < 0:
			delay = defaultDelay
		case c.Cfg.Delay == 0:
			delay = defaultServerLockDelay
		case c.Cfg.Delay > 60*time.Second:
			delay = 60 * time.Second
		default:
			delay = c.Cfg.Delay
		}
	}
	return ttl + delay
}

func (c *ConsulLocker) RetryInterval() time.Duration {
	if c.Cfg != nil && c.Cfg.RetryTimer > 0 {
		return c.Cfg.RetryTimer
	}
	return defaultRetryTimer
}
