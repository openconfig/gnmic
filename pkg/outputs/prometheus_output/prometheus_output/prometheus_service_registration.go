// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package prometheus_output

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/consul/api"

	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/utils"
)

const (
	defaultServiceRegistrationAddress = "localhost:8500"
	defaultRegistrationCheckInterval  = 5 * time.Second
	defaultMaxServiceFail             = 3
)

type serviceRegistration struct {
	Address    string `mapstructure:"address,omitempty" json:"address,omitempty"`
	Datacenter string `mapstructure:"datacenter,omitempty" json:"datacenter,omitempty"`
	Username   string `mapstructure:"username,omitempty" json:"username,omitempty"`
	Password   string `mapstructure:"password,omitempty" json:"password,omitempty"`
	Token      string `mapstructure:"token,omitempty" json:"token,omitempty"`

	Name             string        `mapstructure:"name,omitempty" json:"name,omitempty"`
	CheckInterval    time.Duration `mapstructure:"check-interval,omitempty" json:"check-interval,omitempty"`
	MaxFail          int           `mapstructure:"max-fail,omitempty" json:"max-fail,omitempty"`
	Tags             []string      `mapstructure:"tags,omitempty" json:"tags,omitempty"`
	EnableHTTPCheck  bool          `mapstructure:"enable-http-check,omitempty" json:"enable-http-check,omitempty"`
	HTTPCheckAddress string        `mapstructure:"http-check-address,omitempty" json:"http-check-address,omitempty"`
	UseLock          bool          `mapstructure:"use-lock,omitempty" json:"use-lock,omitempty"`
	ServiceAddress   string        `mapstructure:"service-address,omitempty" json:"service-address,omitempty"`

	deregisterAfter  string
	id               string
	httpCheckAddress string
}

func (p *prometheusOutput) registerService(ctx context.Context) {
	cfg := p.cfg.Load()
	if cfg == nil {
		return
	}
	if cfg.ServiceRegistration == nil {
		return
	}
	var loopCancel context.CancelFunc
	defer func() {
		if loopCancel != nil {
			loopCancel()
		}
		p.logger.Info("deregistering service", "service", cfg.ServiceRegistration.Name)
	}()
	p.logger.Info("registering service", "service", cfg.ServiceRegistration.Name)
	var err error
	clientConfig := &api.Config{
		Address:    cfg.ServiceRegistration.Address,
		Scheme:     "http",
		Datacenter: cfg.ServiceRegistration.Datacenter,
		Token:      cfg.ServiceRegistration.Token,
		HttpClient: &http.Client{Timeout: 5 * time.Second},
	}
	if cfg.ServiceRegistration.Username != "" && cfg.ServiceRegistration.Password != "" {
		clientConfig.HttpAuth = &api.HttpBasicAuth{
			Username: cfg.ServiceRegistration.Username,
			Password: cfg.ServiceRegistration.Password,
		}
	}
	var doneCh <-chan struct{}
	var client *api.Client
INITCONSUL:
	if loopCancel != nil {
		loopCancel()
		loopCancel = nil
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			logging.LogErrUnlessCanceled(p.logger, ctx.Err(), "context canceled")
			if client != nil {
				err = client.Agent().ServiceDeregister(cfg.ServiceRegistration.id)
				if err != nil {
					p.logger.Warn("failed to deregister service in consul", "err", err)
				}
			}
			return
		}
	}
	client, err = api.NewClient(clientConfig)
	if err != nil {
		p.logger.Warn("failed to connect to consul", "err", err)
		_ = utils.SleepContext(ctx, time.Second)
		goto INITCONSUL
	}
	p.Lock()
	p.consulClient = client
	p.Unlock()
	self, err := client.Agent().Self()
	if err != nil {
		p.logger.Warn("failed to connect to consul", "err", err)
		_ = utils.SleepContext(ctx, time.Second)
		goto INITCONSUL
	}
	if consulCfg, ok := self["Config"]; ok {
		b, _ := json.Marshal(consulCfg)
		p.logger.Debug("consul agent config", "config", string(b))
	}
	var loopCtx context.Context
	loopCtx, loopCancel = context.WithCancel(ctx)
	doneCh = nil

	if cfg.ServiceRegistration.UseLock {
		doneCh, err = p.acquireAndKeepLock(loopCtx, client, cfg.ServiceRegistration.CheckInterval, "gnmic/"+cfg.clusterName+"/prometheus-output", []byte(cfg.ServiceRegistration.id))
		if err != nil {
			p.logger.Warn("failed to acquire lock", "err", err)
			_ = utils.SleepContext(ctx, time.Second)
			goto INITCONSUL
		}
	}

	ttlCheckID := "ttl:" + cfg.ServiceRegistration.id
	service := &api.AgentServiceRegistration{
		ID:      cfg.ServiceRegistration.id,
		Name:    cfg.ServiceRegistration.Name,
		Address: cfg.address,
		Port:    cfg.port,
		Tags:    cfg.ServiceRegistration.Tags,
		Checks: api.AgentServiceChecks{
			{
				CheckID:                        ttlCheckID,
				TTL:                            cfg.ServiceRegistration.CheckInterval.String(),
				DeregisterCriticalServiceAfter: cfg.ServiceRegistration.deregisterAfter,
			},
		},
	}
	if cfg.ServiceRegistration.EnableHTTPCheck {
		service.Checks = append(service.Checks, &api.AgentServiceCheck{
			CheckID:                        "http:" + cfg.ServiceRegistration.id,
			HTTP:                           cfg.ServiceRegistration.httpCheckAddress,
			Method:                         "GET",
			Interval:                       cfg.ServiceRegistration.CheckInterval.String(),
			TLSSkipVerify:                  true,
			DeregisterCriticalServiceAfter: cfg.ServiceRegistration.deregisterAfter,
		})
	}
	b, _ := json.Marshal(service)
	p.logger.Debug("registering service", "spec", string(b))
	err = client.Agent().ServiceRegister(service)
	if err != nil {
		loopCancel()
		p.logger.Error("failed to register service in consul", "err", err)
		return
	}

	err = client.Agent().UpdateTTL(ttlCheckID, "", api.HealthPassing)
	if err != nil {
		p.logger.Warn("failed to pass TTL check", "err", err)
	}
	ticker := time.NewTicker(cfg.ServiceRegistration.CheckInterval / 2)
	for {
		select {
		case <-ticker.C:
			err = client.Agent().UpdateTTL(ttlCheckID, "", api.HealthPassing)
			if err != nil {
				p.logger.Warn("failed to update TTL check to Passing", "err", err)
			}
		case <-ctx.Done():
			err = client.Agent().UpdateTTL(ttlCheckID, ctx.Err().Error(), api.HealthCritical)
			if err != nil {
				p.logger.Warn("failed to update TTL check to Critical", "err", err)
			}
			ticker.Stop()
			goto INITCONSUL
		case <-doneCh:
			ticker.Stop()
			goto INITCONSUL
		}
	}
}

func (p *prometheusOutput) setServiceRegistrationDefaults(c *config) {
	if c.ServiceRegistration.Address == "" {
		c.ServiceRegistration.Address = defaultServiceRegistrationAddress
	}
	if c.ServiceRegistration.CheckInterval <= 5*time.Second {
		c.ServiceRegistration.CheckInterval = defaultRegistrationCheckInterval
	}
	if c.ServiceRegistration.MaxFail <= 0 {
		c.ServiceRegistration.MaxFail = defaultMaxServiceFail
	}
	deregisterTimer := c.ServiceRegistration.CheckInterval * time.Duration(c.ServiceRegistration.MaxFail)
	c.ServiceRegistration.deregisterAfter = deregisterTimer.String()

	if !c.ServiceRegistration.EnableHTTPCheck {
		return
	}
	c.ServiceRegistration.httpCheckAddress = c.ServiceRegistration.HTTPCheckAddress
	if c.ServiceRegistration.httpCheckAddress != "" {
		c.ServiceRegistration.httpCheckAddress = filepath.Join(c.ServiceRegistration.httpCheckAddress, c.Path)
		if !strings.HasPrefix(c.ServiceRegistration.httpCheckAddress, "http") {
			c.ServiceRegistration.httpCheckAddress = "http://" + c.ServiceRegistration.httpCheckAddress
		}
		return
	}
	c.ServiceRegistration.httpCheckAddress = filepath.Join(c.Listen, c.Path)
	if !strings.HasPrefix(c.ServiceRegistration.httpCheckAddress, "http") {
		c.ServiceRegistration.httpCheckAddress = "http://" + c.ServiceRegistration.httpCheckAddress
	}
}

func (p *prometheusOutput) acquireLock(ctx context.Context, client *api.Client, checkInterval time.Duration, key string, val []byte) (string, error) {
	var err error
	var acquired = false
	writeOpts := new(api.WriteOptions)
	writeOpts = writeOpts.WithContext(ctx)
	kvPair := &api.KVPair{Key: key, Value: val}
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
			acquired = false
			kvPair.Session, _, err = client.Session().Create(
				&api.SessionEntry{
					Behavior:  "delete",
					TTL:       (checkInterval * 2).String(),
					LockDelay: 0,
				},
				writeOpts,
			)
			if err != nil {
				p.logger.Warn("failed creating session", "err", err)
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(time.Second):
				}
				continue
			}
			acquired, _, err = client.KV().Acquire(kvPair, writeOpts)
			if err != nil {
				p.logger.Warn("failed acquiring lock", "key", kvPair.Key, "err", err)
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(time.Second):
				}
				continue
			}

			if acquired {
				return kvPair.Session, nil
			}
			p.logger.Debug("failed acquiring lock: already locked", "key", kvPair.Key)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
	}
}

func (p *prometheusOutput) keepLock(ctx context.Context, client *api.Client, checkInterval time.Duration, sessionID string) (chan struct{}, chan error) {
	writeOpts := new(api.WriteOptions)
	writeOpts = writeOpts.WithContext(ctx)
	doneChan := make(chan struct{})
	errChan := make(chan error, 1)
	go func() {
		if sessionID == "" {
			errChan <- fmt.Errorf("unknown key")
			return
		}
		err := client.Session().RenewPeriodic(
			(checkInterval / 2).String(),
			sessionID,
			writeOpts,
			doneChan,
		)
		if err != nil {
			errChan <- err
		}
	}()

	return doneChan, errChan
}

func (p *prometheusOutput) acquireAndKeepLock(ctx context.Context, client *api.Client, checkInterval time.Duration, key string, val []byte) (<-chan struct{}, error) {
	sessionID, err := p.acquireLock(ctx, client, checkInterval, key, val)
	if err != nil {
		p.logger.Warn("failed to acquire lock", "err", err)
		return nil, err
	}

	doneCh, errCh := p.keepLock(ctx, client, checkInterval, sessionID)
	var closeOnce sync.Once
	closeDone := func() {
		closeOnce.Do(func() {
			close(doneCh)
		})
	}
	releaseLock := func() {
		_, err := client.KV().Delete(key, nil)
		if err != nil {
			p.logger.Warn("failed to delete lock from consul", "err", err)
		}
		_, err = client.Session().Destroy(sessionID, nil)
		if err != nil {
			p.logger.Warn("failed to destroy session in consul", "err", err)
		}
	}
	go func() {
		select {
		case <-ctx.Done():
			closeDone()
			releaseLock()
		case err := <-errCh:
			if ctx.Err() == nil {
				p.logger.Warn("failed maintaining the lock", "err", err)
			}
			closeDone()
			releaseLock()
		}
	}()
	return doneCh, nil
}
