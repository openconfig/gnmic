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
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/consul/api"
	"github.com/jellydator/ttlcache/v3"
	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/protobuf/proto"

	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/api/utils"
	"github.com/openconfig/gnmic/pkg/cache"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/gtemplate"
	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/outputs"
	promcom "github.com/openconfig/gnmic/pkg/outputs/prometheus_output"
	gutils "github.com/openconfig/gnmic/pkg/utils"
	"github.com/zestor-dev/zestor/store"
)

const (
	outputType        = "prometheus"
	defaultListen     = ":9804"
	defaultPath       = "/metrics"
	defaultExpiration = time.Minute
	// this is used to timeout the collection method
	// in case it drags for too long
	defaultTimeout    = 10 * time.Second
	defaultNumWorkers = 1
	defaultBufferSize = 10_000
)

func init() {
	outputs.Register(outputType, func() outputs.Output {
		return &prometheusOutput{}
	})
}

type prometheusOutput struct {
	outputs.BaseOutput

	cfg       *atomic.Pointer[config]
	dynCfg    *atomic.Pointer[dynConfig]
	logger    *slog.Logger
	eventChan *atomic.Pointer[chan *formatters.EventMsg]
	msgChan   *atomic.Pointer[chan *outputs.ProtoMsg]

	wg       *sync.WaitGroup
	server   *http.Server
	listener net.Listener

	updateMu sync.Mutex
	sync.Mutex
	entries map[uint64]*promcom.PromMetric

	consulClient *api.Client
	regWG        sync.WaitGroup
	instanceName string

	gnmiCache   cache.Cache
	targetsMeta *ttlcache.Cache[string, outputs.Meta]

	reg    *prometheus.Registry
	store  store.Store[any]
	runCfn context.CancelFunc
	runCtx context.Context
}

type dynConfig struct {
	targetTpl *template.Template
	evps      []formatters.EventProcessor
	mb        *promcom.MetricBuilder
}

type config struct {
	Name                   string               `mapstructure:"name,omitempty" json:"name,omitempty"`
	Listen                 string               `mapstructure:"listen,omitempty" json:"listen,omitempty"`
	TLS                    *types.TLSConfig     `mapstructure:"tls,omitempty" json:"tls,omitempty"`
	Path                   string               `mapstructure:"path,omitempty" json:"path,omitempty"`
	Expiration             time.Duration        `mapstructure:"expiration,omitempty" json:"expiration,omitempty"`
	MetricPrefix           string               `mapstructure:"metric-prefix,omitempty" json:"metric-prefix,omitempty"`
	AppendSubscriptionName bool                 `mapstructure:"append-subscription-name,omitempty" json:"append-subscription-name,omitempty"`
	ExportTimestamps       bool                 `mapstructure:"export-timestamps,omitempty" json:"export-timestamps,omitempty"`
	OverrideTimestamps     bool                 `mapstructure:"override-timestamps,omitempty" json:"override-timestamps,omitempty"`
	AddTarget              string               `mapstructure:"add-target,omitempty" json:"add-target,omitempty"`
	TargetTemplate         string               `mapstructure:"target-template,omitempty" json:"target-template,omitempty"`
	StringsAsLabels             bool                 `mapstructure:"strings-as-labels,omitempty" json:"strings-as-labels,omitempty"`
	StringsAsSingleMetricLabels bool                 `mapstructure:"strings-as-single-metric-labels,omitempty" json:"strings-as-single-metric-labels,omitempty"`
	Debug                  bool                 `mapstructure:"debug,omitempty" json:"debug,omitempty"`
	EventProcessors        []string             `mapstructure:"event-processors,omitempty" json:"event-processors,omitempty"`
	ServiceRegistration    *serviceRegistration `mapstructure:"service-registration,omitempty" json:"service-registration,omitempty"`
	Timeout                time.Duration        `mapstructure:"timeout,omitempty" json:"timeout,omitempty"`
	CacheConfig            *cache.Config        `mapstructure:"cache,omitempty" json:"cache-config,omitempty"`
	NumWorkers             int                  `mapstructure:"num-workers,omitempty" json:"num-workers,omitempty"`
	BufferSize             int                  `mapstructure:"buffer-size,omitempty" json:"buffer-size,omitempty"`
	EnableMetrics          bool                 `mapstructure:"enable-metrics,omitempty" json:"enable-metrics,omitempty"`

	clusterName string
	address     string
	port        int
}

func (c *config) LogValue() slog.Value {
	return logging.RedactedValue(c)
}

func (p *prometheusOutput) String() string {
	cfg := p.cfg.Load()
	if cfg == nil {
		return ""
	}
	return logging.RedactedJSON(cfg)
}

func (p *prometheusOutput) buildEventProcessors(cfg *config) ([]formatters.EventProcessor, error) {
	tcs, ps, acts, err := gutils.GetConfigMaps(context.Background(), p.store)
	if err != nil {
		return nil, err
	}
	return formatters.MakeEventProcessors(p.logger, cfg.EventProcessors, ps, tcs, acts)
}

func (p *prometheusOutput) setLogger(logger *slog.Logger, name string) {
	p.logger = outputs.BindLogger(logger, outputType, name)
}

func (p *prometheusOutput) init() {
	p.cfg = new(atomic.Pointer[config])
	p.dynCfg = new(atomic.Pointer[dynConfig])
	p.logger = logging.DiscardLogger()
	p.msgChan = new(atomic.Pointer[chan *outputs.ProtoMsg])
	p.eventChan = new(atomic.Pointer[chan *formatters.EventMsg])
	p.wg = new(sync.WaitGroup)
	p.entries = make(map[uint64]*promcom.PromMetric)
}

func (p *prometheusOutput) Init(ctx context.Context, name string, cfg map[string]any, opts ...outputs.Option) error {
	p.init() // init struct fields
	runCtx, runCfn := context.WithCancel(ctx)
	p.runCtx, p.runCfn = runCtx, runCfn
	newCfg := new(config)
	err := outputs.DecodeConfig(cfg, newCfg)
	if err != nil {
		return err
	}
	if newCfg.Name == "" {
		newCfg.Name = name
	}

	options := &outputs.OutputOptions{}
	for _, opt := range opts {
		if err := opt(options); err != nil {
			return err
		}
	}

	p.store = options.Store

	// apply logger
	p.setLogger(options.Logger, newCfg.Name)

	// set defaults
	err = p.setDefaultsFor(newCfg)
	if err != nil {
		return err
	}

	eventChan := make(chan *formatters.EventMsg, newCfg.BufferSize)
	p.eventChan.Store(&eventChan)
	msgChan := make(chan *outputs.ProtoMsg, newCfg.BufferSize)
	p.msgChan.Store(&msgChan)

	// initialize registry
	p.reg = options.Registry
	err = p.registerMetrics()
	if err != nil {
		return err
	}
	p.instanceName = options.Name
	if p.instanceName == "" {
		p.instanceName = name
	}
	p.setName(p.instanceName, newCfg)
	p.setClusterName(options.ClusterName, newCfg)

	p.cfg.Store(newCfg)

	dc := new(dynConfig)

	// initialize target template
	if newCfg.TargetTemplate == "" {
		dc.targetTpl = outputs.DefaultTargetTemplate
	} else if newCfg.AddTarget != "" {
		dc.targetTpl, err = gtemplate.CreateTemplate("target-template", newCfg.TargetTemplate)
		if err != nil {
			return err
		}
		dc.targetTpl = dc.targetTpl.Funcs(outputs.TemplateFuncs)
	}
	// initialize event processors
	dc.evps, err = p.buildEventProcessors(newCfg)
	if err != nil {
		return err
	}

	dc.mb = &promcom.MetricBuilder{
		Prefix:                      newCfg.MetricPrefix,
		AppendSubscriptionName:      newCfg.AppendSubscriptionName,
		StringsAsLabels:             newCfg.StringsAsLabels,
		StringsAsSingleMetricLabels: newCfg.StringsAsSingleMetricLabels,
		OverrideTimestamps:          newCfg.OverrideTimestamps,
		ExportTimestamps:            newCfg.ExportTimestamps,
	}

	p.dynCfg.Store(dc)

	if newCfg.CacheConfig != nil {
		p.gnmiCache, err = cache.New(
			newCfg.CacheConfig,
			cache.WithLogger(p.logger),
		)
		if err != nil {
			return err
		}
		p.targetsMeta = ttlcache.New(ttlcache.WithTTL[string, outputs.Meta](newCfg.Expiration))
	}

	// create prometheus registry
	registry := prometheus.NewRegistry()

	err = registry.Register(p)
	if err != nil {
		return err
	}
	// create http server
	promHandler := promhttp.HandlerFor(registry, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})

	mux := http.NewServeMux()
	mux.Handle(newCfg.Path, promHandler)

	server := &http.Server{
		Addr:    newCfg.Listen,
		Handler: mux,
	}
	p.server = server

	// create tcp listener
	listener, err := p.createListenerFor(newCfg)
	if err != nil {
		return err
	}
	p.listener = listener

	// start worker
	p.wg.Add(newCfg.NumWorkers)
	for i := 0; i < newCfg.NumWorkers; i++ {
		go p.worker(runCtx, msgChan, eventChan)
	}

	if newCfg.CacheConfig == nil {
		p.wg.Add(1)
		go func(ctx context.Context) {
			defer p.wg.Done()
			p.expireMetricsPeriodic(ctx)
		}(runCtx)
	}

	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer listener.Close()
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			p.logger.Error("prometheus server error", "err", err)
		}
	}()
	p.startServiceRegistration(runCtx)
	p.logger.Info("initialized prometheus output", slog.Any("config", p.String()))
	return nil
}

func (p *prometheusOutput) Validate(cfg map[string]any) error {
	ncfg := new(config)
	err := outputs.DecodeConfig(cfg, ncfg)
	if err != nil {
		return err
	}
	err = p.setDefaultsFor(ncfg)
	if err != nil {
		return err
	}
	_, err = gtemplate.CreateTemplate("target-template", ncfg.TargetTemplate)
	if err != nil {
		return err
	}
	return nil
}

func (p *prometheusOutput) Update(ctx context.Context, cfg map[string]any) error {
	p.updateMu.Lock()
	defer p.updateMu.Unlock()

	// decode new config
	newCfg := new(config)
	if err := outputs.DecodeConfig(cfg, newCfg); err != nil {
		return err
	}

	currCfg := p.cfg.Load()
	dc := new(dynConfig)
	// apply defaults and derived fields for the new config
	tmp := *newCfg      // copy for mutation
	if currCfg != nil { // init name and service registration name, id and tags
		tmp.Name = currCfg.Name
		tmp.clusterName = currCfg.clusterName
		if tmp.ServiceRegistration != nil {
			if tmp.ServiceRegistration.Name == "" {
				if currCfg.ServiceRegistration != nil && currCfg.ServiceRegistration.Name != "" {
					tmp.ServiceRegistration.Name = currCfg.ServiceRegistration.Name
				} else {
					tmp.ServiceRegistration.Name = fmt.Sprintf("prometheus-%s", tmp.Name)
				}
			}
			tmp.ServiceRegistration.Tags = append([]string(nil), tmp.ServiceRegistration.Tags...)
			p.setName(p.instanceName, &tmp)
			p.setClusterName(tmp.clusterName, &tmp)
		}
	}
	if err := p.setDefaultsFor(&tmp); err != nil { // factor setDefaults to accept *config
		return err
	}

	// rebuild objects that depend on config
	dc.targetTpl = outputs.DefaultTargetTemplate
	if tmp.TargetTemplate != "" {
		t, err := gtemplate.CreateTemplate("target-template", tmp.TargetTemplate)
		if err != nil {
			return err
		}
		dc.targetTpl = t.Funcs(outputs.TemplateFuncs)
	}

	// event processors
	var err error
	prevDC := p.dynCfg.Load()
	if currCfg == nil || slices.Compare(currCfg.EventProcessors, newCfg.EventProcessors) != 0 {
		dc.evps, err = p.buildEventProcessors(&tmp)
		if err != nil {
			return err
		}
	} else if prevDC != nil {
		dc.evps = prevDC.evps
	}

	// metric builder
	dc.mb = &promcom.MetricBuilder{
		Prefix:                      tmp.MetricPrefix,
		AppendSubscriptionName:      tmp.AppendSubscriptionName,
		StringsAsLabels:             tmp.StringsAsLabels,
		StringsAsSingleMetricLabels: tmp.StringsAsSingleMetricLabels,
		OverrideTimestamps:          tmp.OverrideTimestamps,
		ExportTimestamps:            tmp.ExportTimestamps,
	}

	// rebuild http objects if needed
	p.Lock()
	hasServer := p.server != nil
	p.Unlock()
	rebuildHTTPServer := p.needHTTPRebuild(currCfg, &tmp, hasServer)
	var newMux *http.ServeMux
	if rebuildHTTPServer {
		reg := prometheus.NewRegistry()
		if err := reg.Register(p); err != nil {
			return err
		}
		promHandler := promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})
		newMux = http.NewServeMux()
		newMux.Handle(tmp.Path, promHandler)
	}

	// cache rebuild if CacheConfig toggled or changed
	var newCache cache.Cache
	var newTargetsMeta *ttlcache.Cache[string, outputs.Meta]
	if !cacheEqual(currCfg.CacheConfig, tmp.CacheConfig) {
		if tmp.CacheConfig != nil {
			c, err := cache.New(tmp.CacheConfig, cache.WithLogger(p.logger))
			if err != nil {
				return err
			}
			newCache = c
			newTargetsMeta = ttlcache.New(ttlcache.WithTTL[string, outputs.Meta](tmp.Expiration))
		}
	} else {
		// keep existing cache/meta if not changed
		p.Lock()
		newCache = p.gnmiCache
		newTargetsMeta = p.targetsMeta
		p.Unlock()
	}

	swapChannels := channelNeedsSwap(currCfg, &tmp)

	var newListener net.Listener
	var newServer *http.Server
	if rebuildHTTPServer {
		p.Lock()
		bound := p.listener
		p.Unlock()
		reusePort := currCfg != nil && listenPortBound(bound, currCfg.Listen) == listenPort(tmp.Listen)
		if reusePort {
			p.closeHTTPServer()
		}
		var err error
		newListener, err = p.createListenerFor(&tmp)
		if err != nil {
			if reusePort && currCfg != nil {
				if restoreErr := p.serveHTTP(currCfg); restoreErr != nil {
					p.logger.Error("failed to restore prometheus HTTP server", "err", restoreErr)
				}
			}
			if newListener != nil {
				_ = newListener.Close()
			}
			return err
		}
		if !reusePort {
			p.closeHTTPServer()
		}
		newServer = &http.Server{
			Addr:    tmp.Listen,
			Handler: newMux,
		}
	}

	// swap under lock
	p.Lock()
	oldRunCfn := p.runCfn
	oldCache := p.gnmiCache

	p.cfg.Store(&tmp)
	p.dynCfg.Store(dc)

	if newCache != nil || (oldCache != nil && tmp.CacheConfig == nil) {
		p.gnmiCache = newCache
		p.targetsMeta = newTargetsMeta
	}

	var newMsgChan, oldMsgChan chan *outputs.ProtoMsg
	var newEventChan, oldEventChan chan *formatters.EventMsg
	if swapChannels {
		newMsgChan = make(chan *outputs.ProtoMsg, tmp.BufferSize)
		newEventChan = make(chan *formatters.EventMsg, tmp.BufferSize)
		oldMsgChan = *p.msgChan.Load()
		oldEventChan = *p.eventChan.Load()
		p.msgChan.Store(&newMsgChan)
		p.eventChan.Store(&newEventChan)
	} else {
		newMsgChan = *p.msgChan.Load()
		newEventChan = *p.eventChan.Load()
	}

	// create a new worker ctx
	runCtx, runCfn := context.WithCancel(ctx)
	p.runCtx, p.runCfn = runCtx, runCfn
	if newServer != nil {
		p.server = newServer
		p.listener = newListener
	}
	p.Unlock()

	if newServer != nil && newListener != nil {
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer newListener.Close()
			if err := newServer.Serve(newListener); err != nil && err != http.ErrServerClosed {
				p.logger.Error("prometheus server error", "err", err)
			}
		}()
	}

	// 1. Start new workers so new channels have consumers immediately.
	p.wg.Add(tmp.NumWorkers)
	for i := 0; i < tmp.NumWorkers; i++ {
		go p.worker(runCtx, newMsgChan, newEventChan)
	}
	// 2. Drain buffered messages from old channels into new ones.
	//    Old workers may still be running and consuming from old channels
	//    concurrently -- that is safe because those messages get processed
	//    into p.entries by the old workers.
	if swapChannels {
		drainChan(ctx, oldMsgChan, newMsgChan)
		drainChan(ctx, oldEventChan, newEventChan)
	}
	// 3. Cancel old workers last, after drain is complete.
	if oldRunCfn != nil {
		oldRunCfn()
	}
	p.waitServiceRegistration(5 * time.Second)

	if tmp.CacheConfig == nil {
		p.wg.Add(1)
		go func(ctx context.Context) {
			defer p.wg.Done()
			p.expireMetricsPeriodic(ctx)
		}(runCtx)
	}

	p.startServiceRegistration(runCtx)

	p.logger.Info("updated prometheus output", slog.Any("config", p.String()))
	return nil
}

func (p *prometheusOutput) startServiceRegistration(ctx context.Context) {
	p.regWG.Add(1)
	go func() {
		defer p.regWG.Done()
		p.registerService(ctx)
	}()
}

func (p *prometheusOutput) waitServiceRegistration(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		p.regWG.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		p.logger.Warn("timed out waiting for prometheus service registration to stop")
	}
}

func listenPort(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return port
}

func listenPortBound(listener net.Listener, configured string) string {
	if listener != nil {
		if addr, ok := listener.Addr().(*net.TCPAddr); ok && addr.Port != 0 {
			return strconv.Itoa(addr.Port)
		}
	}
	return listenPort(configured)
}

// closeHTTPServer closes the current HTTP server and its listener.
// Server.Close only closes listeners that Serve has already registered, so the
// listener is closed explicitly to release the port even if Serve has not started.
func (p *prometheusOutput) closeHTTPServer() {
	p.Lock()
	server := p.server
	listener := p.listener
	p.server = nil
	p.listener = nil
	p.Unlock()
	if server != nil {
		_ = server.Close()
	}
	if listener != nil {
		_ = listener.Close()
	}
}

func (p *prometheusOutput) serveHTTP(c *config) error {
	reg := prometheus.NewRegistry()
	if err := reg.Register(p); err != nil {
		return err
	}
	promHandler := promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})
	mux := http.NewServeMux()
	mux.Handle(c.Path, promHandler)
	listener, err := p.createListenerFor(c)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr:    c.Listen,
		Handler: mux,
	}
	p.Lock()
	p.server = server
	p.listener = listener
	p.Unlock()
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer listener.Close()
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			p.logger.Error("prometheus server error", "err", err)
		}
	}()
	return nil
}

func (p *prometheusOutput) UpdateProcessor(name string, pcfg map[string]any) error {
	cfg := p.cfg.Load()
	dc := p.dynCfg.Load()

	newEvps, changed, err := outputs.UpdateProcessorInSlice(
		p.logger,
		p.store,
		cfg.EventProcessors,
		dc.evps,
		name,
		pcfg,
	)
	if err != nil {
		return err
	}
	if changed {
		newDC := *dc
		newDC.evps = newEvps
		p.dynCfg.Store(&newDC)
		p.logger.Info("updated event processor", "name", name)
	}
	return nil
}

func (p *prometheusOutput) needHTTPRebuild(old, new *config, hasServer bool) bool {
	if !hasServer || old == nil || new == nil {
		return true
	}
	return old.Listen != new.Listen ||
		old.Path != new.Path ||
		!old.TLS.Equal(new.TLS)
}

func (p *prometheusOutput) createListenerFor(c *config) (net.Listener, error) {
	if c.TLS == nil {
		return net.Listen("tcp", c.Listen)
	}
	tlsConfig, err := utils.NewTLSConfig(
		c.TLS.CaFile, c.TLS.CertFile, c.TLS.KeyFile, c.TLS.ClientAuth, true, true, false,
	)
	if err != nil {
		return nil, err
	}
	return tls.Listen("tcp", c.Listen, tlsConfig)
}

// Write implements the outputs.Output interface
func (p *prometheusOutput) Write(ctx context.Context, rsp proto.Message, meta outputs.Meta) {
	if rsp == nil {
		return
	}

	cfg := p.cfg.Load()
	if cfg == nil {
		return
	}

	msgChan := *p.msgChan.Load()
	wctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	select {
	case <-ctx.Done():
		return
	case msgChan <- outputs.NewProtoMsg(rsp, meta):
	case <-wctx.Done():
		if cfg.Debug {
			p.logger.Warn("write expired", "timeout", cfg.Timeout)
		}
		return
	}
}

func (p *prometheusOutput) WriteEvent(ctx context.Context, ev *formatters.EventMsg) {
	dc := p.dynCfg.Load()
	cfg := p.cfg.Load()
	if dc == nil || cfg == nil {
		return
	}
	var evs = []*formatters.EventMsg{ev}
	for _, proc := range dc.evps {
		evs = proc.Apply(evs...)
	}
	eventChan := *p.eventChan.Load()
	for _, pev := range evs {
		select {
		case <-ctx.Done():
			return
		case eventChan <- pev:
			continue
		default:
		}
		wctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		select {
		case <-ctx.Done():
			cancel()
			return
		case eventChan <- pev:
			cancel()
		case <-wctx.Done():
			cancel()
			if cfg.Debug {
				p.logger.Warn("write event expired", "timeout", cfg.Timeout)
			}
			return
		}
	}
}

func (p *prometheusOutput) Close() error {
	p.Lock()
	consulClient := p.consulClient
	gnmiCache := p.gnmiCache
	server := p.server
	listener := p.listener
	runCfn := p.runCfn
	cfg := p.cfg.Load()
	p.Unlock()

	var err error
	if consulClient != nil && cfg != nil && cfg.ServiceRegistration != nil {
		err = consulClient.Agent().ServiceDeregister(cfg.ServiceRegistration.id)
		if err != nil {
			// ignore 404 and unknown service ID errors
			if !strings.Contains(err.Error(), "404") &&
				!strings.Contains(err.Error(), "Unknown service ID") {
				p.logger.Warn("failed to deregister consul service", "err", err)
			}
		}
	}
	if runCfn != nil {
		runCfn()
	}
	p.waitServiceRegistration(5 * time.Second)
	if gnmiCache != nil {
		gnmiCache.Stop()
	}
	if server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = server.Shutdown(ctx)
		if err != nil {
			p.logger.Error("failed to shutdown http server", "err", err)
		}
	}
	if listener != nil {
		_ = listener.Close()
	}
	p.logger.Info("closed")
	p.wg.Wait()
	return nil
}

// Describe implements prometheus.Collector
func (p *prometheusOutput) Describe(ch chan<- *prometheus.Desc) {}

// Collect implements prometheus.Collector
func (p *prometheusOutput) Collect(ch chan<- prometheus.Metric) {
	cfg := p.cfg.Load()
	if cfg == nil {
		return
	}

	if cfg.CacheConfig != nil {
		p.Lock()
		defer p.Unlock()
		p.collectFromCache(ch)
		return
	}
	p.Lock()
	// No cache
	// run expire before exporting metrics
	p.expireMetrics()

	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()

	// snapshot the entries map
	entries := make([]*promcom.PromMetric, 0, len(p.entries))
	for _, e := range p.entries {
		entries = append(entries, e)
	}

	p.Unlock()

	for _, entry := range entries {
		select {
		case <-ctx.Done():
			p.logger.Warn("collection context terminated", "err", ctx.Err())
			return
		case ch <- entry:
		}
	}
}

func (p *prometheusOutput) worker(ctx context.Context, msgChan <-chan *outputs.ProtoMsg, eventChan <-chan *formatters.EventMsg) {
	defer p.wg.Done()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-eventChan:
			p.workerHandleEvent(ev)
		case m := <-msgChan:
			p.workerHandleProto(ctx, m)
		}
	}
}

func (p *prometheusOutput) workerHandleProto(ctx context.Context, m *outputs.ProtoMsg) {
	pmsg := m.GetMsg()
	cfg := p.cfg.Load()
	dc := p.dynCfg.Load()

	if cfg == nil || dc == nil {
		return
	}
	p.Lock()
	gnmiCache := p.gnmiCache
	targetsMeta := p.targetsMeta
	p.Unlock()

	switch pmsg := pmsg.(type) {
	case *gnmi.SubscribeResponse:
		meta := m.GetMeta()
		measName := "default"
		if subName, ok := meta["subscription-name"]; ok {
			measName = subName
		}
		var err error
		pmsg, err = outputs.AddSubscribeResponseTarget(pmsg, m.GetMeta(), cfg.AddTarget, dc.targetTpl)
		if err != nil {
			p.logger.Warn("failed to add target to response", "err", err)
		}
		if gnmiCache != nil {
			gnmiCache.Write(ctx, measName, pmsg)
			target := utils.GetHost(meta["source"])
			targetsMeta.Set(measName+"/"+target, meta, ttlcache.DefaultTTL)
			return
		}
		events, err := formatters.ResponseToEventMsgs(measName, pmsg, meta, dc.evps...)
		if err != nil {
			p.logger.Warn("failed to convert message to event", "err", err)
		}
		p.workerHandleEvent(events...)
	}
}

type metricAndKey struct {
	k uint64
	m *promcom.PromMetric
}

func (p *prometheusOutput) workerHandleEvent(evs ...*formatters.EventMsg) {
	cfg := p.cfg.Load()
	dc := p.dynCfg.Load()
	if cfg == nil || dc == nil {
		return
	}
	p.logger.Debug("got event to store", "events", evs)
	mks := make([]*metricAndKey, 0, len(evs))
	for _, ev := range evs {
		for _, pm := range dc.mb.MetricsFromEvent(ev, time.Now()) {
			mks = append(mks, &metricAndKey{
				m: pm,
				k: pm.CalculateKey(),
			})
		}
	}
	p.Lock()

	defer p.Unlock()
	for _, mk := range mks {
		//	key := pm.CalculateKey()
		e, ok := p.entries[mk.k]
		// if the entry key is not present add it to the map.
		// if present add it only if the entry timestamp is newer than the
		// existing one.
		if !ok || mk.m.Time == nil || e.Time == nil || e.Time.Before(*mk.m.Time) {
			p.entries[mk.k] = mk.m
			p.logger.Debug("saved metric", "key", mk.k, "metric", mk.m)
		}
	}
}

func (p *prometheusOutput) expireMetrics() {
	cfg := p.cfg.Load()
	if cfg == nil || cfg.Expiration <= 0 {
		return
	}
	expiry := time.Now().Add(-cfg.Expiration)
	for k, e := range p.entries {
		if cfg.ExportTimestamps && e.Time != nil {
			if e.Time.Before(expiry) {
				delete(p.entries, k)
			}
			continue
		}
		if e.AddedAt.Before(expiry) {
			delete(p.entries, k)
		}
	}
}

func (p *prometheusOutput) expireMetricsPeriodic(ctx context.Context) {
	cfg := p.cfg.Load()
	if cfg == nil || cfg.Expiration <= 0 {
		return
	}

	p.Lock()
	prometheusNumberOfMetrics.WithLabelValues(cfg.Name).Set(float64(len(p.entries)))
	p.Unlock()

	ticker := time.NewTicker(cfg.Expiration)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cfg := p.cfg.Load()
			if cfg == nil {
				continue
			}
			p.Lock()
			p.expireMetrics()
			prometheusNumberOfMetrics.WithLabelValues(cfg.Name).Set(float64(len(p.entries)))
			p.Unlock()
		}
	}
}

func channelNeedsSwap(old, nw *config) bool {
	if old == nil || nw == nil {
		return true
	}
	return old.BufferSize != nw.BufferSize
}

func drainChan[T any](ctx context.Context, old <-chan T, new chan<- T) {
	for {
		select {
		case msg, ok := <-old:
			if !ok {
				return
			}
			select {
			case new <- msg:
			case <-ctx.Done():
				return
			}
		case <-ctx.Done():
			return
		default:
			return
		}
	}
}

func (p *prometheusOutput) setDefaultsFor(c *config) error {
	if c.Listen == "" {
		c.Listen = defaultListen
	}
	if c.Path == "" {
		c.Path = defaultPath
	}
	if c.Expiration == 0 {
		c.Expiration = defaultExpiration
	}
	if c.CacheConfig != nil && c.AddTarget == "" {
		c.AddTarget = "if-not-present"
	}
	if c.Timeout <= 0 {
		c.Timeout = defaultTimeout
	}
	if c.NumWorkers <= 0 {
		c.NumWorkers = defaultNumWorkers
	}
	if c.BufferSize <= 0 {
		c.BufferSize = defaultBufferSize
	}
	if c.ServiceRegistration == nil {
		return nil
	}

	p.setServiceRegistrationDefaults(c)
	var err error
	var port string
	switch {
	case c.ServiceRegistration.ServiceAddress != "":
		c.address, port, err = net.SplitHostPort(c.ServiceRegistration.ServiceAddress)
		if err != nil {
			// if service-address does not include a port number, use the port number from the listen field
			if strings.Contains(err.Error(), "missing port in address") {
				c.address = c.ServiceRegistration.ServiceAddress
				_, port, err = net.SplitHostPort(c.Listen)
				if err != nil {
					p.logger.Error("invalid 'listen' field format", "err", err)
					return err
				}
				c.port, err = strconv.Atoi(port)
				if err != nil {
					p.logger.Error("invalid 'listen' field format", "err", err)
					return err
				}
				return nil
			}
			// if the error is not related to a missing port, fail
			p.logger.Error("invalid 'service-registration.service-address' field format", "err", err)
			return err
		}
		// the service-address contains both an address and a port number
		c.port, err = strconv.Atoi(port)
		if err != nil {
			p.logger.Error("invalid 'service-registration.service-address' field format", "err", err)
			return err
		}
	default:
		c.address, port, err = net.SplitHostPort(c.Listen)
		if err != nil {
			p.logger.Error("invalid 'listen' field format", "err", err)
			return err
		}
		c.port, err = strconv.Atoi(port)
		if err != nil {
			p.logger.Error("invalid 'listen' field format", "err", err)
			return err
		}
	}

	return nil
}

func (p *prometheusOutput) setName(name string, cfg *config) {
	if cfg.Name == "" {
		cfg.Name = name
	}
	if cfg.ServiceRegistration != nil {
		if cfg.ServiceRegistration.Name == "" {
			cfg.ServiceRegistration.Name = fmt.Sprintf("prometheus-%s", cfg.Name)
		}
		if name == "" {
			name = uuid.New().String()
		}
		cfg.ServiceRegistration.id = fmt.Sprintf("%s-%s", cfg.ServiceRegistration.Name, name)
		cfg.ServiceRegistration.Tags = append(cfg.ServiceRegistration.Tags, fmt.Sprintf("gnmic-instance=%s", name))
	}
}

func (p *prometheusOutput) setClusterName(name string, cfg *config) {
	cfg.clusterName = name
	if cfg.ServiceRegistration != nil {
		cfg.ServiceRegistration.Tags = append(cfg.ServiceRegistration.Tags, fmt.Sprintf("gnmic-cluster=%s", name))
	}
}
