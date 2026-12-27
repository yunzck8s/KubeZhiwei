package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func expiredCompleteSnapshot() *resolverSnapshot {
	return &resolverSnapshot{
		fetchedAt:     time.Now().Add(-time.Hour),
		builtAt:       time.Now().Add(-5 * time.Minute),
		nacosServices: []string{"svc-a"},
		deployments:   map[string]ResolvedDeployment{"svc-a": {Namespace: "mes", Deployment: "dep-a"}},
	}
}

func TestResolverSnapshotKeepsLastCompleteOnFailure(t *testing.T) {
	r := NewSLAServiceResolver(nil, func(context.Context) (*nacosClient, error) {
		return nil, errors.New("nacos down")
	}, nil)
	r.snap = expiredCompleteSnapshot()

	if dep, ok := r.ResolveDeployment(context.Background(), "svc-a"); !ok || dep.Deployment != "dep-a" {
		t.Fatalf("degraded rebuild dropped attribution: %+v %v", dep, ok)
	}
	if time.Since(r.snap.fetchedAt) > time.Minute {
		t.Fatal("kept snapshot must wait a TTL before the next rebuild")
	}
}

func TestResolverSnapshotIgnoresCancelledCaller(t *testing.T) {
	r := NewSLAServiceResolver(nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.ResolvePaths(ctx, []string{"/api/orders"})
	if r.snap != nil {
		t.Fatal("cancelled caller must not populate the shared cache")
	}
}

func TestListResolvedServicesBoundsOnlyTheWait(t *testing.T) {
	release := make(chan struct{})
	buildErr := make(chan error, 1)
	r := NewSLAServiceResolver(nil, func(ctx context.Context) (*nacosClient, error) {
		<-release
		buildErr <- ctx.Err()
		return nil, errors.New("slow nacos")
	}, nil)
	r.snap = expiredCompleteSnapshot()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	svcs, _ := r.ListResolvedServices(ctx)
	if len(svcs) != 1 || svcs[0] != "svc-a" {
		t.Fatalf("expected previous snapshot while rebuild is pending, got %v", svcs)
	}
	<-ctx.Done()
	close(release)
	if err := <-buildErr; err != nil {
		t.Fatalf("rebuild inherited the caller deadline: %v", err)
	}
}

func TestResolverSnapshotTreatsPartialListAsDegraded(t *testing.T) {
	for _, resource := range []string{"replicasets", "pods", "deployments"} {
		cli := fake.NewSimpleClientset()
		cli.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("list failed")
		})
		r := NewSLAServiceResolver(nil, nil, func() (kubernetes.Interface, error) { return cli, nil })
		r.snap = expiredCompleteSnapshot()
		if _, ok := r.ResolveDeployment(context.Background(), "svc-a"); !ok {
			t.Fatalf("failed %s list overwrote the complete snapshot", resource)
		}
	}
}

func TestResolverSnapshotStaleLimitAndInvalidate(t *testing.T) {
	down := func(context.Context) (*nacosClient, error) { return nil, errors.New("nacos down") }
	r := NewSLAServiceResolver(nil, down, nil)
	r.snap = expiredCompleteSnapshot()
	r.snap.builtAt = time.Now().Add(-resolverStaleLimit - time.Minute)
	if _, ok := r.ResolveDeployment(context.Background(), "svc-a"); ok {
		t.Fatal("stale snapshot must be dropped after resolverStaleLimit")
	}

	var invalidating *SLAServiceResolver
	invalidating = NewSLAServiceResolver(nil, func(context.Context) (*nacosClient, error) {
		invalidating.InvalidateCache()
		return nil, errors.New("nacos down")
	}, nil)
	invalidating.ResolveDeployment(context.Background(), "svc-a")
	if invalidating.snap != nil {
		t.Fatal("build started before InvalidateCache must not be cached")
	}
}
