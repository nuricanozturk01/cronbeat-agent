package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/rest"
)

const (
	// DefaultInterval matches the usual resolution of metrics-server.
	DefaultInterval = 15 * time.Second

	sampleTimeout = 10 * time.Second
	jobNameLabel  = "batch.kubernetes.io/job-name"
	metricsAPI    = "/apis/metrics.k8s.io/v1beta1"
)

// ContainerUsage is the memory one container of a Job pod uses right now.
type ContainerUsage struct {
	Namespace, Job, Container string
	Bytes                     int64
}

// Source lists the current usage of Job pods, an empty namespace means all.
type Source interface {
	Usage(ctx context.Context, namespace string) ([]ContainerUsage, error)
}

type metricsSource struct{ client rest.Interface }

// NewMetricsSource reads metrics.k8s.io, which needs metrics-server.
func NewMetricsSource(client rest.Interface) Source { return metricsSource{client: client} }

type podMetricsList struct {
	Items []struct {
		Metadata struct {
			Namespace string            `json:"namespace"`
			Labels    map[string]string `json:"labels"`
		} `json:"metadata"`
		Containers []struct {
			Name  string            `json:"name"`
			Usage map[string]string `json:"usage"`
		} `json:"containers"`
	} `json:"items"`
}

func (m metricsSource) Usage(ctx context.Context, namespace string) ([]ContainerUsage, error) {
	path := metricsAPI + "/pods"
	if namespace != "" {
		path = metricsAPI + "/namespaces/" + namespace + "/pods"
	}
	body, err := m.client.Get().AbsPath(path).Param("labelSelector", jobNameLabel).DoRaw(ctx)
	if err != nil {
		return nil, err
	}
	var list podMetricsList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("decode pod metrics: %w", err)
	}
	var out []ContainerUsage
	for _, pod := range list.Items {
		job := pod.Metadata.Labels[jobNameLabel]
		if job == "" {
			continue
		}
		for _, c := range pod.Containers {
			q, err := resource.ParseQuantity(c.Usage["memory"])
			if err != nil {
				continue
			}
			out = append(out, ContainerUsage{
				Namespace: pod.Metadata.Namespace, Job: job, Container: c.Name, Bytes: q.Value(),
			})
		}
	}
	return out, nil
}

// Sampler feeds the store until its context ends.
type Sampler struct {
	Source     Source
	Store      *Store
	Namespaces []string
	Interval   time.Duration
	Log        *slog.Logger

	failing bool
}

// Run samples periodically until ctx ends.
func (s *Sampler) Run(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		s.Sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Sample reads the metrics once. A failure is logged when it starts and when it
// ends, not on every round.
func (s *Sampler) Sample(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	namespaces := s.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{""}
	}
	var failure error
	for _, ns := range namespaces {
		usage, err := s.Source.Usage(ctx, ns)
		if err != nil {
			failure = err
			continue
		}
		for _, u := range usage {
			s.Store.Observe(u.Namespace, u.Job, u.Container, u.Bytes)
		}
	}
	s.report(failure)
}

func (s *Sampler) report(err error) {
	failing := err != nil
	if s.Log == nil || failing == s.failing {
		return
	}
	s.failing = failing
	if failing {
		s.Log.Warn("memory metrics are not available; is metrics-server installed and allowed?",
			"error", err.Error())
		return
	}
	s.Log.Info("memory metrics are available again")
}
