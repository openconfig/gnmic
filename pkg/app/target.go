// © 2022 Nokia.
//
// This code is a Contribution to the gNMIc project (“Work”) made under the Google Software Grant and Corporate Contributor License Agreement (“CLA”) and governed by the Apache License 2.0.
// No other rights or licenses in or to any of Nokia’s intellectual property are granted for any other purpose.
// This code is provided on an “as is” basis without any warranties of any kind.
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"

	"github.com/fullstorydev/grpcurl"

	"github.com/openconfig/gnmic/pkg/api/target"
	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/logging"
)

// initTarget initializes a new target given its name.
// it assumes that the configLock as well as the operLock
// are acquired.
func (a *App) initTarget(tc *types.TargetConfig) (*target.Target, error) {
	t, ok := a.Targets[tc.Name]
	if !ok {
		t, err := a.buildTarget(tc)
		if err != nil {
			return nil, err
		}
		a.Targets[t.Config.Name] = t
		return t, nil
	}
	return t, nil
}

func (a *App) populateTargetSubscriptions(t *target.Target, tc *types.TargetConfig) {
	if a.Config == nil {
		return
	}
	for _, subName := range tc.Subscriptions {
		if sub, ok := a.Config.Subscriptions[subName]; ok {
			t.Subscriptions[subName] = sub
		}
	}
	if len(t.Subscriptions) == 0 {
		for n, sub := range a.Config.Subscriptions {
			t.Subscriptions[n] = sub
		}
	}
}

// buildTarget constructs a Target and loads its subscriptions and proto files
// without inserting it into a.Targets. Callers must hold a.configLock (at least
// RLock) when accessing a.Config.Subscriptions.
func (a *App) buildTarget(tc *types.TargetConfig) (*target.Target, error) {
	t := target.NewTarget(tc)
	a.populateTargetSubscriptions(t, tc)
	if err := a.parseProtoFiles(t); err != nil {
		return nil, err
	}
	return t, nil
}

// newTarget constructs a Target safely without holding a.operLock and without
// exposing it in a.Targets.
func (a *App) newTarget(tc *types.TargetConfig) (*target.Target, error) {
	t := target.NewTarget(tc)
	if a.configLock != nil {
		a.configLock.RLock()
	}
	a.populateTargetSubscriptions(t, tc)
	if a.configLock != nil {
		a.configLock.RUnlock()
	}
	if err := a.parseProtoFiles(t); err != nil {
		return nil, err
	}
	return t, nil
}

func (a *App) registerTargetAttempt(name string, cancel context.CancelFunc) uint64 {
	a.operLock.Lock()
	defer a.operLock.Unlock()
	if a.targetsLockFn == nil {
		a.targetsLockFn = make(map[string]context.CancelFunc)
	}
	if a.targetLockGen == nil {
		a.targetLockGen = make(map[string]uint64)
	}
	if cfn, ok := a.targetsLockFn[name]; ok {
		cfn()
	}
	a.targetLockSeq++
	gen := a.targetLockSeq
	a.targetsLockFn[name] = cancel
	a.targetLockGen[name] = gen
	return gen
}

func (a *App) advanceTargetAttempt(name string, prevGen uint64, cancel context.CancelFunc) (uint64, bool) {
	a.operLock.Lock()
	defer a.operLock.Unlock()
	if a.targetLockGen == nil || a.targetLockGen[name] != prevGen {
		return 0, false
	}
	a.targetLockSeq++
	gen := a.targetLockSeq
	a.targetsLockFn[name] = cancel
	a.targetLockGen[name] = gen
	return gen, true
}

func (a *App) replaceTargetAttemptCancel(name string, gen uint64, cancel context.CancelFunc) bool {
	a.operLock.Lock()
	defer a.operLock.Unlock()
	if a.targetLockGen == nil || a.targetLockGen[name] != gen {
		return false
	}
	a.targetsLockFn[name] = cancel
	return true
}

func (a *App) isCurrentTargetGen(name string, gen uint64) bool {
	a.operLock.RLock()
	defer a.operLock.RUnlock()
	return a.targetLockGen != nil && a.targetLockGen[name] == gen
}

func (a *App) hasTargetAttempt(name string) bool {
	a.operLock.RLock()
	defer a.operLock.RUnlock()
	_, ok := a.targetLockGen[name]
	return ok
}

func (a *App) publishTargetGeneration(name string, gen uint64, t *target.Target, ctx context.Context) bool {
	a.operLock.Lock()
	if a.targetLockGen == nil || a.targetLockGen[name] != gen || ctx.Err() != nil {
		a.operLock.Unlock()
		return false
	}
	if a.Targets == nil {
		a.Targets = make(map[string]*target.Target)
	}
	prev := a.Targets[name]
	a.Targets[name] = t
	a.operLock.Unlock()
	if prev != nil && prev != t {
		prev.Close()
	}
	return true
}

func (a *App) removeTargetRuntime(name string, t *target.Target) bool {
	if t == nil {
		return false
	}
	removed := false
	a.operLock.Lock()
	if a.Targets != nil && a.Targets[name] == t {
		delete(a.Targets, name)
		removed = true
	}
	a.operLock.Unlock()
	t.Close()
	return removed
}

func (a *App) cleanupTargetGeneration(name string, gen uint64, t *target.Target) bool {
	wasCurrentGen := false
	a.operLock.Lock()
	if a.targetLockGen != nil && a.targetLockGen[name] == gen {
		delete(a.targetLockGen, name)
		delete(a.targetsLockFn, name)
		wasCurrentGen = true
	}
	if t != nil && a.Targets != nil && a.Targets[name] == t {
		delete(a.Targets, name)
	}
	a.operLock.Unlock()
	if t != nil {
		t.Close()
	}
	return wasCurrentGen
}

func (a *App) stopTarget(ctx context.Context, name string) error {
	if a.Targets == nil {
		return nil
	}
	a.operLock.Lock()
	if _, ok := a.Targets[name]; !ok {
		a.operLock.Unlock()
		return fmt.Errorf("target %q does not exist", name)
	}

	a.Logger.Info("stopping target", "target", name)
	if cfn, ok := a.targetsLockFn[name]; ok {
		cfn()
		delete(a.targetsLockFn, name)
	}
	delete(a.targetLockGen, name)
	t := a.Targets[name]
	t.StopSubscriptions()
	delete(a.Targets, name)
	a.operLock.Unlock()
	if a.locker == nil {
		return nil
	}
	return a.locker.Unlock(ctx, a.targetLockKey(name))
}

func (a *App) DeleteTarget(ctx context.Context, name string) error {
	if a.Targets == nil {
		return nil
	}
	if !a.targetConfigExists(name) {
		return fmt.Errorf("target %q does not exist", name)
	}
	a.configLock.Lock()
	delete(a.Config.Targets, name)
	a.configLock.Unlock()
	a.Logger.Info("target deleted from config", "target", name)
	// delete from oper map
	a.operLock.Lock()
	cfn, lockTracked := a.targetsLockFn[name]
	if lockTracked {
		cfn()
		delete(a.targetsLockFn, name)
	}
	delete(a.targetLockGen, name)
	if a.c != nil {
		a.c.DeleteTarget(name)
	}
	t, running := a.Targets[name]
	if running {
		delete(a.Targets, name)
		t.Close()
	}
	a.operLock.Unlock()
	// Only release a lock this instance may hold: it ran the target or
	// started locking it. Other members' targets are left alone.
	if a.locker == nil || (!running && !lockTracked) {
		return nil
	}
	// The target is already gone from the config, so a failed unlock does not
	// fail the delete. Canceling the lock attempt above can also make the
	// locker forget the key before this call, which is then reported as an
	// unknown key.
	if err := a.locker.Unlock(ctx, a.targetLockKey(name)); err != nil {
		a.Logger.Warn("failed to release target lock", "target", name, "error", err)
	}
	return nil
}

// UpdateTargetConfig updates the subscriptions for an existing target
func (a *App) UpdateTargetSubscription(ctx context.Context, name string, subs []string) error {
	a.configLock.Lock()
	for _, subName := range subs {
		if _, ok := a.Config.Subscriptions[subName]; !ok {
			a.configLock.Unlock()
			return fmt.Errorf("subscription %q does not exist", subName)
		}
	}
	targetConfig := a.Config.Targets[name]
	targetConfig.Subscriptions = subs
	a.configLock.Unlock()

	if err := a.stopTarget(ctx, name); err != nil {
		return err
	}

	go a.TargetSubscribeStream(ctx, targetConfig)
	return nil
}

// AddTargetConfig adds a *TargetConfig to the configuration map
func (a *App) AddTargetConfig(tc *types.TargetConfig) {
	a.Logger.Info("adding target", "target", tc)

	a.configLock.Lock()
	defer a.configLock.Unlock()

	if _, ok := a.Config.Targets[tc.Name]; ok {
		return
	}
	if tc.BufferSize <= 0 {
		tc.BufferSize = a.Config.TargetBufferSize
	}
	if tc.RetryTimer <= 0 {
		tc.RetryTimer = a.Config.Retry
	}

	a.Config.Targets[tc.Name] = tc
}

func (a *App) parseProtoFiles(t *target.Target) error {
	if len(t.Config.ProtoFiles) == 0 {
		t.RootDesc = a.rootDesc
		return nil
	}
	a.Logger.Info("target loading proto files", "target", t.Config.Name)
	descSource, err := grpcurl.DescriptorSourceFromProtoFiles(t.Config.ProtoDirs, t.Config.ProtoFiles...)
	if err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "failed to load proto files")
		return err
	}
	t.RootDesc, err = descSource.FindSymbol("Nokia.SROS.root")
	if err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "could not get symbol 'Nokia.SROS.root'", "target", t.Config.Name)
		return err
	}
	a.Logger.Info("target loaded proto files", "target", t.Config.Name)
	return nil
}

func (a *App) targetConfigExists(name string) bool {
	a.configLock.RLock()
	_, ok := a.Config.Targets[name]
	a.configLock.RUnlock()
	return ok
}
