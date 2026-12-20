package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"cronbeat.dev/cronbeat-agent/internal/api"
	"cronbeat.dev/cronbeat-agent/internal/config"
	"cronbeat.dev/cronbeat-agent/internal/memory"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type fixedUsage struct{ usage []memory.ContainerUsage }

func (f fixedUsage) Usage(context.Context, string) ([]memory.ContainerUsage, error) {
	return f.usage, nil
}

func TestMemoryFiguresReachTheAPI(t *testing.T) {
	var mu sync.Mutex
	var capabilities []string
	var events []api.Event
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/v1/sync", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"monitors":[{"namespace":"default","name":"backup"}]}`))
	})
	mux.HandleFunc("/agent/v1/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		var body api.HeartbeatRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		capabilities = body.Capabilities
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/agent/v1/events", func(w http.ResponseWriter, r *http.Request) {
		var ev api.Event
		_ = json.NewDecoder(r.Body).Decode(&ev)
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	kube := fake.NewSimpleClientset(cronJob("backup"), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "run-1-x", Labels: map[string]string{"batch.kubernetes.io/job-name": "run-1"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("100Mi")},
		}}}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			Config:  config.Config{ClusterName: "prod", MemoryMetricsEnabled: true},
			Kube:    kube,
			API:     api.NewClient(server.URL, key, server.Client(), api.RetryConfig{MaxAttempts: 1}, nopLog),
			Log:     nopLog,
			Metrics: fixedUsage{[]memory.ContainerUsage{{Namespace: "default", Job: "run-1", Container: "main", Bytes: 90 << 20}}},
			Timing: Timing{
				SyncInterval: time.Hour, HeartbeatInterval: 20 * time.Millisecond, SampleInterval: 20 * time.Millisecond,
			},
		})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()

	eventually(t, "capability reported", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Equal(capabilities, []string{api.CapabilityMemoryMetrics})
	})
	time.Sleep(100 * time.Millisecond) // a few sampling rounds
	finished := completedJob("backup", "run-1")
	if _, err := kube.BatchV1().Jobs("default").Create(ctx, finished, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "memory figures on the finished run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.ContainsFunc(events, func(e api.Event) bool {
			return e.JobUID == string(finished.UID) && e.Type == api.EventJobSucceeded &&
				e.PeakMemoryBytes != nil && *e.PeakMemoryBytes == 90<<20 &&
				e.MemoryLimitBytes != nil && *e.MemoryLimitBytes == 100<<20
		})
	})
}
