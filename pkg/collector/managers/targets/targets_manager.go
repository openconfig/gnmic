package targets_manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"reflect"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/openconfig/gnmic/pkg/api/target"
	"github.com/openconfig/gnmic/pkg/api/types"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/loaders"
	"github.com/openconfig/gnmic/pkg/lockers"
	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/openconfig/gnmic/pkg/pipeline"
	"github.com/openconfig/gnmic/pkg/utils"
	"github.com/openconfig/grpctunnel/tunnel"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/zestor-dev/zestor/store"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
)

const (
	subscriptionReaderStopTimeout = 5 * time.Second
	// defaultTargetRetryTimer is how long a target that failed to start waits
	// before the next attempt when its config sets no retry-timer, the same
	// default the classic (non-collector) target loop uses.
	defaultTargetRetryTimer = 10 * time.Second
	// defaultTargetLockTimeout bounds the wait for a target's cluster lock
	// when its config sets no timeout. Lockers retry until the key is free,
	// and start runs on the event loop, so an unbounded wait on a lock held
	// by another member stops every later target event.
	defaultTargetLockTimeout = 10 * time.Second
	// defaultReconcileInterval is how often running targets are checked
	// against the config store and this member's assignments. The store's
	// watch channels drop events when full, so an event alone cannot be
	// relied on to stop a deleted target and release its lock.
	defaultReconcileInterval = 30 * time.Second
	// defaultCapabilitiesTimeout bounds the Capabilities request sent when a
	// target starts, if its config sets no timeout. start runs on the event
	// loop, so a device that never answers stops every later target event.
	defaultCapabilitiesTimeout = 10 * time.Second
)

type ManagedTarget struct {
	sync.RWMutex
	Name string
	T    *target.Target

	// reader
	readerCtx    context.Context
	readerCancel context.CancelFunc

	mu                   *sync.Mutex
	readersCfn           map[string]context.CancelFunc
	readersDone          map[string]chan struct{}
	readerWG             sync.WaitGroup
	lastError            string // last error message, protected by mu
	outputs              map[string]struct{}
	appliedSubscriptions []string
	// Immutable event-tags snapshot. Replaced (never mutated) under mt.Lock
	// when the target is created, reconnected, or tags are updated in place.
	eventTags map[string]string
	// retryCancel stops the pending retry of a target whose start failed;
	// nil when no retry is scheduled. Protected by mt.Lock.
	retryCancel context.CancelFunc
	// lockCancel aborts start's wait for the target's cluster lock; nil
	// when no wait is in flight. lockAborted makes every later wait fail at
	// once. Protected by mu, not mt.Lock, which start holds while it waits.
	lockCancel  context.CancelFunc
	lockAborted bool
	// lockHeld is set while this member holds the target's cluster lock.
	// Protected by mt.Lock.
	lockHeld bool
	// disabled is set while the target is disabled through the API. A config
	// change must not start it. Protected by mt.Lock.
	disabled bool
}

func (mt *ManagedTarget) setLastError(msg string) {
	mt.mu.Lock()
	mt.lastError = msg
	mt.mu.Unlock()
}

func (mt *ManagedTarget) getLastError() string {
	mt.mu.Lock()
	defer mt.mu.Unlock()
	return mt.lastError
}

func (mt *ManagedTarget) clearLastError() {
	mt.mu.Lock()
	mt.lastError = ""
	mt.mu.Unlock()
}

func (mt *ManagedTarget) setLockCancel(cancel context.CancelFunc) {
	mt.mu.Lock()
	mt.lockCancel = cancel
	if cancel != nil && mt.lockAborted {
		cancel()
	}
	mt.mu.Unlock()
}

// abortLockWait stops the in-flight and every later wait for the target's
// cluster lock, so remove does not wait out the lock timeout for mt.Lock.
func (mt *ManagedTarget) abortLockWait() {
	mt.mu.Lock()
	mt.lockAborted = true
	if mt.lockCancel != nil {
		mt.lockCancel()
	}
	mt.mu.Unlock()
}

func newManagedTarget(name string, cfg *types.TargetConfig) *ManagedTarget {
	nt := target.NewTarget(cfg)
	mt := &ManagedTarget{
		Name:                 name,
		T:                    nt,
		mu:                   new(sync.Mutex),
		readersCfn:           make(map[string]context.CancelFunc),
		readersDone:          make(map[string]chan struct{}),
		appliedSubscriptions: make([]string, 0, len(cfg.Subscriptions)),
	}
	mt.setOutputs(cfg.Outputs)
	mt.setEventTags(cfg.EventTags)
	return mt
}

// setOutputs replaces the set of outputs the target's updates are sent to.
// No outputs means all of them, so an empty list must leave an empty set: a
// set of the currently configured outputs would miss the ones added later.
// Callers must hold mt.Lock, except newManagedTarget which is not yet
// published.
func (mt *ManagedTarget) setOutputs(names []string) {
	mt.outputs = make(map[string]struct{}, len(names))
	for _, name := range names {
		mt.outputs[name] = struct{}{}
	}
}

// setEventTags clones tags once and installs the snapshot on both the live
// config and the reader-facing field. Callers must hold mt.Lock, except
// newManagedTarget which is not yet published.
func (mt *ManagedTarget) setEventTags(tags map[string]string) {
	cloned := maps.Clone(tags)
	if mt.T != nil && mt.T.Config != nil {
		mt.T.Config.EventTags = cloned
	}
	mt.eventTags = cloned
}

// TargetsManager owns target lifecycle (connect/stop) and per-target subscriptions hookups (started by SubscriptionsManager).
type TargetsManager struct {
	ctx    context.Context
	cancel context.CancelFunc
	store  *collstore.Store
	// pipe to outputsManager
	out chan *pipeline.Msg
	// target state
	mu      sync.RWMutex
	targets map[string]*ManagedTarget
	// stateMu serializes writes to the targets' state store entries, so
	// refreshTargetState's read and write of a state are one step.
	stateMu sync.Mutex
	// subscriptions
	subscriptions map[string]*types.SubscriptionConfig
	ts            *tunnelServer
	logger        *slog.Logger
	stats         *targetsStats
	// clustring
	clustering  *config.Clustering
	locker      lockers.Locker
	incluster   bool
	mas         *sync.RWMutex
	assignments map[string]struct{}
	reg         *prometheus.Registry

	reconcileInterval time.Duration
	// cache is the collector cache served by the northbound gNMI server.
	// Removing a target drops its leaves so a later target of the same name
	// does not answer Get with data from the previous one.
	cache targetCache
}

// targetCache is the subset of the collector cache that target removal needs.
type targetCache interface {
	DeleteTarget(name string)
}

func NewTargetsManager(ctx context.Context, store *collstore.Store, pipeline chan *pipeline.Msg, reg *prometheus.Registry) *TargetsManager {
	ctx, cancel := context.WithCancel(ctx)
	ts := newTunnelServer(store.Config, reg)
	tm := &TargetsManager{
		ctx:           ctx,
		cancel:        cancel,
		store:         store,
		out:           pipeline,
		targets:       map[string]*ManagedTarget{},
		subscriptions: map[string]*types.SubscriptionConfig{},
		ts:            ts,
		stats:         newTargetsStats(),
		mas:           new(sync.RWMutex),
		assignments:   make(map[string]struct{}),
		reg:           reg,

		reconcileInterval: defaultReconcileInterval,
	}
	tm.registerMetrics()
	return tm
}

// SetCache attaches the collector cache. remove drops the named target from
// it. A nil cache leaves removal as a no-op for the cache.
func (tm *TargetsManager) SetCache(cache targetCache) {
	tm.cache = cache
}

func (tm *TargetsManager) Start(locker lockers.Locker, wg *sync.WaitGroup) error {
	tm.logger = logging.NewLogger(tm.store.Config, "component", "targets-manager")
	tm.logger.Info("starting targets manager")
	tm.locker = locker
	clustering, ok, err := tm.isClustering()
	if err != nil {
		return err
	}
	tm.incluster = ok && clustering != nil
	if tm.incluster {
		tm.logger.Info("clustering is enabled", "clustering", clustering)
		tm.clustering = clustering
	}

	// start tunnel server
	go func() {
		err := tm.ts.startTunnelServer(tm.ctx)
		if err != nil {
			tm.logger.Error("failed to start tunnel server", "error", err)
		}
	}()
	watchCtx, watchCancel := context.WithCancel(tm.ctx)
	tm.logger.Info("starting targets watcher")
	targetsCh, err := tm.store.Config.Watch(watchCtx, "targets", store.WithInitialReplay[any](), collstore.WatchBufferOption())
	if err != nil {
		watchCancel()
		return err
	}
	tm.logger.Info("starting subscriptions watcher")
	subscriptionsCh, err := tm.store.Config.Watch(watchCtx, "subscriptions", store.WithInitialReplay[any](), collstore.WatchBufferOption())
	if err != nil {
		watchCancel()
		return err
	}
	cfg, ok, err := tm.store.Config.Get(tm.storeCtx(), "loader", "loader")
	if err != nil {
		watchCancel()
		return fmt.Errorf("failed to get loader config: %w", err)
	}
	var loaderCfn context.CancelFunc
	if ok && cfg != nil {
		loaderCfg, ok := cfg.(map[string]any)
		if ok && len(loaderCfg) > 0 {
			loader, err := tm.initLoader(loaderCfg)
			if err != nil {
				watchCancel()
				return err
			}
			err = loader.Init(tm.ctx, loaderCfg,
				tm.logger,
				loaders.WithRegistry(tm.reg),
				loaders.WithTargetsDefaults(func(tc *types.TargetConfig) error {
					return config.SetTargetConfigDefaultsExpandEnv(tm.storeCtx(), tm.store.Config, tc)
				}),
			)
			if err != nil {
				watchCancel()
				return err
			}
			tm.logger.Info("starting loader", "loader", loader)

			var ctx context.Context
			ctx, loaderCfn = context.WithCancel(tm.ctx)
			go tm.startLoader(ctx, loader)
		}
	}

	var assignmentsCh <-chan *store.Event[any]
	if clustering != nil {
		tm.logger.Info("clustering is enabled", "clustering", clustering)
		// watch assignments
		assignmentsCh, err = tm.store.Config.Watch(watchCtx, "assignments", store.WithInitialReplay[any](), collstore.WatchBufferOption()) // TODO: no initial replay ?
		if err != nil {
			if loaderCfn != nil {
				loaderCfn()
			}
			watchCancel()
			return fmt.Errorf("failed to watch assignments: %w", err)
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer watchCancel()
		defer func() {
			if loaderCfn != nil {
				loaderCfn()
			}
		}()
		reconcileTicker := time.NewTicker(tm.reconcileInterval)
		defer reconcileTicker.Stop()
		for {
			select {
			case <-tm.ctx.Done():
				return
			case ev, ok := <-targetsCh:
				if !ok || ev.EventType == store.EventTypeError {
					if watchCtx.Err() != nil {
						return
					}
					tm.logger.Warn("targets watch ended, restarting", "error", watchEventErr(ev, ok))
					// No replay: reconcile lists the store after the new
					// watch is registered, so no write is missed, and replay
					// would only re-apply every target a second time.
					var err error
					targetsCh, err = tm.store.Config.Watch(watchCtx, "targets", collstore.WatchBufferOption())
					if err != nil {
						tm.logger.Error("failed to restart targets watch", "error", err)
						return
					}
					tm.reconcile()
					continue
				}
				tm.logger.Debug("got target event", "eventType", ev.EventType, "name", ev.Name)
				if !tm.amIAssigned(ev.Name) {
					tm.logger.Debug("target is not assigned to this instance", "target", ev.Name)
					continue
				} else {
					tm.logger.Debug("target is assigned to this instance", "target", ev.Name)
				}
				switch ev.EventType {
				case store.EventTypeCreate, store.EventTypeUpdate:
					cfg, ok := ev.Object.(*types.TargetConfig)
					if !ok {
						tm.logger.Error("ignoring target event with unexpected config type", "name", ev.Name, "type", reflect.TypeOf(ev.Object))
						continue
					}
					tm.apply(ev.Name, cfg)
					tm.stats.targetUPMetric.WithLabelValues(ev.Name).Set(1)
				case store.EventTypeDelete:
					// remove() drops the target and deletes its metric series;
					// previously the series were merely set to 0 here and left in
					// the registry forever (phantom series + unbounded cardinality).
					tm.remove(ev.Name)
				}
			case ev, ok := <-subscriptionsCh:
				if !ok || ev.EventType == store.EventTypeError {
					if watchCtx.Err() != nil {
						return
					}
					tm.logger.Warn("subscriptions watch ended, restarting", "error", watchEventErr(ev, ok))
					// A replay would restart every subscription on every
					// target and could not report deletes missed while the
					// watch was down. Re-watch, then reconcile against the
					// store.
					var err error
					subscriptionsCh, err = tm.store.Config.Watch(watchCtx, "subscriptions", collstore.WatchBufferOption())
					if err != nil {
						tm.logger.Error("failed to restart subscriptions watch", "error", err)
						return
					}
					tm.reconcileSubscriptions()
					continue
				}
				tm.logger.Info("got subscription event", "event", ev, "objectType", reflect.TypeOf(ev.Object))
				cfg, ok := ev.Object.(*types.SubscriptionConfig)
				if !ok {
					continue
				}
				switch ev.EventType {
				case store.EventTypeCreate:
					tm.applySubscription(ev.Name, *cfg)
				case store.EventTypeUpdate:
					tm.applySubscription(ev.Name, *cfg)
				case store.EventTypeDelete:
					tm.removeSubscription(ev.Name)
				}
			case ev, ok := <-assignmentsCh:
				if !ok || ev.EventType == store.EventTypeError {
					if watchCtx.Err() != nil {
						return
					}
					tm.logger.Warn("assignments watch ended, restarting", "error", watchEventErr(ev, ok))
					var err error
					assignmentsCh, err = tm.store.Config.Watch(watchCtx, "assignments", store.WithInitialReplay[any](), collstore.WatchBufferOption())
					if err != nil {
						tm.logger.Error("failed to restart assignments watch", "error", err)
						return
					}
					tm.reconcile()
					continue
				}
				tm.logger.Info("got assignment event", "event", ev)
				switch ev.EventType {
				case store.EventTypeCreate:
					tm.setAssigned(ev.Name, true)
				case store.EventTypeUpdate:
					tm.setAssigned(ev.Name, true) // can this happen? yes if we add epoch/term to assignments
				case store.EventTypeDelete:
					tm.setAssigned(ev.Name, false)
				}
			case <-reconcileTicker.C:
				tm.reconcile()
			}
		}
	}()

	return nil
}

func (tm *TargetsManager) Stop() {
	if tm.cancel != nil {
		tm.cancel()
		tm.cancel = nil
	}
}

func (tm *TargetsManager) apply(name string, cfg *types.TargetConfig) {
	tm.logger.Info("applying target config", "name", name, "cfg", cfg)

	var mt *ManagedTarget
	created := false

	defer func() {
		tm.updateTargetMetrics(mt)
	}()
	tm.mu.Lock()
	mt = tm.targets[name]
	if mt == nil {
		mt = newManagedTarget(name, cfg.DeepCopy())
		tm.targets[name] = mt
		created = true
	}
	tm.mu.Unlock()

	if created {
		tm.logger.Info("starting created target", "name", name)
		mt.Lock()
		defer mt.Unlock()
		if err := tm.start(mt); err != nil {
			tm.logger.Error("failed to start target", "name", name, "error", err)
			mt.setLastError(err.Error())
			tm.setTargetState(name, collstore.StateFailed)
			tm.scheduleRetry(mt)
			return
		}
		mt.clearLastError()
		tm.setTargetState(name, collstore.StateRunning)
		return
	}

	mt.Lock()
	defer mt.Unlock()

	if mt.T.Config.Equal(cfg) {
		return
	}
	tm.logger.Info("target config changed", "name", name, "old", mt.T.Config, "new", cfg)
	if !shouldReconnect(mt.T.Config, cfg) {
		// subscriptions
		// compare applied subscriptions with new subscriptions.
		// !Do not mutate the current config subscriptions list!.
		if !reflect.DeepEqual(mt.appliedSubscriptions, cfg.Subscriptions) {
			tm.logger.Info("subscriptions changed", "name", name, "old", mt.T.Config.Subscriptions, "new", cfg.Subscriptions)
			if added, removed := tm.compareSubscriptions(mt.T.Config.Subscriptions, cfg.Subscriptions); len(added) > 0 || len(removed) > 0 {
				tm.logger.Info("subscriptions added", "name", name, "added", added)
				tm.logger.Info("subscriptions removed", "name", name, "removed", removed)
				for _, sub := range added {
					tm.logger.Info("starting target subscription", "name", sub, "target", name)
					cfg, exists, err := tm.store.Config.Get(tm.storeCtx(), "subscriptions", sub)
					if err != nil {
						tm.logger.Error("failed to get subscription", "name", sub, "target", name, "error", err)
						continue
					}
					if !exists {
						tm.logger.Error("subscription not found", "name", sub, "target", name)
						continue
					}
					stored, ok := cfg.(*types.SubscriptionConfig)
					if !ok {
						tm.logger.Error("malformed subscription config", "name", sub, "target", name)
						continue
					}
					mt.appliedSubscriptions = append(mt.appliedSubscriptions, sub)
					if !tm.acceptsSubscriptions(name) {
						tm.logger.Info("target not connected, subscription starts with the target", "name", sub, "target", name)
						continue
					}
					err = tm.startTargetSubscription(mt, sub, stored)
					if err != nil {
						tm.logger.Error("failed to start target subscription", "name", sub, "target", name, "error", err)
						continue
					}
				}
				for _, sub := range removed {
					tm.logger.Info("stopping target subscription", "name", sub, "target", name)
					tm.stopTargetSubscription(mt, sub)
					mt.T.DeleteSubscriptionConfig(sub)
					mt.appliedSubscriptions = slices.DeleteFunc(mt.appliedSubscriptions, func(s string) bool {
						return s == sub
					})
					tm.logger.Info("target subscription stopped", "name", sub, "target", name)
				}
			} else {
				tm.logger.Info("subscriptions unchanged", "name", name, "old", mt.T.Config.Subscriptions, "new", cfg.Subscriptions)
			}
			mt.T.Config.Subscriptions = cfg.Subscriptions
		} else {
			tm.logger.Info("subscriptions unchanged", "name", name, "old", mt.T.Config.Subscriptions, "new", cfg.Subscriptions)
		}
		// outputs
		if !reflect.DeepEqual(mt.T.Config.Outputs, cfg.Outputs) {
			tm.logger.Info("outputs changed", "name", name, "old", mt.T.Config.Outputs, "new", cfg.Outputs)
			mt.setOutputs(cfg.Outputs)
			mt.T.Config.Outputs = cfg.Outputs
		} else {
			tm.logger.Info("outputs unchanged", "name", name, "old", mt.T.Config.Outputs, "new", cfg.Outputs)
		}
		// event-tags are not part of the connection spec: replace the
		// snapshot in place so live readers pick up the new tags without a
		// reconnect or a per-response clone.
		if !maps.Equal(mt.eventTags, cfg.EventTags) {
			tm.logger.Info("event-tags changed", "name", name)
			mt.setEventTags(cfg.EventTags)
		}
		return
	}

	// simply reconnect
	// A pending retry must not see the states published below: it would take
	// the target for started and end, and the scheduleRetry call below would
	// still find it pending.
	mt.cancelRetry()
	err := tm.stop(mt)
	if err != nil {
		tm.logger.Error("failed to stop target", "name", name, "error", err)
		mt.setLastError(err.Error())
		tm.setTargetState(name, collstore.StateFailed)
	}
	// cfg is the stored value: keep a copy, since the in-place edits above
	// (mt.T.Config.Subscriptions = ...) would otherwise write into the store.
	mt.T.Config = cfg.DeepCopy()
	mt.setOutputs(cfg.Outputs)
	mt.setEventTags(cfg.EventTags)
	if mt.disabled {
		tm.logger.Info("target is disabled, new config applies when it is enabled", "name", name)
		return
	}
	err = tm.start(mt)
	if err != nil {
		tm.logger.Error("failed to start target", "name", name, "error", err)
		mt.setLastError(err.Error())
		tm.setTargetState(name, collstore.StateFailed)
		tm.scheduleRetry(mt)
	}
}

// scheduleRetry restarts a target whose start failed, every retry-timer
// until it starts. Without it a target whose first dial fails (a device still
// booting) stays Failed for good: apply returns early on an unchanged config,
// so nothing would start it again. The retry ends when the target starts, is
// removed, is disabled, is no longer assigned to this member, or is no longer
// Failed. Callers hold mt.Lock.
func (tm *TargetsManager) scheduleRetry(mt *ManagedTarget) {
	if mt.retryCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(tm.ctx)
	mt.retryCancel = cancel
	go func() {
		defer cancel()
		tm.retryLoop(ctx, mt)
	}()
}

// retryLoop probes the device without holding mt.Lock, so a slow or
// half-open device never blocks the config loop, the API or remove(), and
// the target stays Failed, with its last error, while the device is down.
// Only once a probe succeeds does it take mt.Lock and start the target.
func (tm *TargetsManager) retryLoop(ctx context.Context, mt *ManagedTarget) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(tm.retryDelay(mt)):
		}
		if !tm.retryWanted(ctx, mt) {
			tm.endRetry(ctx, mt)
			return
		}
		tm.stats.targetStartRetries.WithLabelValues(mt.Name).Inc()
		if err := tm.probe(ctx, mt); err != nil {
			if ctx.Err() != nil {
				return
			}
			tm.logger.Debug("target still unreachable", "name", mt.Name, "error", err)
			mt.setLastError(err.Error())
			tm.setTargetState(mt.Name, collstore.StateFailed)
			continue
		}

		mt.Lock()
		if ctx.Err() != nil {
			mt.Unlock()
			return
		}
		if tm.getTargetStateStr(mt.Name) != collstore.StateFailed {
			mt.retryCancel = nil
			mt.Unlock()
			return
		}
		tm.logger.Info("retrying failed target", "name", mt.Name)
		// close the half-open client a failed start leaves behind, and
		// release the lock it may have acquired: start acquires it again
		tm.closeClient(mt)
		tm.releaseLock(mt)
		if err := tm.start(mt); err != nil {
			tm.logger.Error("failed to start target", "name", mt.Name, "error", err)
			mt.setLastError(err.Error())
			tm.setTargetState(mt.Name, collstore.StateFailed)
			mt.Unlock()
			continue
		}
		tm.logger.Info("target started after retry", "name", mt.Name)
		mt.retryCancel = nil
		mt.Unlock()
		return
	}
}

// retryWanted reports whether mt still needs a retry. It takes no lock of mt's.
func (tm *TargetsManager) retryWanted(ctx context.Context, mt *ManagedTarget) bool {
	if ctx.Err() != nil {
		return false
	}
	tm.mu.RLock()
	current := tm.targets[mt.Name]
	tm.mu.RUnlock()
	if current != mt {
		return false // removed
	}
	if !tm.amIAssigned(mt.Name) {
		return false
	}
	return tm.getTargetStateStr(mt.Name) == collstore.StateFailed
}

// endRetry clears mt.retryCancel when it still belongs to this loop. A
// cancelled loop leaves it alone: cancelRetry already cleared it and a newer
// loop may own it since.
func (tm *TargetsManager) endRetry(ctx context.Context, mt *ManagedTarget) {
	mt.Lock()
	if ctx.Err() == nil {
		mt.retryCancel = nil
	}
	mt.Unlock()
}

// retryDelay is the target's retry-timer plus up to 20% jitter, so targets
// that went down together do not retry in lockstep.
func (tm *TargetsManager) retryDelay(mt *ManagedTarget) time.Duration {
	mt.RLock()
	delay := defaultTargetRetryTimer
	if mt.T != nil && mt.T.Config != nil && mt.T.Config.RetryTimer > 0 {
		delay = mt.T.Config.RetryTimer
	}
	mt.RUnlock()
	return delay + rand.N(delay/5+1)
}

// probe dials the target and asks for its capabilities with a throwaway
// client, bounded by the target's timeout and by ctx, so a cancelled retry
// stops at once. It holds no lock while it waits on the network.
func (tm *TargetsManager) probe(ctx context.Context, mt *ManagedTarget) error {
	mt.RLock()
	cfg := mt.T.Config
	mt.RUnlock()
	ctx, cancel := context.WithTimeout(ctx, capabilitiesTimeout(cfg))
	defer cancel()
	pt := target.NewTarget(cfg)
	defer pt.Close()
	opts, err := tm.targetGRPCOpts(ctx, cfg)
	if err != nil {
		return err
	}
	if err := pt.CreateGNMIClient(ctx, opts...); err != nil {
		return err
	}
	_, err = pt.Capabilities(ctx)
	return err
}

// cancelRetry stops a pending retry. Callers hold mt.Lock.
func (mt *ManagedTarget) cancelRetry() {
	if mt.retryCancel != nil {
		mt.retryCancel()
		mt.retryCancel = nil
	}
}

// assumes the managed target is locked
func (tm *TargetsManager) start(mt *ManagedTarget) error {
	tm.logger.Info("starting target", "name", mt.Name)
	if tm.getTargetStateStr(mt.Name) == collstore.StateRunning {
		return nil
	}
	mt.clearLastError()
	tm.setTargetState(mt.Name, collstore.StateStarting)
	ctx, cfn := context.WithCancel(tm.ctx)
	mt.T.Cfn = cfn

	tm.logger.Info("creating gNMI client", "name", mt.Name)
	opts, err := tm.targetGRPCOpts(ctx, mt.T.Config)
	if err == nil {
		err = mt.T.CreateGNMIClient(ctx, opts...)
	}
	if err != nil {
		tm.logger.Error("failed to create gNMI client", "name", mt.Name, "error", err)
		mt.setLastError(err.Error())
		tm.setTargetState(mt.Name, collstore.StateFailed)
		return err
	}
	if tm.locker != nil && tm.incluster {
		tm.logger.Info("acquiring lock for target", "name", mt.Name)
		lockCtx, lockCancel := context.WithTimeout(ctx, tm.lockTimeout(mt))
		mt.setLockCancel(lockCancel)
		ok, err := tm.locker.Lock(lockCtx, tm.targetLockKey(mt.Name), []byte(tm.clustering.InstanceName))
		mt.setLockCancel(nil)
		lockCancel()
		if err != nil {
			tm.logger.Error("failed to acquire lock for target", "name", mt.Name, "error", err)
			// stop first: it leaves the target Stopped, and only a Failed
			// target is retried.
			_ = tm.stop(mt)
			mt.setLastError(err.Error())
			tm.setTargetState(mt.Name, collstore.StateFailed)
			return err
		}
		if !ok {
			tm.logger.Error("failed to acquire lock for target", "name", mt.Name)
			_ = tm.stop(mt)
			mt.setLastError("lock not acquired")
			tm.setTargetState(mt.Name, collstore.StateFailed)
			return fmt.Errorf("lock not acquired for target %s", mt.Name)
		}
		mt.lockHeld = true
		// Called here rather than in the goroutine, which could otherwise run
		// after a stop and a new start, and keep the lock of that start.
		doneCh, errCh := tm.locker.KeepLock(ctx, tm.targetLockKey(mt.Name))
		go tm.watchLock(ctx, mt, doneCh, errCh)
	}
	tm.logger.Info("gNMI client created", "name", mt.Name)

	// Watch gRPC connectivity state changes and keep the state store current.
	go tm.watchConnState(ctx, mt, mt.T.Conn())

	tm.logger.Info("target started", "name", mt.Name)
	capsCtx, capsCancel := context.WithTimeout(ctx, capabilitiesTimeout(mt.T.Config))
	_, err = mt.T.Capabilities(capsCtx)
	capsCancel()
	if err != nil {
		tm.logger.Error("failed capabilities request", "name", mt.Name, "error", err)
		mt.setLastError(err.Error())
		tm.setTargetState(mt.Name, collstore.StateFailed)
		return err
	}
	tm.logger.Info("capabilities request successful", "name", mt.Name)
	tm.setTargetState(mt.Name, collstore.StateRunning)

	// start subscriptions
	subs := mt.T.Config.Subscriptions
	if len(subs) == 0 {
		// if target has no explicit subs, attach all known subs
		tm.mu.RLock()
		subs = make([]string, 0, len(tm.subscriptions))
		for name := range tm.subscriptions {
			subs = append(subs, name)
		}
		tm.mu.RUnlock()
		// reflect the effective subs into the target's config so future diffs see them
		mt.appliedSubscriptions = append(mt.appliedSubscriptions, subs...)
	}
	for _, sub := range subs {
		tm.logger.Info("starting target subscription", "name", sub, "target", mt.Name)
		tm.mu.RLock()
		cfg := tm.subscriptions[sub]
		tm.mu.RUnlock()
		if cfg == nil {
			obj, exists, err := tm.store.Config.Get(tm.storeCtx(), "subscriptions", sub)
			if err != nil {
				tm.logger.Error("failed to get subscription", "name", sub, "target", mt.Name, "error", err)
				continue
			}
			if !exists {
				tm.logger.Error("subscription not found", "name", sub, "target", mt.Name)
				continue
			}
			c := obj.(*types.SubscriptionConfig)
			cfg = c
		}
		err = tm.startTargetSubscription(mt, sub, cfg)
		if err != nil {
			tm.logger.Error("failed to start target subscription", "name", sub, "target", mt.Name, "error", err)
			continue
		}
	}
	// Refresh state now that subscriptions have been kicked off.
	// Individual subscription goroutines will update state again
	// once their SubscribeClients are established.
	tm.setTargetState(mt.Name, collstore.StateRunning)
	return nil
}

// lockTimeout is how long start waits for the target's cluster lock. Callers
// hold mt.Lock.
func (tm *TargetsManager) lockTimeout(mt *ManagedTarget) time.Duration {
	if mt.T != nil && mt.T.Config != nil && mt.T.Config.Timeout > 0 {
		return mt.T.Config.Timeout
	}
	return defaultTargetLockTimeout
}

// capabilitiesTimeout is how long to wait for a target's answer to a
// Capabilities request.
func capabilitiesTimeout(cfg *types.TargetConfig) time.Duration {
	if cfg != nil && cfg.Timeout > 0 {
		return cfg.Timeout
	}
	return defaultCapabilitiesTimeout
}

// watchLock waits until one start of a target, whose context is ctx, is
// stopped or loses its cluster lock. If the lock is lost, another member may
// collect the target: stop it, and retry until the lock is acquired again or
// the target is assigned to another member.
func (tm *TargetsManager) watchLock(ctx context.Context, mt *ManagedTarget, doneCh <-chan struct{}, errCh <-chan error) {
	err := errors.New("lock released unexpectedly")
	select {
	case <-ctx.Done():
	case err = <-errCh:
	case <-doneCh:
		// some lockers report an error and close doneCh at once
		select {
		case err = <-errCh:
		default:
		}
	}

	mt.Lock()
	defer mt.Unlock()
	if tm.ctx.Err() != nil {
		// the manager is shutting down
		_ = tm.stop(mt)
		return
	}
	// Every stop cancels ctx while it holds mt.Lock, and releases the lock
	// itself. The target may have been started again since: leave it alone.
	if ctx.Err() != nil {
		tm.logger.Info("lock for target released", "name", mt.Name)
		return
	}
	tm.logger.Error("failed to maintain lock for target", "name", mt.Name, "error", err)
	mt.cancelRetry()
	_ = tm.stop(mt)
	mt.setLastError(fmt.Sprintf("lost target lock: %v", err))
	tm.setTargetState(mt.Name, collstore.StateFailed)
	tm.scheduleRetry(mt)
}

// releaseLock releases the target's cluster lock if this member holds it.
// Callers hold mt.Lock.
func (tm *TargetsManager) releaseLock(mt *ManagedTarget) {
	if !mt.lockHeld {
		return
	}
	mt.lockHeld = false
	tm.logger.Info("releasing lock for target", "name", mt.Name)
	if err := tm.locker.Unlock(tm.ctx, tm.targetLockKey(mt.Name)); err != nil {
		tm.logger.Error("failed to release lock for target", "name", mt.Name, "error", err)
	}
}

// targetGRPCOpts returns the dial options specific to the collector: a tunnel
// target is dialed through the tunnel server, which must be running.
func (tm *TargetsManager) targetGRPCOpts(ctx context.Context, cfg *types.TargetConfig) ([]grpc.DialOption, error) {
	if cfg.TunnelTargetType == "" {
		return nil, nil
	}
	// The tunnel server starts in its own goroutine.
	waitCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	if !tm.ts.waitReady(waitCtx) {
		return nil, errors.New("tunnel server is not ready")
	}
	if tm.ts.tunServer == nil {
		return nil, errors.New("tunnel-target-type is set but no tunnel server is running")
	}
	return []grpc.DialOption{grpc.WithContextDialer(tm.tunDialerFn(ctx, tm.ts.tunServer, cfg))}, nil
}

func (tm *TargetsManager) tunDialerFn(ctx context.Context, tunServer *tunnel.Server, cfg *types.TargetConfig) func(context.Context, string) (net.Conn, error) {
	name, timeout := cfg.Name, cfg.Timeout
	tt := tunnel.Target{ID: name, Type: cfg.TunnelTargetType}
	return func(_ context.Context, _ string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		conn, err := tunnel.ServerConn(ctx, tunServer, &tt)
		if err != nil {
			tm.logger.Error("failed dialing tunnel connection for target", "name", name, "error", err)
			return nil, err
		}
		return conn, nil
	}
}

func (tm *TargetsManager) stop(mt *ManagedTarget) error {
	if tm.getTargetStateStr(mt.Name) == collstore.StateStopped {
		return nil
	}
	mt.clearLastError()
	tm.setTargetState(mt.Name, collstore.StateStopping)
	tm.closeClient(mt)
	tm.setTargetState(mt.Name, collstore.StateStopped)
	mt.lockHeld = false
	if tm.locker != nil && tm.incluster {
		tm.logger.Info("releasing lock for target", "name", mt.Name)
		err := tm.locker.Unlock(tm.ctx, tm.targetLockKey(mt.Name))
		if err != nil {
			tm.logger.Error("failed to release lock for target", "name", mt.Name, "error", err)
		}
	}
	return nil
}

// closeClient stops the target's reader loop, its subscriptions and locker
// goroutine, and closes its gRPC client. It publishes no state, so a retry can
// close a failed attempt's client while the target stays Failed. Callers hold
// mt.Lock.
func (tm *TargetsManager) closeClient(mt *ManagedTarget) {
	if mt.readerCancel != nil {
		mt.readerCancel()
		mt.readerWG.Wait()
		mt.readerCancel = nil
	}
	if mt.T.Cfn != nil {
		mt.T.Cfn()
	}
	tm.logger.Info("closing target", "name", mt.Name)
	if err := mt.T.Close(); err != nil {
		tm.logger.Error("failed to close target", "name", mt.Name, "error", err)
	} else {
		tm.logger.Info("closed target", "name", mt.Name)
	}
}

func (tm *TargetsManager) remove(name string) {
	tm.mu.Lock()
	mt := tm.targets[name]
	delete(tm.targets, name)
	tm.mu.Unlock()
	if mt != nil {
		// a retry may hold mt.Lock while it waits for the cluster lock
		mt.abortLockWait()
		mt.Lock()
		mt.cancelRetry()
		_ = tm.stop(mt)
		// mt.T and the reader fields stay set: goroutines of the stopped
		// target (watchConnState) may still read them, and nothing reaches mt
		// once it is out of tm.targets.
		mt.Unlock()
	}
	tm.store.State.Delete(tm.storeCtx(), collstore.KindTargets, name)
	// The target is gone from tm.targets, so the periodic metrics updater will
	// not recreate its series; drop them now instead of leaving phantom series.
	tm.deleteTargetMetrics(name)
	// Stop has finished, so no reader is still publishing this target. Drop
	// its cached leaves; a subscription delete must not do this, because
	// cache.expiration is measured against data that outlives the feed.
	if tm.cache != nil {
		tm.cache.DeleteTarget(name)
	}
}

// reconcile stops running targets that are no longer configured or assigned
// to this member, starts configured, assigned targets that are not running,
// and re-applies the stored config to running targets whose config differs
// from it. It catches up on target and assignment events the store's watch
// channels dropped. It runs on the event loop.
func (tm *TargetsManager) reconcile() {
	cfgs, err := tm.store.Config.List(tm.storeCtx(), "targets")
	if err != nil {
		tm.logger.Error("reconcile: failed to list targets", "error", err)
		return
	}
	if tm.incluster {
		assigned, err := tm.store.Config.Keys(tm.storeCtx(), "assignments")
		if err != nil {
			tm.logger.Error("reconcile: failed to list assignments", "error", err)
			return
		}
		tm.mas.Lock()
		tm.assignments = make(map[string]struct{}, len(assigned))
		for _, name := range assigned {
			tm.assignments[name] = struct{}{}
		}
		tm.mas.Unlock()
	}
	tm.mu.RLock()
	running := make([]string, 0, len(tm.targets))
	for name := range tm.targets {
		running = append(running, name)
	}
	tm.mu.RUnlock()
	for _, name := range running {
		if _, ok := cfgs[name]; ok && tm.amIAssigned(name) {
			continue
		}
		tm.logger.Info("reconcile: removing target no longer configured or assigned", "name", name)
		tm.remove(name)
	}
	for name, obj := range cfgs {
		cfg, ok := obj.(*types.TargetConfig)
		if !ok || !tm.amIAssigned(name) {
			continue
		}
		if mt := tm.Lookup(name); mt != nil {
			if runningConfigEqual(mt, cfg) {
				continue
			}
			tm.logger.Info("reconcile: applying stored config to running target", "name", name)
		} else {
			tm.logger.Info("reconcile: starting configured target", "name", name)
		}
		tm.apply(name, cfg)
		tm.stats.targetUPMetric.WithLabelValues(name).Set(1)
	}
}

// runningConfigEqual reports whether mt runs with cfg, by the same test
// apply uses to skip an unchanged config. A target whose lock is held, such
// as one starting from an API call, counts as equal so this check does not
// wait on it; the next reconcile checks it again.
func runningConfigEqual(mt *ManagedTarget, cfg *types.TargetConfig) bool {
	if !mt.TryRLock() {
		return true
	}
	defer mt.RUnlock()
	return mt.T != nil && mt.T.Config.Equal(cfg)
}

// reconcileSubscriptions brings the running subscriptions in line with the
// store after the subscriptions watch ended: it removes subscriptions deleted
// while the watch was down and applies created or changed ones. Unchanged
// subscriptions keep running. It runs on the event loop.
func (tm *TargetsManager) reconcileSubscriptions() {
	cfgs, err := tm.store.Config.List(tm.storeCtx(), "subscriptions")
	if err != nil {
		tm.logger.Error("reconcile: failed to list subscriptions", "error", err)
		return
	}
	tm.mu.RLock()
	known := make(map[string]types.SubscriptionConfig, len(tm.subscriptions))
	for name, cfg := range tm.subscriptions {
		known[name] = *cfg
	}
	tm.mu.RUnlock()
	for name := range known {
		if _, ok := cfgs[name]; !ok {
			tm.logger.Info("reconcile: removing deleted subscription", "name", name)
			tm.removeSubscription(name)
		}
	}
	for name, obj := range cfgs {
		cfg, ok := obj.(*types.SubscriptionConfig)
		if !ok {
			continue
		}
		want := *cfg
		want.Name = name
		if have, ok := known[name]; ok && reflect.DeepEqual(have, want) {
			continue
		}
		tm.logger.Info("reconcile: applying subscription", "name", name)
		tm.applySubscription(name, *cfg)
	}
}

// apply subscription to all targets that reference it or to those that do not reference any subscription
func (tm *TargetsManager) applySubscription(name string, cfg types.SubscriptionConfig) {
	tm.logger.Info("applying subscription", "name", name, "cfg", cfg)
	cfg.Name = name
	tm.mu.Lock()
	tm.subscriptions[name] = &cfg
	tm.logger.Info("subscriptions", "subscriptions", tm.subscriptions)
	targets := make([]*ManagedTarget, 0, len(tm.targets))
	for _, mt := range tm.targets {
		tm.logger.Info("target", "target", mt.Name, "subscriptions", mt.T.Config.Subscriptions)
		if len(mt.T.Config.Subscriptions) > 0 && !slices.Contains(mt.T.Config.Subscriptions, name) {
			tm.logger.Info("subscription not in target's explicit list", "subscription", name, "target", mt.Name)
			continue
		}
		targets = append(targets, mt)
	}
	tm.mu.Unlock()

	for _, mt := range targets {
		// Hold a read lock so remove() cannot nil mt.T until this restart
		// finishes. The old reader may call setTargetState (also RLock) while
		// we wait for it; a write lock here would deadlock.
		tm.mu.RLock()
		if tm.targets[mt.Name] != mt || mt.T == nil {
			tm.mu.RUnlock()
			continue
		}
		tm.stopTargetSubscription(mt, name)
		mt.T.SetSubscriptionConfig(&cfg)
		if !tm.acceptsSubscriptions(mt.Name) {
			tm.logger.Info("target not connected, subscription starts with the target", "name", name, "target", mt.Name)
			tm.mu.RUnlock()
			continue
		}
		tm.logger.Info("(re)starting target subscription", "name", name, "target", mt.Name)
		err := tm.startTargetSubscription(mt, name, &cfg)
		tm.mu.RUnlock()
		if err != nil {
			tm.logger.Error("failed to start target subscription", "subscription", name, "target", mt.Name, "error", err)
		}
	}
}

// acceptsSubscriptions reports whether a subscription may start on the target
// now: only a Running target has a connection to subscribe on. Any other
// target's next start() starts every subscription it lists, reading the
// config applySubscription stored, and a Starting target's start() is already
// in flight. A subscription started on a target that is not Running retries
// on its own, and its first response marks the target Running, which ends
// the target's retry before start() has run, so the target's other
// subscriptions would never start; on a Starting target whose start()
// succeeds, start() would also start it a second time.
func (tm *TargetsManager) acceptsSubscriptions(name string) bool {
	return tm.getTargetStateStr(name) == collstore.StateRunning
}

// stopTargetSubscription cancels the per-subscription reader and waits for it
// to exit so a replacement Subscribe RPC cannot start while the old
// SubscribeChan goroutine is still unwinding.
func (tm *TargetsManager) stopTargetSubscription(mt *ManagedTarget, name string) {
	mt.mu.Lock()
	cfn := mt.readersCfn[name]
	done := mt.readersDone[name]
	delete(mt.readersCfn, name)
	delete(mt.readersDone, name)
	mt.mu.Unlock()

	if cfn != nil {
		tm.logger.Info("canceling subscription context", "name", name, "target", mt.Name)
		cfn()
	}
	if mt.T != nil {
		mt.T.StopSubscription(name)
	}
	if done == nil {
		return
	}
	timer := time.NewTimer(subscriptionReaderStopTimeout)
	defer timer.Stop()
	select {
	case <-done:
		tm.logger.Info("stopped target subscription", "name", name, "target", mt.Name)
	case <-timer.C:
		tm.logger.Warn("timed out waiting for subscription reader to exit", "subscription", name, "target", mt.Name)
	}
}

// remove subscription from targets that already reference it and have it running
func (tm *TargetsManager) removeSubscription(name string) {
	tm.mu.Lock()
	delete(tm.subscriptions, name)
	targets := make([]*ManagedTarget, 0, len(tm.targets))
	for _, mt := range tm.targets {
		targets = append(targets, mt)
	}
	tm.mu.Unlock()
	for _, mt := range targets {
		tm.mu.RLock()
		tm.stopTargetSubscription(mt, name)
		if mt.T != nil {
			mt.T.DeleteSubscriptionConfig(name)
		}
		tm.mu.RUnlock()
	}
}

func (tm *TargetsManager) Lookup(name string) *ManagedTarget {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.targets[name]
}

// ForEach calls fn for each managed target. It does not hold tm.mu while fn
// runs: fn may lock the target, and a starting target holds that lock while it
// takes tm.mu to publish its state.
func (tm *TargetsManager) ForEach(fn func(*ManagedTarget)) {
	tm.mu.RLock()
	targets := make([]*ManagedTarget, 0, len(tm.targets))
	for _, mt := range tm.targets {
		targets = append(targets, mt)
	}
	tm.mu.RUnlock()
	for _, mt := range targets {
		fn(mt)
	}
}

func (tm *TargetsManager) SetIntendedState(name string, state string) bool {
	tm.mu.Lock()
	mt := tm.targets[name]
	tm.mu.Unlock()
	if mt == nil {
		return false
	}

	mt.Lock()
	defer mt.Unlock()

	currentState := tm.getTargetStateStr(name)
	switch state {
	case collstore.IntendedStateEnabled:
		mt.disabled = false
		if currentState == collstore.StateRunning || currentState == collstore.StateStarting {
			return false
		}
		if currentState == collstore.StateFailed {
			// close the client the failed start left, as a retry does
			mt.cancelRetry()
			tm.closeClient(mt)
			tm.releaseLock(mt)
		}
		if err := tm.start(mt); err != nil {
			mt.setLastError(err.Error())
			tm.scheduleRetry(mt)
		}
	case collstore.IntendedStateDisabled:
		mt.disabled = true
		mt.cancelRetry()
		if currentState == collstore.StateStopped || currentState == collstore.StateStopping {
			return false
		}
		_ = tm.stop(mt)
	}
	return true
}

func (tm *TargetsManager) GetIntendedState(name string) string {
	ts := tm.GetTargetState(name)
	if ts == nil {
		return ""
	}
	return ts.IntendedState
}

// cloneSubscription returns a copy of cfg, named name, that shares nothing
// building a subscribe request writes to: that fills in default values, also
// in the nested stream subscriptions.
func cloneSubscription(name string, cfg *types.SubscriptionConfig) *types.SubscriptionConfig {
	c := *cfg
	c.Name = name
	c.StreamSubscriptions = slices.Clone(cfg.StreamSubscriptions)
	for i, sub := range c.StreamSubscriptions {
		if sub != nil {
			subCopy := *sub
			c.StreamSubscriptions[i] = &subCopy
		}
	}
	return &c
}

// startTargetSubscription starts subscription name on the target. cfg is
// shared with the store, its readers and the other targets, so it is only
// read: the target gets its own copy.
func (tm *TargetsManager) startTargetSubscription(mt *ManagedTarget, name string, cfg *types.SubscriptionConfig) error {
	cfg = cloneSubscription(name, cfg)
	var defaultEncoding = "json"
	defaultEncodingVal, exists, err := tm.store.Config.Get(tm.storeCtx(), "globalConfig", "defaultEncoding")
	if err != nil {
		tm.logger.Error("failed to get default encoding", "error", err)
		return err
	}
	if exists {
		var ok bool
		defaultEncoding, ok = defaultEncodingVal.(string)
		if !ok {
			tm.logger.Error("default encoding is not a string", "defaultEncodingVal", defaultEncodingVal)
		}
	}
	subreq, err := utils.CreateSubscribeRequest(cfg, mt.T.Config, defaultEncoding)
	if err != nil {
		tm.stats.subscriptionFailedCount.WithLabelValues(mt.Name, cfg.Name, subscriptionRequestErrorTypeCONFIG).Inc()
		tm.logger.Error("failed to create subscribe request", "target", mt.Name, "subscription", cfg.Name, "error", err)
		return err
	}
	tm.logger.Info("starting target Subscribe RPC", "name", cfg.Name, "target", mt.Name)

	mt.T.SetSubscriptionConfig(cfg)
	mt.readerWG.Add(1)
	sctx, cfn := context.WithCancel(tm.ctx)
	done := make(chan struct{})
	mt.mu.Lock()
	mt.readersCfn[cfg.Name] = cfn
	mt.readersDone[cfg.Name] = done
	mt.mu.Unlock()

	subscriptionOutputs := make(map[string]struct{}, len(cfg.Outputs))
	for _, output := range cfg.Outputs {
		subscriptionOutputs[output] = struct{}{}
	}
	respCh, errCh := mt.T.SubscribeChan(sctx, subreq, cfg.Name)
	go func() {
		defer mt.readerWG.Done()
		defer close(done)
		// When the goroutine exits (subscription stopped/cancelled), refresh
		// the target state so the subscriptions map is up-to-date.
		defer tm.refreshTargetState(mt.Name)
		initialResponse := true
		// Stay in the loop until SubscribeChan closes both channels. Returning
		// on sctx.Done() alone would let a replacement Subscribe RPC start
		// while attemptSubscription's defer StopSubscription is still running.
		for respCh != nil || errCh != nil {
			select {
			case resp, ok := <-respCh:
				if !ok {
					respCh = nil
					continue
				}
				if sctx.Err() != nil {
					continue
				}
				// The first response confirms the subscription is connected.
				// Refresh target state so the subscriptions map shows "running".
				if initialResponse {
					initialResponse = false
					mt.clearLastError()
					tm.setTargetState(mt.Name, collstore.StateRunning)
				}
				tm.stats.subscribeResponseReceived.WithLabelValues(mt.Name, resp.SubscriptionName).Inc()
				tm.stats.subscribeResponseReceivedTotal.WithLabelValues(mt.Name, resp.SubscriptionName).Inc()
				outs := func() map[string]struct{} {
					if len(subscriptionOutputs) > 0 {
						cp := make(map[string]struct{}, len(subscriptionOutputs))
						maps.Copy(cp, subscriptionOutputs)
						return cp
					}
					mt.RLock()
					defer mt.RUnlock()
					cp := make(map[string]struct{}, len(mt.outputs))
					for k := range mt.outputs {
						cp[k] = struct{}{}
					}
					return cp
				}()
				mt.RLock()
				eventTags := mt.eventTags
				mt.RUnlock()
				select {
				case tm.out <- &pipeline.Msg{
					Msg:     resp.Response,
					Meta:    pipelineMeta(mt.Name, resp.SubscriptionName, eventTags),
					Outputs: outs,
				}:
				default:
					tm.stats.droppedSubscribeResponses.WithLabelValues(mt.Name, resp.SubscriptionName).Inc()
					// If downstream is slow, you can drop, count, or block; here we drop to keep reader healthy.
					tm.logger.Warn("pipeline backpressure: dropping response", "target", mt.Name)
				}
			case err, ok := <-errCh:
				if !ok {
					errCh = nil
					continue
				}
				if sctx.Err() != nil {
					continue
				}
				// Reset so the next successful response after retry
				// triggers a state update back to "running".
				initialResponse = true
				mt.setLastError(err.Err.Error())
				tm.refreshTargetState(mt.Name)
				tm.stats.subscriptionFailedCount.WithLabelValues(mt.Name, err.SubscriptionName, subscriptionRequestErrorTypeGRPC).Inc()
				tm.logger.Error("subscription error", "target", mt.Name, "subscription", err.SubscriptionName, "error", err.Err)
			}
		}
	}()
	return nil
}

// pipelineMeta builds collector pipeline metadata the same way the CLI
// subscribe path does: source and subscription-name first, then the target's
// event-tags (which may override those keys). formatters.addMetaTags copies
// every meta entry onto the event as a tag.
func pipelineMeta(targetName, subscriptionName string, eventTags map[string]string) outputs.Meta {
	meta := outputs.Meta{
		"source":            targetName,
		"subscription-name": subscriptionName,
	}
	for k, v := range eventTags {
		meta[k] = v
	}
	return meta
}

func shouldReconnect(old, new *types.TargetConfig) bool {
	if old == nil && new != nil {
		return true
	}
	if new == nil && old != nil {
		return true
	}

	ho, _ := hashConnSpec(old)
	hn, _ := hashConnSpec(new)
	return ho != hn
}

// TODO: optimize this
func (tm *TargetsManager) compareSubscriptions(old, new []string) (added, removed []string) {
	var subscriptionsList []string
	var err error
	if len(new) == 0 || len(old) == 0 {
		// get all subscriptions from the store
		subscriptionsList, err = tm.store.Config.Keys(tm.storeCtx(), "subscriptions")
		if err != nil {
			tm.logger.Error("failed to get subscriptions from store", "error", err)
			return nil, nil
		}
	}
	if len(new) == 0 {
		new = subscriptionsList
	}
	if len(old) == 0 {
		old = subscriptionsList
	}

	oldSubs := make(map[string]struct{}, len(old))
	newSubs := make(map[string]struct{}, len(new))
	for _, sub := range old {
		oldSubs[sub] = struct{}{}
	}
	for _, sub := range new {
		newSubs[sub] = struct{}{}
	}
	for _, sub := range old {
		if _, ok := newSubs[sub]; !ok {
			removed = append(removed, sub)
		}
	}
	for _, sub := range new {
		if _, ok := oldSubs[sub]; !ok {
			added = append(added, sub)
		}
	}
	return added, removed
}

// connSpec is the set of target parameters that affect the connection
type connSpec struct {
	Address    string
	Username   string
	Password   string
	AuthScheme string
	Token      string
	Proxy      string

	Timeout       time.Duration
	TCPKeepalive  time.Duration
	GRPCKeepalive *types.ClientKeepalive

	// TLS
	Insecure      bool
	TLSCA         string
	TLSCert       string
	TLSKey        string
	SkipVerify    bool
	TLSServerName string
	TLSMinVersion string
	TLSMaxVersion string
	TLSVersion    string
	CipherSuites  []string

	// Dial options that affect transport
	Encoding string
	Gzip     bool
}

func hashConnSpec(cfg *types.TargetConfig) (uint64, error) {
	spec := connSpecFrom(cfg)
	b, err := json.Marshal(spec)
	if err != nil {
		return 0, err
	}
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64(), nil
}

func connSpecFrom(tc *types.TargetConfig) connSpec {
	cs := make([]string, len(tc.CipherSuites))
	copy(cs, tc.CipherSuites)
	sort.Strings(cs)

	spec := connSpec{
		Address:       tc.Address,
		Username:      val(tc.Username),
		Password:      val(tc.Password),
		AuthScheme:    tc.AuthScheme,
		Token:         val(tc.Token),
		Proxy:         tc.Proxy,
		Timeout:       tc.Timeout,
		TCPKeepalive:  tc.TCPKeepalive,
		GRPCKeepalive: tc.GRPCKeepalive,
		Insecure:      val(tc.Insecure),
		TLSCA:         val(tc.TLSCA),
		TLSCert:       val(tc.TLSCert),
		TLSKey:        val(tc.TLSKey),
		SkipVerify:    val(tc.SkipVerify),
		TLSServerName: tc.TLSServerName,
		TLSMinVersion: tc.TLSMinVersion,
		TLSMaxVersion: tc.TLSMaxVersion,
		TLSVersion:    tc.TLSVersion,
		CipherSuites:  cs,
		Encoding:      val(tc.Encoding),
		Gzip:          val(tc.Gzip),
	}
	return spec
}

func val[T any](p *T) T {
	var z T
	if p == nil {
		return z
	}
	return *p
}

// watchConnState monitors conn, the gRPC connection of one start of a target,
// and updates the state store whenever its state changes. It runs until ctx
// is cancelled (i.e. the target is stopped) or conn shuts down. It watches
// conn rather than mt.T's current connection: closing conn wakes it after the
// target may already be starting again with a new connection.
func (tm *TargetsManager) watchConnState(ctx context.Context, mt *ManagedTarget, conn *grpc.ClientConn) {
	if conn == nil {
		return
	}
	for {
		currentState := conn.GetState()
		if currentState == connectivity.Shutdown {
			return
		}
		// Block until the gRPC connection transitions away from currentState
		// or the context is cancelled.
		if !conn.WaitForStateChange(ctx, currentState) || ctx.Err() != nil {
			// target is shutting down
			return
		}
		newState := conn.GetState()
		tm.logger.Debug("target connectivity state changed",
			"name", mt.Name,
			"from", currentState.String(),
			"to", newState.String(),
		)
		// Refresh the full target state in the store (picks up the new
		// ConnectionState via mt.T.ConnState()).
		tm.refreshTargetState(mt.Name)
	}
}

// State store helpers

// setTargetState writes the full TargetState (including connection state and
// per-subscription states) to the state store. The failed reason is read from
// the ManagedTarget's lastError field (protected by mt.mu), so callers that
// want to set or clear an error must call mt.setLastError before this method.
// When the ManagedTarget is not found (e.g. after removal), failedReason
// defaults to empty.
func (tm *TargetsManager) setTargetState(name, state string) {
	ts := tm.liveTargetState(name)
	tm.stateMu.Lock()
	defer tm.stateMu.Unlock()
	tm.publishTargetState(name, ts, state)
}

// refreshTargetState re-publishes name's current state with its live
// connection and subscription states. It reads the current state under
// stateMu, so it cannot write back a state that another writer replaced after
// the read: a Failed overwritten that way would end the target's retry.
func (tm *TargetsManager) refreshTargetState(name string) {
	ts := tm.liveTargetState(name)
	tm.stateMu.Lock()
	defer tm.stateMu.Unlock()
	state := tm.getTargetStateStr(name)
	if state == "" {
		return
	}
	tm.publishTargetState(name, ts, state)
}

// publishTargetState stores ts as name's state. Callers hold stateMu.
func (tm *TargetsManager) publishTargetState(name string, ts *collstore.TargetState, state string) {
	ts.IntendedState = collstore.IntendedStateEnabled
	if state == collstore.StateStopped {
		ts.IntendedState = collstore.IntendedStateDisabled
	}
	ts.State = state
	ts.LastUpdated = time.Now()
	tm.store.State.Set(tm.storeCtx(), collstore.KindTargets, name, ts)
}

// liveTargetState reads name's failed reason, connection state and
// per-subscription states. It takes no stateMu: it locks tm.mu and the
// target, and stateMu wraps only the state store's read and write.
func (tm *TargetsManager) liveTargetState(name string) *collstore.TargetState {
	ts := &collstore.TargetState{}
	tm.mu.RLock()
	mt := tm.targets[name]
	tm.mu.RUnlock()
	if mt != nil && mt.T != nil {
		ts.FailedReason = mt.getLastError()
		// gRPC connection state
		ts.ConnectionState = mt.T.ConnState()
		// Per-subscription states (snapshot taken under Target's internal lock
		// to avoid racing with attemptSubscription/StopSubscription).
		if subStates := mt.T.SubscribeClientStates(); len(subStates) > 0 {
			ts.Subscriptions = make(map[string]string, len(subStates))
			for subName, active := range subStates {
				if active {
					ts.Subscriptions[subName] = collstore.StateRunning
				} else {
					ts.Subscriptions[subName] = collstore.StateStopped
				}
			}
		}
	}
	return ts
}

func (tm *TargetsManager) getTargetStateStr(name string) string {
	ts := tm.GetTargetState(name)
	if ts == nil {
		return ""
	}
	return ts.State
}

// GetTargetState returns the runtime state of a target from the state store.
func (tm *TargetsManager) GetTargetState(name string) *collstore.TargetState {
	v, ok, err := tm.store.State.Get(tm.storeCtx(), collstore.KindTargets, name)
	if err != nil || !ok {
		return nil
	}
	ts, ok := v.(*collstore.TargetState)
	if !ok {
		return nil
	}
	return ts
}

// ListTargetStates returns all target states from the state store.
func (tm *TargetsManager) ListTargetStates() []*collstore.TargetState {
	states := make([]*collstore.TargetState, 0)
	tm.store.State.List(tm.storeCtx(), collstore.KindTargets, func(name string, v any) bool {
		if ts, ok := v.(*collstore.TargetState); ok {
			states = append(states, ts)
		}
		return false
	})
	return states
}

// storeCtx is not cancelled with the manager, so that the final states are
// still recorded during shutdown.
func (tm *TargetsManager) storeCtx() context.Context {
	if tm.ctx != nil {
		return context.WithoutCancel(tm.ctx)
	}
	return context.Background()
}

func watchEventErr(ev *store.Event[any], ok bool) error {
	if !ok {
		return store.ErrClosed
	}
	if ev != nil && ev.Err != nil {
		return ev.Err
	}
	return store.ErrWatchOverflow
}
