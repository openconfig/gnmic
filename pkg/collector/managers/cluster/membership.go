package cluster_manager

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/openconfig/gnmic/pkg/config"
	"github.com/openconfig/gnmic/pkg/lockers"
)

const (
	apiServiceName = "gnmic-api"
)

type Membership interface {
	Register(ctx context.Context, clusterName string, self *Registration) (func() error, error)
	GetMembers(ctx context.Context) (map[string]*Member, error)
	Watch(ctx context.Context) (<-chan map[string]*Member, func(), error)
}

type Registration struct {
	ID      string   // instance ID
	Name    string   // service Name
	Address string   // service Address
	Port    int      //service port
	Labels  []string // labels/tags list
}

type Member struct {
	ID      string   `json:"id,omitempty"`
	Address string   `json:"address,omitempty"`
	Labels  []string `json:"labels,omitempty"`
	Load    int64    `json:"load,omitempty"` // populated by the cluster manager based on lock count
	Targets []string `json:"targets,omitempty"`
}

func (m *Member) String() string {
	b, _ := json.Marshal(m)
	return string(b)
}

type membership struct {
	locker lockers.Locker
	logger *slog.Logger
	// clusterName string
	config *config.Clustering
}

func NewMembership(locker lockers.Locker, config *config.Clustering, logger *slog.Logger) Membership {
	return &membership{locker: locker, logger: logger, config: config}
}

func (m *membership) GetMembers(ctx context.Context) (map[string]*Member, error) {
	members := make(map[string]*Member)
	srvs, err := m.locker.GetServices(ctx, m.serviceName(), nil)
	if err != nil {
		return nil, err
	}
	for _, srv := range srvs {
		members[srv.ID] = &Member{
			ID:      srv.ID,
			Address: srv.Address,
			Labels:  srv.Tags,
		}
	}
	return members, nil
}

func (m *membership) Watch(ctx context.Context) (<-chan map[string]*Member, func(), error) {
	lockerCh := make(chan []*lockers.Service)
	ctx, cancel := context.WithCancel(ctx)
	serviceName := m.serviceName()
	m.logger.Info("watching services", "serviceName", serviceName)
	go m.locker.WatchServices(ctx, serviceName, []string{"cluster-name=" + m.config.ClusterName}, lockerCh, m.config.ServicesWatchTimer)

	ch := make(chan map[string]*Member)

	go func() {
		// Only the sender closes ch: a send on a closed channel panics.
		defer close(ch)
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case srvs, ok := <-lockerCh:
				if !ok {
					return
				}
				members := make(map[string]*Member)
				for _, srv := range srvs {
					members[srv.ID] = &Member{ID: srv.ID, Address: srv.Address, Labels: srv.Tags}
				}
				select {
				case <-ctx.Done():
					return
				case ch <- members:
				}
			}
		}
	}()
	return ch, cancel, nil
}

func (m *membership) Register(ctx context.Context, clusterName string, self *Registration) (func() error, error) {
	ctx, cancel := context.WithCancel(ctx)
	err := m.locker.Register(ctx, &lockers.ServiceRegistration{
		ID:      self.ID,
		Name:    fmt.Sprintf("%s-%s", clusterName, apiServiceName),
		Address: self.Address,
		Port:    self.Port,
		Tags:    self.Labels,
		TTL:     5 * time.Second, // TODO: make this configurable
	})
	return func() error {
		cancel()
		return m.locker.Deregister(self.ID)
	}, err
}

func (m *membership) serviceName() string {
	return fmt.Sprintf("%s-%s", m.config.ClusterName, apiServiceName)
}
