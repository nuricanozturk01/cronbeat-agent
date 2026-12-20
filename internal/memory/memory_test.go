package memory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestPeakKeepsTheHighestSampleOfTheTightestContainer(t *testing.T) {
	s := NewStore()
	s.SetLimits("ops", "job-1", map[string]int64{"main": 1000, "sidecar": 100})
	s.Observe("ops", "job-1", "main", 500)
	s.Observe("ops", "job-1", "main", 900)
	s.Observe("ops", "job-1", "main", 200)
	s.Observe("ops", "job-1", "sidecar", 50)

	peak, limit := s.Peak("ops", "job-1")

	if peak == nil || *peak != 900 || limit == nil || *limit != 1000 {
		t.Fatalf("peak=%v limit=%v", peak, limit)
	}
}

func TestPeakWithoutLimitOrSamples(t *testing.T) {
	s := NewStore()
	if peak, limit := s.Peak("ops", "none"); peak != nil || limit != nil {
		t.Fatalf("expected nothing, got %v %v", peak, limit)
	}
	s.Observe("ops", "job-1", "a", 10)
	s.Observe("ops", "job-1", "b", 30)
	if peak, limit := s.Peak("ops", "job-1"); peak == nil || *peak != 30 || limit != nil {
		t.Fatalf("peak=%v limit=%v", peak, limit)
	}
}

func TestForgetAndCapBoundTheMemory(t *testing.T) {
	s := newStore(2)
	s.Observe("ops", "a", "c", 1)
	s.Observe("ops", "b", "c", 1)
	s.Observe("ops", "c", "c", 1)
	if peak, _ := s.Peak("ops", "a"); peak != nil {
		t.Errorf("oldest job must be evicted")
	}
	s.Forget("ops", "c")
	if peak, _ := s.Peak("ops", "c"); peak != nil {
		t.Errorf("forgotten job must be gone")
	}
}

func TestSamplerReadsTheMetricsAPI(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"?"+r.URL.Query().Get("labelSelector"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"PodMetricsList","apiVersion":"metrics.k8s.io/v1beta1","items":[
			{"metadata":{"name":"job-1-x","namespace":"ops","labels":{"batch.kubernetes.io/job-name":"job-1"}},
			 "containers":[{"name":"main","usage":{"cpu":"1m","memory":"64Mi"}}]},
			{"metadata":{"name":"other","namespace":"ops"},"containers":[{"name":"main","usage":{"memory":"1Gi"}}]}]}`))
	}))
	defer server.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore()
	sampler := &Sampler{Source: NewMetricsSource(client.CoreV1().RESTClient()), Store: store}

	sampler.Sample(context.Background())
	sampler.Namespaces = []string{"ops"}
	sampler.Sample(context.Background())

	if peak, _ := store.Peak("ops", "job-1"); peak == nil || *peak != 64<<20 {
		t.Fatalf("peak = %v", peak)
	}
	want := []string{
		"/apis/metrics.k8s.io/v1beta1/pods?batch.kubernetes.io/job-name",
		"/apis/metrics.k8s.io/v1beta1/namespaces/ops/pods?batch.kubernetes.io/job-name",
	}
	if len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("paths = %v", paths)
	}
}
