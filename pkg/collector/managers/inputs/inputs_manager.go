package inputs_manager

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	collstore "github.com/openconfig/gnmic/pkg/collector/store"
	"github.com/openconfig/gnmic/pkg/inputs"
	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/pipeline"
	"github.com/zestor-dev/zestor/store"
)

type ManagedInput struct {
	sync.RWMutex
	Name string
	Impl inputs.Input
	Cfg  map[string]any
}

type InputsManager struct {
	ctx            context.Context
	store          *collstore.Store
	inputFactories map[string]inputs.Initializer
	pipeline       chan *pipeline.Msg
	logger         *slog.Logger

	mu              sync.RWMutex
	inputs          map[string]*ManagedInput
	processorsInUse map[string]map[string]struct{} // processor name -> input names
}

func NewInputsManager(ctx context.Context, store *collstore.Store, pipeline chan *pipeline.Msg) *InputsManager {
	return &InputsManager{
		ctx:             ctx,
		store:           store,
		pipeline:        pipeline,
		inputFactories:  inputs.Inputs,
		inputs:          map[string]*ManagedInput{},
		processorsInUse: make(map[string]map[string]struct{}),
		logger:          logging.DiscardLogger(),
	}
}

func (mgr *InputsManager) Start(wg *sync.WaitGroup) error {
	mgr.logger = logging.NewLogger(mgr.store.Config, "component", "inputs-manager")
	mgr.logger.Info("starting inputs manager")
	watchCtx, watchCancel := context.WithCancel(mgr.ctx)
	inputsCh, err := mgr.store.Config.Watch(watchCtx, "inputs",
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
	go func() {
		defer wg.Done()
		defer watchCancel()
		for {
			select {
			case <-mgr.ctx.Done():
				return
			case ev, ok := <-inputsCh:
				if !ok || ev.EventType == store.EventTypeError {
					if watchCtx.Err() != nil {
						return
					}
					mgr.logger.Warn("inputs watch ended, restarting", "error", watchEventErr(ev, ok))
					var err error
					// No initial replay: reconcileInputs reads the store after
					// the new watch is open, so nothing is missed, and replaying
					// the snapshot on top would apply every config twice.
					inputsCh, err = mgr.store.Config.Watch(watchCtx, "inputs", collstore.WatchBufferOption())
					if err != nil {
						mgr.logger.Error("failed to restart inputs watch", "error", err)
						return
					}
					mgr.reconcileInputs()
					continue
				}
				mgr.logger.Info("got input event", "name", ev.Name, "event-type", ev.EventType)
				cfg, ok := ev.Object.(map[string]any)
				if !ok {
					mgr.logger.Error("invalid input config", "name", ev.Name, "type", fmt.Sprintf("%T", ev.Object))
					continue
				}

				switch ev.EventType {
				case store.EventTypeCreate:
					mgr.createInput(ev.Name, cfg)
				case store.EventTypeUpdate:
					mgr.updateInput(ev.Name, cfg)
				case store.EventTypeDelete:
					mgr.DeleteInput(ev.Name)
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

func (mgr *InputsManager) Stop() {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for _, mi := range mgr.inputs {
		mgr.setInputState(mi.Name, collstore.StateStopped, "")
		err := mi.Impl.Close()
		if err != nil {
			mgr.logger.Error("failed to stop input", "name", mi.Name, "error", err)
		}
	}
}

func (mgr *InputsManager) createInput(name string, cfg map[string]any) {
	mgr.mu.RLock()
	_, exists := mgr.inputs[name]
	mgr.mu.RUnlock()
	if exists {
		mgr.updateInput(name, cfg)
		return
	}
	typ, _ := cfg["type"].(string)
	f := mgr.inputFactories[typ]
	if f == nil {
		mgr.setInputState(name, collstore.StateFailed, fmt.Sprintf("unknown input type: %s", typ))
		return
	}
	impl := f()
	if err := impl.Start(mgr.ctx, name, cfg,
		inputs.WithLogger(mgr.logger),
		inputs.WithConfigStore(mgr.store.Config),
		inputs.WithPipeline(mgr.pipeline),
	); err != nil {
		mgr.setInputState(name, collstore.StateFailed, err.Error())
		return
	}
	procs := extractProcessors(cfg)
	mi := &ManagedInput{Name: name, Impl: impl, Cfg: cfg}
	mgr.mu.Lock()
	mgr.trackProcessorsInUse(name, procs)
	mgr.inputs[name] = mi
	mgr.mu.Unlock()
	mgr.setInputState(name, collstore.StateRunning, "")
}

func (mgr *InputsManager) updateInput(name string, cfg map[string]any) {
	mgr.mu.Lock()
	mi, ok := mgr.inputs[name]
	if !ok {
		mgr.mu.Unlock()
		mgr.createInput(name, cfg)
		return
	}
	mgr.mu.Unlock()

	mi.Lock()
	sameCfg := reflect.DeepEqual(mi.Cfg, cfg)
	oldType, _ := mi.Cfg["type"].(string)
	mi.Unlock()
	if sameCfg {
		// reconcile reports every configured input; skip the ones that are
		// already running with this exact config. A rejected update may have
		// come before it.
		mgr.setUpdateError(name, "")
		return
	}
	if newType, _ := cfg["type"].(string); newType != oldType {
		// An implementation cannot take another type's config: replace it.
		mgr.logger.Info("input type changed, recreating", "name", name, "oldType", oldType, "newType", newType)
		if err := mgr.stopInput(name); err != nil {
			mgr.setInputState(name, collstore.StateFailed, err.Error())
			return
		}
		mgr.createInput(name, cfg)
		return
	}

	mgr.logger.Info("updating input", "name", name)
	mi.Lock()
	defer mi.Unlock()
	err := mi.Impl.Update(cfg)
	if err != nil {
		// The input keeps running with its previous config. Report the error
		// without leaving the running state.
		mgr.logger.Error("failed to update input", "name", name, "error", err)
		mgr.setUpdateError(name, fmt.Sprintf("update failed, running previous config: %v", err))
		return
	}
	oldProcs := extractProcessors(mi.Cfg)
	newProcs := extractProcessors(cfg)
	mgr.logger.Info("tracking input processors in use", "name", name, "oldProcs", oldProcs, "newProcs", newProcs)
	// Cfg is written under both mi's lock and mgr.mu, so it can be read
	// under either one: stopInput reads it holding only
	// mgr.mu, and must not take mi's lock (this function holds mi then mgr.mu).
	mgr.mu.Lock()
	mgr.untrackProcessorsInUse(name, oldProcs)
	mgr.trackProcessorsInUse(name, newProcs)
	mi.Cfg = cfg
	mgr.mu.Unlock()
	mgr.setUpdateError(name, "")
	mgr.logger.Info("updated input", "name", name)
}

// reconcileInputs brings the running inputs in line with the store after the
// watch lost events: it stops inputs that were deleted, drops state left by
// deleted inputs that never started, and creates or updates the rest.
func (mgr *InputsManager) reconcileInputs() {
	cfgs, err := mgr.store.Config.List(mgr.storeCtx(), "inputs")
	if err != nil {
		mgr.logger.Error("reconcile: failed to list inputs", "error", err)
		return
	}
	mgr.mu.RLock()
	running := make([]string, 0, len(mgr.inputs))
	for name := range mgr.inputs {
		running = append(running, name)
	}
	mgr.mu.RUnlock()
	for _, name := range running {
		if _, ok := cfgs[name]; ok {
			continue
		}
		mgr.logger.Info("reconcile: stopping input no longer configured", "name", name)
		if err := mgr.stopInput(name); err != nil {
			// Still running: keep it visible rather than deleting its state.
			mgr.logger.Error("reconcile: failed to stop input", "name", name, "error", err)
			mgr.setInputState(name, collstore.StateFailed, err.Error())
			continue
		}
		mgr.store.State.Delete(mgr.storeCtx(), collstore.KindInputs, name)
	}
	// Inputs that failed to start are not in mgr.inputs, so the loop above
	// cannot see their deletion. Drop any state not backed by config or by a
	// running input.
	stateNames, err := mgr.store.State.Keys(mgr.storeCtx(), collstore.KindInputs)
	if err != nil {
		mgr.logger.Error("reconcile: failed to list input states", "error", err)
	}
	for _, name := range stateNames {
		if _, ok := cfgs[name]; ok {
			continue
		}
		mgr.mu.RLock()
		_, running := mgr.inputs[name]
		mgr.mu.RUnlock()
		if !running {
			mgr.store.State.Delete(mgr.storeCtx(), collstore.KindInputs, name)
		}
	}
	for name, obj := range cfgs {
		cfg, ok := obj.(map[string]any)
		if !ok {
			mgr.logger.Error("reconcile: invalid input config", "name", name)
			continue
		}
		mgr.createInput(name, cfg)
	}
}

func (mgr *InputsManager) stopInput(name string) error {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	mi, ok := mgr.inputs[name]
	if !ok {
		return nil
	}
	mgr.logger.Info("stopping input", "name", name)
	mgr.setInputState(name, collstore.StateStopping, "")
	err := mi.Impl.Close()
	if err != nil {
		mgr.logger.Error("failed to close input", "name", name, "error", err)
		return fmt.Errorf("failed to close input: %w", err)
	}
	procs := extractProcessors(mi.Cfg)
	mgr.untrackProcessorsInUse(name, procs)
	mgr.setInputState(name, collstore.StateStopped, "")
	delete(mgr.inputs, name)
	return nil
}

// DeleteInput stops the input and drops its state. It runs on the event loop once
// the config is gone from the store. It must not delete the config itself: by
// now the name may be configured again, and that config would be lost.
func (mgr *InputsManager) DeleteInput(name string) error {
	if err := mgr.stopInput(name); err != nil {
		// Still running: keep it visible rather than dropping its state.
		mgr.setInputState(name, collstore.StateFailed, err.Error())
		return err
	}
	mgr.store.State.Delete(mgr.storeCtx(), collstore.KindInputs, name)
	return nil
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

func (mgr *InputsManager) trackProcessorsInUse(in string, procs []string) {
	for _, p := range procs {
		if mgr.processorsInUse[p] == nil {
			mgr.processorsInUse[p] = make(map[string]struct{})
		}
		mgr.processorsInUse[p][in] = struct{}{}
	}
}

func (mgr *InputsManager) untrackProcessorsInUse(in string, procs []string) {
	for _, p := range procs {
		if users, ok := mgr.processorsInUse[p]; ok {
			delete(users, in)
			if len(users) == 0 {
				delete(mgr.processorsInUse, p)
			}
		}
	}
}

func (mgr *InputsManager) ProcessorInUse(name string) bool {
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	users, ok := mgr.processorsInUse[name]
	if !ok {
		return false
	}
	return len(users) > 0
}

// reconcileProcessors re-applies the stored config of every processor in use
// after the processors watch lost events. Which updates were lost is unknown,
// so unchanged processors are rebuilt too.
func (mgr *InputsManager) reconcileProcessors() {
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

func (mgr *InputsManager) updateProcessor(name string, cfg map[string]any) {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	for _, mi := range mgr.inputs {
		err := mi.updateProcessor(name, cfg)
		if err != nil {
			mgr.logger.Error("failed to update event processor for input", "processorName", name, "inputName", mi.Name, "error", err)
		}
	}
}

func (mi *ManagedInput) updateProcessor(name string, cfg map[string]any) error {
	mi.Lock()
	defer mi.Unlock()
	return mi.Impl.UpdateProcessor(name, cfg)
}

// State store helpers

func (mgr *InputsManager) setInputState(name, state, failedReason string) {
	is := &collstore.InputState{
		ComponentState: collstore.ComponentState{
			// Name:          name,
			IntendedState: collstore.IntendedStateEnabled,
			State:         state,
			FailedReason:  failedReason,
			LastUpdated:   time.Now(),
		},
	}
	mgr.store.State.Set(mgr.storeCtx(), collstore.KindInputs, name, is)
}

// setUpdateError records why the last update of a running input was rejected,
// or clears it when reason is empty. Other states, such as one left by a
// failed close, are kept.
func (mgr *InputsManager) setUpdateError(name, reason string) {
	st := mgr.GetInputState(name)
	if st == nil || st.State != collstore.StateRunning || st.FailedReason == reason {
		return
	}
	mgr.setInputState(name, collstore.StateRunning, reason)
}

// GetInputState returns the runtime state of an input from the state store.
func (mgr *InputsManager) GetInputState(name string) *collstore.InputState {
	v, ok, err := mgr.store.State.Get(mgr.storeCtx(), collstore.KindInputs, name)
	if err != nil || !ok {
		return nil
	}
	is, ok := v.(*collstore.InputState)
	if !ok {
		return nil
	}
	return is
}

// ListInputStates returns all input states from the state store.
func (mgr *InputsManager) ListInputStates() []*collstore.InputState {
	states := make([]*collstore.InputState, 0)
	mgr.store.State.List(mgr.storeCtx(), collstore.KindInputs, func(name string, v any) bool {
		if is, ok := v.(*collstore.InputState); ok {
			states = append(states, is)
		}
		return false
	})
	return states
}

// storeCtx is not cancelled with the manager, so that the final states are
// still recorded during shutdown.
func (mgr *InputsManager) storeCtx() context.Context {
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
