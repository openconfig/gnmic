package outputs_manager

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/gnmic/pkg/api/utils"
	"github.com/openconfig/gnmic/pkg/cache"
	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/formatters"
	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/outputs"
	"github.com/openconfig/gnmic/pkg/pipeline"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/zestor-dev/zestor/store"
	"google.golang.org/protobuf/proto"
)

type ManagedOutput struct {
	sync.RWMutex
	Name string
	Impl outputs.Output
	Cfg  map[string]any
}

// OutputsManager runs outputs.
type OutputsManager struct {
	ctx   context.Context
	store *collstore.Store

	OutputsFactory map[string]outputs.Initializer
	in             <-chan *pipeline.Msg // pipe from targets and/or inputs

	mu              sync.RWMutex
	outputs         map[string]*ManagedOutput
	processorsInUse map[string]map[string]struct{} // processor name -> output names

	cache  cache.Cache
	logger *slog.Logger
	reg    *prometheus.Registry
	stats  *outputStats

	extDecoderOnce sync.Once
	extDecoder     *formatters.ExtensionDecoder
}

type outputStats struct {
	msgCount    *prometheus.CounterVec
	msgCountErr *prometheus.CounterVec
}

func NewOutputsManager(ctx context.Context, store *collstore.Store, pipe <-chan *pipeline.Msg, reg *prometheus.Registry) *OutputsManager {
	return &OutputsManager{
		ctx:             ctx,
		store:           store,
		OutputsFactory:  outputs.Outputs,
		in:              pipe,
		outputs:         map[string]*ManagedOutput{},
		processorsInUse: make(map[string]map[string]struct{}),
		stats:           newOutputStats(),
		reg:             reg,
		logger:          logging.DiscardLogger(),
	}
}

func (mgr *OutputsManager) Start(cache cache.Cache, wg *sync.WaitGroup) error {
	mgr.logger = logging.NewLogger(mgr.store.Config, "component", "outputs-manager")
	mgr.logger.Info("starting outputs manager")
	mgr.cache = cache
	// register metrics
	mgr.registerMetrics()
	// watch outputs config changes
	watchCtx, watchCancel := context.WithCancel(mgr.ctx)
	outputCh, err := mgr.store.Config.Watch(watchCtx, "outputs",
		store.WithInitialReplay[any](), collstore.WatchBufferOption())
	if err != nil {
		watchCancel()
		return err
	}
	// watch processors config changes (update only)
	procsCh, err := mgr.store.Config.Watch(watchCtx, "processors",
		store.WithEventTypes[any](store.EventTypeUpdate), collstore.WatchBufferOption())
	if err != nil {
		watchCancel()
		return err
	}

	wg.Add(1)
	// forward incoming events to all running outputs
	// that are in the list of outputs to write to.
	go mgr.writeLoop(wg)

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer watchCancel()
		for {
			select {
			case <-mgr.ctx.Done():
				return
			case ev, ok := <-outputCh:
				if !ok || ev.EventType == store.EventTypeError {
					if watchCtx.Err() != nil {
						return
					}
					mgr.logger.Warn("outputs watch ended, restarting", "error", watchEventErr(ev, ok))
					var err error
					// No initial replay: reconcileOutputs reads the store after
					// the new watch is open, so nothing is missed, and replaying
					// the snapshot on top would apply every config twice (and
					// could overflow the new watch while reconcile runs).
					outputCh, err = mgr.store.Config.Watch(watchCtx, "outputs", collstore.WatchBufferOption())
					if err != nil {
						mgr.logger.Error("failed to restart outputs watch", "error", err)
						return
					}
					mgr.reconcileOutputs()
					continue
				}
				mgr.logger.Info("got output event", "name", ev.Name, "event-type", ev.EventType)
				cfg, ok := ev.Object.(map[string]any)
				if !ok {
					mgr.logger.Error("invalid output config", "name", ev.Name, "type", fmt.Sprintf("%T", ev.Object))
					continue
				}
				switch ev.EventType {
				case store.EventTypeCreate:
					mgr.createOutput(ev.Name, cfg)
				case store.EventTypeUpdate:
					mgr.updateOutput(ev.Name, cfg)
				case store.EventTypeDelete:
					mgr.DeleteOutput(ev.Name)
				}
			case ev, ok := <-procsCh:
				if !ok || ev.EventType == store.EventTypeError {
					if watchCtx.Err() != nil {
						return
					}
					mgr.logger.Warn("processors watch ended, restarting", "error", watchEventErr(ev, ok))
					var err error
					procsCh, err = mgr.store.Config.Watch(watchCtx, "processors", store.WithEventTypes[any](store.EventTypeUpdate), collstore.WatchBufferOption())
					if err != nil {
						mgr.logger.Error("failed to restart processors watch", "error", err)
						return
					}
					mgr.reconcileProcessors()
					continue
				}
				mgr.logger.Info("got processor event", "name", ev.Name, "event-type", ev.EventType)
				cfg, ok := ev.Object.(map[string]any)
				if !ok {
					mgr.logger.Error("invalid processor config", "name", ev.Name, "type", fmt.Sprintf("%T", ev.Object))
					continue
				}
				switch ev.EventType {
				case store.EventTypeUpdate:
					mgr.updateProcessor(ev.Name, cfg)
				}
			}
		}
	}()

	return nil
}

func (mgr *OutputsManager) writeLoop(wg *sync.WaitGroup) {
	defer wg.Done()
	for {
		select {
		case <-mgr.ctx.Done():
			return
		case e, ok := <-mgr.in:
			if !ok {
				mgr.logger.Debug("pipeline channel closed")
				return
			}
			mgr.logger.Debug("got pipeline message", "message", e) // Debug
			mgr.write(e)
			if mgr.cache != nil {
				go mgr.WriteToCache(mgr.ctx, e)
			}
		}
	}
}

func (mgr *OutputsManager) write(e *pipeline.Msg) {
	outs := mgr.getOutputsForTarget(e.Outputs)
	outsNames := make([]string, 0, len(outs))
	if mgr.logger.Enabled(mgr.ctx, slog.LevelDebug) {
		for _, o := range outs {
			outsNames = append(outsNames, o.Name)
		}
		mgr.logger.Debug("writing msg to outputs", "outputs", outsNames)
	}
	for _, mo := range outs {
		mgr.stats.msgCount.WithLabelValues(mo.Name).Inc()
		if len(e.Events) > 0 { // from inputs
			for _, ev := range e.Events {
				mo.Impl.WriteEvent(mgr.ctx, ev)
			}
		} else {
			// from targets or inputs
			mo.Impl.Write(mgr.ctx, e.Msg, e.Meta)
		}
	}
}

// reconcileProcessors re-applies the stored config of every processor in use
// after the processors watch lost events. Which updates were lost is unknown,
// so unchanged processors are rebuilt too.
func (mgr *OutputsManager) reconcileProcessors() {
	cfgs, err := mgr.store.Config.List(mgr.storeCtx(), "processors")
	if err != nil {
		mgr.logger.Error("reconcile: failed to list processors", "error", err)
		return
	}
	for name, obj := range cfgs {
		if cfg, ok := obj.(map[string]any); ok && mgr.ProcessorInUse(name) {
			mgr.updateProcessor(name, cfg)
		}
	}
}

func (mgr *OutputsManager) updateProcessor(name string, cfg map[string]any) {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for _, mo := range mgr.outputs {
		err := mo.updateProcessor(name, cfg)
		if err != nil {
			mgr.logger.Error("failed to update event processor for output", "processorName", name, "outputName", mo.Name, "error", err)
		}
	}
}

func (mo *ManagedOutput) updateProcessor(name string, cfg map[string]any) error {
	mo.Lock()
	defer mo.Unlock()
	return mo.Impl.UpdateProcessor(name, cfg)
}

func (mgr *OutputsManager) getOutputsForTarget(outputs map[string]struct{}) []*ManagedOutput {
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	// all outputs
	if len(outputs) == 0 {
		outs := make([]*ManagedOutput, 0, len(mgr.outputs))
		for _, mo := range mgr.outputs {
			if mgr.getOutputStateStr(mo.Name) == collstore.StateRunning {
				outs = append(outs, mo)
			}
		}
		return outs
	}
	// specific outputs per target
	outs := make([]*ManagedOutput, 0, len(outputs))
	for name, mo := range mgr.outputs {
		if _, ok := outputs[name]; !ok || mgr.getOutputStateStr(name) != collstore.StateRunning {
			continue
		}
		outs = append(outs, mo)
	}
	return outs
}

// extensionDecoder returns the decoder shared by all outputs. If it cannot be
// created, outputs still run and write registered extensions encoded.
func (mgr *OutputsManager) extensionDecoder() *formatters.ExtensionDecoder {
	mgr.extDecoderOnce.Do(func() {
		v, ok, err := mgr.store.Config.Get(mgr.storeCtx(), "global-flags", "global-flags")
		if err != nil {
			mgr.logger.Error("failed to get global flags", "error", err)
			return
		}
		if !ok {
			return
		}
		var flags config.GlobalFlags
		switch v := v.(type) {
		case config.GlobalFlags:
			flags = v
		case *config.GlobalFlags:
			if v == nil {
				return
			}
			flags = *v
		}
		mgr.extDecoder, err = formatters.NewExtensionDecoder(flags.ProtoDir, flags.ProtoFile, flags.RegisteredExtensions)
		if err != nil {
			mgr.logger.Error("failed to load registered extensions", "error", err)
		}
	})
	return mgr.extDecoder
}

func (mgr *OutputsManager) createOutput(name string, cfg map[string]any) {
	mgr.mu.RLock()
	_, exists := mgr.outputs[name]
	mgr.mu.RUnlock()
	if exists {
		mgr.updateOutput(name, cfg)
		return
	}
	typ, _ := cfg["type"].(string)
	f := mgr.OutputsFactory[typ]
	if f == nil {
		mgr.logger.Error("unknown output type", "name", name, "type", typ)
		mgr.setOutputState(name, collstore.StateFailed, fmt.Sprintf("unknown output type: %s", typ))
		return
	}
	impl := f()

	opts := []outputs.Option{
		outputs.WithName(name),
		outputs.WithConfigStore(mgr.store.Config),
		outputs.WithLogger(mgr.logger),
		outputs.WithRegistry(mgr.reg),
		outputs.WithExtensionDecoder(mgr.extensionDecoder()),
	}

	clustering, ok, err := mgr.store.Config.Get(mgr.storeCtx(), "clustering", "clustering")
	if err != nil {
		mgr.logger.Error("failed to get clustering for output", "name", name, "error", err)
		return
	}
	if ok {
		if clus, ok := clustering.(*config.Clustering); ok && clus != nil && clus.ClusterName != "" {
			opts = append(opts, outputs.WithClusterName(clus.ClusterName))
		}
	}

	err = impl.Init(mgr.ctx, name, cfg, opts...)
	if err != nil {
		mgr.logger.Error("failed to init output", "name", name, "error", err)
		mgr.setOutputState(name, collstore.StateFailed, err.Error())
		return
	}
	procs := extractProcessors(cfg)
	mo := &ManagedOutput{Name: name, Impl: impl, Cfg: cfg}
	mgr.mu.Lock()
	mgr.trackProcessorsInUse(name, procs)
	mgr.outputs[name] = mo
	mgr.mu.Unlock()
	mgr.setOutputState(name, collstore.StateRunning, "")
}

func (mgr *OutputsManager) updateOutput(name string, cfg map[string]any) {
	mgr.mu.Lock()
	mo, ok := mgr.outputs[name]
	if !ok {
		mgr.mu.Unlock()
		mgr.createOutput(name, cfg)
		return
	}
	mgr.mu.Unlock()

	mo.Lock()
	sameCfg := reflect.DeepEqual(mo.Cfg, cfg)
	oldType, _ := mo.Cfg["type"].(string)
	mo.Unlock()
	if sameCfg {
		// reconcile reports every configured output; skip the ones that are
		// already running with this exact config. A rejected update may have
		// come before it.
		mgr.setUpdateError(name, "")
		return
	}
	if newType, _ := cfg["type"].(string); newType != oldType {
		// An implementation cannot take another type's config: replace it.
		mgr.logger.Info("output type changed, recreating", "name", name, "oldType", oldType, "newType", newType)
		if err := mgr.StopOutput(name); err != nil {
			mgr.setOutputState(name, collstore.StateFailed, err.Error())
			return
		}
		mgr.createOutput(name, cfg)
		return
	}

	mgr.logger.Info("updating output", "name", name)
	mo.Lock()
	defer mo.Unlock()
	err := mo.Impl.Update(mgr.ctx, cfg)
	if err != nil {
		// The output keeps running with its previous config. Report the error
		// without leaving the running state, which is what gets it data.
		mgr.logger.Error("failed to update output", "name", name, "error", err)
		mgr.setUpdateError(name, fmt.Sprintf("update failed, running previous config: %v", err))
		return
	}
	oldProcs := extractProcessors(mo.Cfg)
	newProcs := extractProcessors(cfg)
	mgr.logger.Info("tracking output processors in use", "name", name, "oldProcs", oldProcs, "newProcs", newProcs)
	// Cfg is written under both mo's lock and mgr.mu, so it can be read
	// under either one: StopOutput reads it holding only
	// mgr.mu, and must not take mo's lock (this function holds mo then mgr.mu).
	mgr.mu.Lock()
	mgr.untrackProcessorsInUse(name, oldProcs)
	mgr.trackProcessorsInUse(name, newProcs)
	mo.Cfg = cfg
	mgr.mu.Unlock()
	mgr.setUpdateError(name, "")
	mgr.logger.Info("updated output", "name", name)
}

// reconcileOutputs brings the running outputs in line with the store after the
// watch lost events: it stops outputs that were deleted, drops state left by
// deleted outputs that never started, and creates or updates the rest.
func (mgr *OutputsManager) reconcileOutputs() {
	cfgs, err := mgr.store.Config.List(mgr.storeCtx(), "outputs")
	if err != nil {
		mgr.logger.Error("reconcile: failed to list outputs", "error", err)
		return
	}
	mgr.mu.RLock()
	running := make([]string, 0, len(mgr.outputs))
	for name := range mgr.outputs {
		running = append(running, name)
	}
	mgr.mu.RUnlock()
	for _, name := range running {
		if _, ok := cfgs[name]; ok {
			continue
		}
		mgr.logger.Info("reconcile: stopping output no longer configured", "name", name)
		if err := mgr.StopOutput(name); err != nil {
			// Still running: keep it visible rather than deleting its state.
			mgr.logger.Error("reconcile: failed to stop output", "name", name, "error", err)
			mgr.setOutputState(name, collstore.StateFailed, err.Error())
			continue
		}
		mgr.store.State.Delete(mgr.storeCtx(), collstore.KindOutputs, name)
	}
	// Outputs that failed to start are not in mgr.outputs, so the loop above
	// cannot see their deletion. Drop any state not backed by config or by a
	// running output.
	stateNames, err := mgr.store.State.Keys(mgr.storeCtx(), collstore.KindOutputs)
	if err != nil {
		mgr.logger.Error("reconcile: failed to list output states", "error", err)
	}
	for _, name := range stateNames {
		if _, ok := cfgs[name]; ok {
			continue
		}
		mgr.mu.RLock()
		_, running := mgr.outputs[name]
		mgr.mu.RUnlock()
		if !running {
			mgr.store.State.Delete(mgr.storeCtx(), collstore.KindOutputs, name)
		}
	}
	for name, obj := range cfgs {
		cfg, ok := obj.(map[string]any)
		if !ok {
			mgr.logger.Error("reconcile: invalid output config", "name", name)
			continue
		}
		mgr.createOutput(name, cfg)
	}
}

func (mgr *OutputsManager) StopOutput(name string) error {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	mgr.logger.Info("finding output", "name", name)
	if mo, ok := mgr.outputs[name]; ok {
		mgr.logger.Info("stopping output", "name", name)
		mgr.setOutputState(name, collstore.StateStopping, "")
		err := mo.Impl.Close()
		if err != nil {
			mgr.logger.Error("failed to close output", "name", name, "error", err)
			return fmt.Errorf("failed to close output: %w", err)
		}
		procs := extractProcessors(mo.Cfg)
		mgr.untrackProcessorsInUse(name, procs)
		mgr.setOutputState(name, collstore.StateStopped, "")
		delete(mgr.outputs, name)
	}
	return nil
}

// DeleteOutput stops the output and drops its state. It runs on the event loop once
// the config is gone from the store. It must not delete the config itself: by
// now the name may be configured again, and that config would be lost.
func (mgr *OutputsManager) DeleteOutput(name string) error {
	if err := mgr.StopOutput(name); err != nil {
		// Still running: keep it visible rather than dropping its state.
		mgr.setOutputState(name, collstore.StateFailed, err.Error())
		return err
	}
	mgr.store.State.Delete(mgr.storeCtx(), collstore.KindOutputs, name)
	return nil
}

func (mgr *OutputsManager) Stop() {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for _, mo := range mgr.outputs {
		mgr.setOutputState(mo.Name, collstore.StateStopped, "")
		err := mo.Impl.Close()
		if err != nil {
			mgr.logger.Error("failed to stop output", "name", mo.Name, "error", err)
		}
	}
}

func newOutputStats() *outputStats {
	return &outputStats{
		msgCount: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "outputs",
			Name:      "msg_sent_to_output_count",
			Help:      "Number of messages sent to the output",
		}, []string{"name"}),
		msgCountErr: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "gnmic",
			Subsystem: "outputs",
			Name:      "msg_failed_to_sent_to_output_count_error",
			Help:      "Number of messages sent to the output with error",
		}, []string{"name"}),
	}
}

func (mgr *OutputsManager) registerMetrics() {
	if mgr.reg == nil {
		return
	}
	mgr.reg.MustRegister(mgr.stats.msgCount)
	mgr.reg.MustRegister(mgr.stats.msgCountErr)
}

// WriteToCache writes a pipeline message to the collector cache. The cache
// indexes updates by subscription name and prefix target; responses without a
// target are dropped by the cache, so the target defaults to the source
// (target name) carried in the message metadata. The message is cloned before
// mutation because outputs may still be serializing it concurrently.
func (mgr *OutputsManager) WriteToCache(ctx context.Context, msg *pipeline.Msg) {
	if mgr.cache == nil || msg.Msg == nil {
		return
	}
	rsp, ok := msg.Msg.(*gnmi.SubscribeResponse)
	if !ok {
		return
	}
	if _, ok := rsp.GetResponse().(*gnmi.SubscribeResponse_Update); !ok {
		return
	}
	subName := msg.Meta["subscription-name"]
	if subName == "" {
		subName = "default"
	}
	r := proto.Clone(rsp).(*gnmi.SubscribeResponse)
	upd := r.GetResponse().(*gnmi.SubscribeResponse_Update)
	if upd.Update.GetPrefix() == nil {
		upd.Update.Prefix = new(gnmi.Path)
	}
	if upd.Update.GetPrefix().GetTarget() == "" {
		upd.Update.Prefix.Target = utils.GetHost(msg.Meta["source"])
	}
	if upd.Update.GetPrefix().GetTarget() == "" {
		mgr.logger.Warn("cache write: response missing target", "subscription", subName)
		return
	}
	mgr.cache.Write(ctx, subName, r)
}

func extractProcessors(cfg map[string]any) []string {
	v, ok := cfg["event-processors"]
	if !ok {
		return nil
	}
	switch v := v.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, it := range v {
			if s, ok := it.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return v
	}

	return nil
}

func (mgr *OutputsManager) trackProcessorsInUse(out string, procs []string) {
	for _, p := range procs {
		if mgr.processorsInUse[p] == nil {
			mgr.processorsInUse[p] = make(map[string]struct{})
		}
		mgr.processorsInUse[p][out] = struct{}{}
	}
}

func (mgr *OutputsManager) untrackProcessorsInUse(out string, procs []string) {
	for _, p := range procs {
		if users, ok := mgr.processorsInUse[p]; ok {
			delete(users, out)
			if len(users) == 0 {
				delete(mgr.processorsInUse, p)
			}
		}
	}
}

func (mgr *OutputsManager) ProcessorInUse(name string) bool {
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	users, ok := mgr.processorsInUse[name]
	if !ok {
		return false
	}
	return len(users) > 0
}

// State store helpers

func (mgr *OutputsManager) setOutputState(name, state, failedReason string) {
	os := &collstore.OutputState{
		ComponentState: collstore.ComponentState{
			// Name:          name,
			IntendedState: collstore.IntendedStateEnabled,
			State:         state,
			FailedReason:  failedReason,
			LastUpdated:   time.Now(),
		},
	}
	mgr.store.State.Set(mgr.storeCtx(), collstore.KindOutputs, name, os)
}

func (mgr *OutputsManager) getOutputStateStr(name string) string {
	os := mgr.GetOutputState(name)
	if os == nil {
		return ""
	}
	return os.State
}

// setUpdateError records why the last update of a running output was rejected,
// or clears it when reason is empty. Other states, such as one left by a
// failed close, are kept.
func (mgr *OutputsManager) setUpdateError(name, reason string) {
	st := mgr.GetOutputState(name)
	if st == nil || st.State != collstore.StateRunning || st.FailedReason == reason {
		return
	}
	mgr.setOutputState(name, collstore.StateRunning, reason)
}

// GetOutputState returns the runtime state of an output from the state store.
func (mgr *OutputsManager) GetOutputState(name string) *collstore.OutputState {
	v, ok, err := mgr.store.State.Get(mgr.storeCtx(), collstore.KindOutputs, name)
	if err != nil || !ok {
		return nil
	}
	os, ok := v.(*collstore.OutputState)
	if !ok {
		return nil
	}
	return os
}

// ListOutputStates returns all output states from the state store.
func (mgr *OutputsManager) ListOutputStates() []*collstore.OutputState {
	states := make([]*collstore.OutputState, 0)
	mgr.store.State.List(mgr.storeCtx(), collstore.KindOutputs, func(name string, v any) bool {
		if os, ok := v.(*collstore.OutputState); ok {
			states = append(states, os)
		}
		return false
	})
	return states
}

// storeCtx is not cancelled with the manager, so that the final states are
// still recorded during shutdown.
func (mgr *OutputsManager) storeCtx() context.Context {
	if mgr.ctx != nil {
		return context.WithoutCancel(mgr.ctx)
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
