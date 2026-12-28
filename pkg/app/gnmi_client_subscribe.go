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
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/openconfig/gnmi/proto/gnmi"
	"github.com/openconfig/grpctunnel/tunnel"
	"google.golang.org/grpc"

	"github.com/openconfig/gnmic/pkg/api"
	"github.com/openconfig/gnmic/pkg/api/target"
	"github.com/openconfig/gnmic/pkg/api/types"
	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/lockers"
	"github.com/openconfig/gnmic/pkg/logging"
	"github.com/openconfig/gnmic/pkg/utils"
)

type subscriptionRequest struct {
	// subscription name
	name string
	// subscription config
	cfg *types.SubscriptionConfig
	// gNMI subscription request
	req *gnmi.SubscribeRequest
}

func (a *App) TargetSubscribeStream(ctx context.Context, tc *types.TargetConfig) {
	if a.locker == nil {
		nctx, cancel := context.WithCancel(ctx)
		gen := a.registerTargetAttempt(tc.Name, cancel)
		t, err := a.newTarget(tc)
		if err != nil {
			cancel()
			a.cleanupTargetGeneration(tc.Name, gen, nil)
			logging.LogErrUnlessCanceled(a.Logger, err, "failed to initialize target", "target", tc.Name)
			return
		}
		t.Cfn = cancel
		if !a.publishTargetGeneration(tc.Name, gen, t, nctx) {
			cancel()
			a.cleanupTargetGeneration(tc.Name, gen, t)
			return
		}
		a.Logger.Info("queuing target", "target", tc.Name)
		select {
		case a.targetsChan <- t:
		case <-nctx.Done():
			cancel()
			a.cleanupTargetGeneration(tc.Name, gen, t)
			return
		}
		a.Logger.Info("subscribing to target", "target", tc.Name)
		go func() {
			err := a.clientSubscribeTarget(nctx, cancel, tc, t)
			if err != nil {
				logging.LogErrUnlessCanceled(a.Logger, err, "failed to subscribe")
				return
			}
		}()
		return
	}

	lockKey := a.targetLockKey(tc.Name)
	hadConfig := a.targetConfigExists(tc.Name)
	var prevGen uint64

	for {
		if ctx.Err() != nil {
			if prevGen != 0 {
				a.cleanupTargetGeneration(tc.Name, prevGen, nil)
			}
			return
		}

		nctx, cancel := context.WithCancel(ctx)
		var gen uint64
		if prevGen == 0 {
			gen = a.registerTargetAttempt(tc.Name, cancel)
		} else {
			var ok bool
			gen, ok = a.advanceTargetAttempt(tc.Name, prevGen, cancel)
			if !ok {
				cancel()
				return
			}
		}

		t, err := a.newTarget(tc)
		if err != nil {
			cancel()
			a.cleanupTargetGeneration(tc.Name, gen, nil)
			logging.LogErrUnlessCanceled(a.Logger, err, "failed to initialize target", "target", tc.Name)
			return
		}
		t.Cfn = cancel

		acquired, err := a.acquireTargetLock(ctx, nctx, cancel, tc.Name, lockKey, gen)
		if err != nil || !acquired {
			cancel()
			t.Close()
			a.cleanupTargetGeneration(tc.Name, gen, nil)
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				a.Logger.Info("timed out acquiring lock for target", "target", tc.Name)
			case errors.Is(err, lockers.ErrCanceled) || errors.Is(err, context.Canceled):
				a.Logger.Info("lock attempt for target canceled", "target", tc.Name)
			case err != nil:
				logging.LogErrUnlessCanceled(a.Logger, err, "failed to lock target", "target", tc.Name)
			}
			return
		}

		if !a.publishTargetGeneration(tc.Name, gen, t, nctx) {
			cancel()
			a.cleanupTargetGeneration(tc.Name, gen, t)
			if !a.hasTargetAttempt(tc.Name) {
				a.unlockTarget(ctx, tc.Name, lockKey)
			}
			return
		}

		a.Logger.Info("queuing target", "target", tc.Name)
		select {
		case a.targetsChan <- t:
		case <-nctx.Done():
			cancel()
			if a.cleanupTargetGeneration(tc.Name, gen, t) {
				a.unlockTarget(ctx, tc.Name, lockKey)
			}
			return
		}

		a.Logger.Info("subscribing to target", "target", tc.Name)
		go func(subCtx context.Context, subCancel context.CancelFunc, targetCfg *types.TargetConfig, targetObj *target.Target) {
			err := a.clientSubscribeTarget(subCtx, subCancel, targetCfg, targetObj)
			if err != nil {
				logging.LogErrUnlessCanceled(a.Logger, err, "failed to subscribe")
				return
			}
		}(nctx, cancel, tc, t)

		doneChan, errChan := a.locker.KeepLock(nctx, lockKey)
		select {
		case <-nctx.Done():
			cancel()
			logging.LogErrUnlessCanceled(a.Logger, nctx.Err(), "target stopped", "target", tc.Name)
			a.cleanupTargetGeneration(tc.Name, gen, t)
			return
		case <-doneChan:
			cancel()
			a.Logger.Info("target lock removed", "target", tc.Name)
			a.cleanupTargetGeneration(tc.Name, gen, t)
			return
		case err := <-errChan:
			cancel()
			logging.LogErrUnlessCanceled(a.Logger, err, "failed to maintain target lock", "target", tc.Name)
			a.removeTargetRuntime(tc.Name, t)
			if a.isCurrentTargetGen(tc.Name, gen) {
				a.unlockTarget(ctx, tc.Name, lockKey)
			}
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				a.cleanupTargetGeneration(tc.Name, gen, nil)
				return
			}
			if hadConfig && !a.targetConfigExists(tc.Name) {
				a.cleanupTargetGeneration(tc.Name, gen, nil)
				return
			}
			retryCtx, retryCancel := context.WithCancel(ctx)
			if !a.replaceTargetAttemptCancel(tc.Name, gen, retryCancel) {
				retryCancel()
				return
			}
			slept := sleepWithContext(retryCtx, a.Config.LocalFlags.SubscribeLockRetry)
			retryCancel()
			if !slept || (hadConfig && !a.targetConfigExists(tc.Name)) {
				a.cleanupTargetGeneration(tc.Name, gen, nil)
				return
			}
			prevGen = gen
		}
	}
}

func (a *App) acquireTargetLock(parentCtx, nctx context.Context, cancel context.CancelFunc, targetName, lockKey string, gen uint64) (bool, error) {
	deadline := a.targetLockAcquireTimeout()
	retryInterval := a.targetLockRetryInterval(deadline)
	instanceName := ""
	if a.Config != nil && a.Config.Clustering != nil {
		instanceName = a.Config.Clustering.InstanceName
	}

	var mu sync.Mutex
	var acquired, timedOut bool
	timer := time.AfterFunc(deadline, func() {
		mu.Lock()
		if !acquired {
			timedOut = true
			cancel()
		}
		mu.Unlock()
	})
	defer timer.Stop()

	for {
		if nctx.Err() != nil {
			mu.Lock()
			wasTimedOut := timedOut
			mu.Unlock()
			if wasTimedOut {
				return false, context.DeadlineExceeded
			}
			return false, lockers.ErrCanceled
		}

		a.Logger.Info("acquiring lock for target", "target", targetName)
		ok, err := a.locker.Lock(nctx, lockKey, []byte(instanceName))
		if err == nil && ok {
			mu.Lock()
			if timedOut {
				mu.Unlock()
				if a.isCurrentTargetGen(targetName, gen) || !a.hasTargetAttempt(targetName) {
					a.unlockTarget(parentCtx, targetName, lockKey)
				}
				return false, context.DeadlineExceeded
			}
			acquired = true
			mu.Unlock()
			timer.Stop()
			a.Logger.Info("acquired lock for target", "target", targetName)
			return true, nil
		}

		mu.Lock()
		wasTimedOut := timedOut
		mu.Unlock()
		if wasTimedOut {
			return false, context.DeadlineExceeded
		}
		if errors.Is(err, lockers.ErrCanceled) || errors.Is(err, context.Canceled) || nctx.Err() != nil {
			return false, lockers.ErrCanceled
		}
		if err != nil {
			logging.LogErrUnlessCanceled(a.Logger, err, "failed to lock target", "target", targetName)
		}
		if !sleepWithContext(nctx, retryInterval) {
			mu.Lock()
			wasTimedOut = timedOut
			mu.Unlock()
			if wasTimedOut {
				return false, context.DeadlineExceeded
			}
			return false, lockers.ErrCanceled
		}
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (a *App) TargetSubscribeOnce(ctx context.Context, tc *types.TargetConfig) error {
	nctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.operLock.Lock()
	_, err := a.initTarget(tc)
	a.operLock.Unlock()
	if err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "failed to initialize target", "target", tc.Name)
		return err
	}
	a.Logger.Info("subscribing to target", "target", tc.Name)
	err = a.clientSubscribeOnce(nctx, tc)
	if err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "failed to subscribe")
		return err
	}
	return nil
}

func (a *App) TargetSubscribePoll(ctx context.Context, tc *types.TargetConfig) {
	nctx, cancel := context.WithCancel(ctx)
	a.operLock.Lock()
	if cfn, ok := a.targetsLockFn[tc.Name]; ok {
		cfn()
	}
	a.targetsLockFn[tc.Name] = cancel
	_, err := a.initTarget(tc)
	a.operLock.Unlock()
	if err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "failed to initialize target", "target", tc.Name)
		return
	}
	a.Logger.Info("subscribing to target", "target", tc.Name)
	err = a.clientSubscribe(nctx, tc)
	if err != nil {
		logging.LogErrUnlessCanceled(a.Logger, err, "failed to subscribe")
		return
	}
}

func (a *App) clientSubscribe(ctx context.Context, tc *types.TargetConfig) error {
	a.operLock.RLock()
	t, ok := a.Targets[tc.Name]
	a.operLock.RUnlock()

	if !ok {
		return fmt.Errorf("unknown target name: %q", tc.Name)
	}
	if t.Cfn != nil {
		t.Cfn()
	}
	gnmiCtx, cancel := context.WithCancel(ctx)
	t.Cfn = cancel
	return a.clientSubscribeTarget(gnmiCtx, cancel, tc, t)
}

func (a *App) clientSubscribeTarget(ctx context.Context, cancel context.CancelFunc, tc *types.TargetConfig, t *target.Target) error {
	subscriptionsConfigs := t.Subscriptions
	if len(subscriptionsConfigs) == 0 {
		subscriptionsConfigs = a.Config.Subscriptions
	}
	if len(subscriptionsConfigs) == 0 {
		return fmt.Errorf("target %q has no subscriptions defined", tc.Name)
	}
	subRequests := make([]subscriptionRequest, 0, len(subscriptionsConfigs))
	for scName, sc := range subscriptionsConfigs {
		req, err := utils.CreateSubscribeRequest(sc, tc, a.Config.Encoding)
		if err != nil {
			if errors.Is(errors.Unwrap(err), config.ErrConfig) || errors.Is(errors.Unwrap(err), api.ErrInvalidValue) {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
		}
		subRequests = append(subRequests, subscriptionRequest{name: scName, req: req})
	}
CRCLIENT:
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		targetDialOpts := make([]grpc.DialOption, len(a.dialOpts))
		copy(targetDialOpts, a.dialOpts)
		if a.Config.UseTunnelServer {
			a.ttm.Lock()
			a.tunTargetCfn[tunnel.Target{ID: tc.Name, Type: tc.TunnelTargetType}] = cancel
			a.ttm.Unlock()
			targetDialOpts = append(targetDialOpts,
				grpc.WithContextDialer(a.tunDialerFn(ctx, tc)),
			)
			// overwrite target address
			t.Config.Address = t.Config.Name
		}
		err := t.CreateGNMIClient(ctx, targetDialOpts...)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				a.Logger.Info("failed to initialize target: timeout reached", "target", tc.Name, "timeout", t.Config.Timeout)
			} else {
				logging.LogErrUnlessCanceled(a.Logger, err, "failed to initialize target", "target", tc.Name)
			}
			a.Logger.Info("retrying target", "target", tc.Name, "after", t.Config.RetryTimer)
			if !sleepWithContext(ctx, t.Config.RetryTimer) {
				return ctx.Err()
			}
			goto CRCLIENT
		}
	}
	a.Logger.Info("target gNMI client created", "target", t.Config.Name)

	for _, sreq := range subRequests {
		a.Logger.Info("sending gNMI SubscribeRequest",
			"target", t.Config.Name,
			"subscribe", sreq.req,
			"mode", sreq.req.GetSubscribe().GetMode(),
			"encoding", sreq.req.GetSubscribe().GetEncoding(),
		)
		go t.Subscribe(ctx, sreq.req, sreq.name)
	}
	return nil
}

func (a *App) clientSubscribeOnce(ctx context.Context, tc *types.TargetConfig) error {
	a.operLock.RLock()
	t, ok := a.Targets[tc.Name]
	a.operLock.RUnlock()
	if !ok {
		return fmt.Errorf("unknown target name: %q", tc.Name)
	}

	subscriptionsConfigs := t.Subscriptions
	if len(subscriptionsConfigs) == 0 {
		subscriptionsConfigs = a.Config.Subscriptions
	}
	if len(subscriptionsConfigs) == 0 {
		return fmt.Errorf("target %q has no subscriptions defined", tc.Name)
	}
	subRequests := make([]subscriptionRequest, 0, len(subscriptionsConfigs))
	for scName, sc := range subscriptionsConfigs {
		req, err := utils.CreateSubscribeRequest(sc, tc, a.Config.Encoding)
		if err != nil {
			if errors.Is(errors.Unwrap(err), config.ErrConfig) {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(1)
			}
		}
		name := sc.Name
		if name == "" {
			name = scName
		}
		subRequests = append(subRequests, subscriptionRequest{name: name, cfg: sc, req: req})
	}
	gnmiCtx, cancel := context.WithCancel(ctx)
	t.Cfn = cancel
CRCLIENT:
	targetDialOpts := a.dialOpts
	if a.Config.UseTunnelServer {
		a.ttm.Lock()
		a.tunTargetCfn[tunnel.Target{ID: tc.Name, Type: tc.TunnelTargetType}] = cancel
		a.ttm.Unlock()
		targetDialOpts = append(targetDialOpts,
			grpc.WithContextDialer(a.tunDialerFn(gnmiCtx, tc)),
		)
		// overwrite target address
		t.Config.Address = t.Config.Name
	}
	if err := t.CreateGNMIClient(ctx, targetDialOpts...); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			a.Logger.Info("failed to initialize target: timeout reached", "target", tc.Name, "timeout", t.Config.Timeout)
		} else {
			logging.LogErrUnlessCanceled(a.Logger, err, "failed to initialize target", "target", tc.Name)
		}
		a.Logger.Info("retrying target", "target", tc.Name, "after", t.Config.RetryTimer)
		time.Sleep(t.Config.RetryTimer)
		goto CRCLIENT

	}
	a.Logger.Info("target gNMI client created", "target", t.Config.Name)
OUTER:
	for _, sreq := range subRequests {
		a.Logger.Info("sending gNMI SubscribeRequest",
			"target", t.Config.Name,
			"subscribe", sreq.req,
			"mode", sreq.req.GetSubscribe().GetMode(),
			"encoding", sreq.req.GetSubscribe().GetEncoding(),
		)
		rspCh, errCh := t.SubscribeOnceChan(gnmiCtx, sreq.req)
		for {
			select {
			case err := <-errCh:
				if errors.Is(err, io.EOF) {
					a.Logger.Info("subscription closed stream (EOF)", "target", t.Config.Name, "subscription", sreq.name)
					close(rspCh)
					// next subscription or end
					continue OUTER
				}
				return err
			case rsp := <-rspCh:
				m := a.subscriptionMeta(t.Config, sreq.name, sreq.cfg)
				a.export(ctx, rsp, m, t.Config.Outputs...)
			}
		}
	}
	return nil
}

func (a *App) clientSubscribePoll(ctx context.Context, targetName, subscriptionName string) error {
	a.operLock.RLock()
	t, ok := a.Targets[targetName]
	a.operLock.RUnlock()
	if !ok {
		return fmt.Errorf("unknown target name %q", targetName)
	}
	return t.SubscribePoll(ctx, subscriptionName)
}
