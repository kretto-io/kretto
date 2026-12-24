package controller

import (
	"context"
	"sync"
	"testing"
	"time"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/kretto-io/kretto/internal/testutil"
	"github.com/kretto-io/kretto/system/health"
)

// TestControllerSecret_CheckHealth_NoRace: the readiness flag is read by a health probe from another
// thread (`health.Manager.checkComponent` on every `/readyz`) and written in the `run` goroutine —
// so the field must be atomic. The guard of this test is `-race`: on a non-atomic bool the detector
// reports DATA RACE when the read overlaps with the write in defer on shutdown
// (verified: "Write at … secret.go `ready = false` / Previous read at … CheckHealth").
//
// Route: run() → ready.Store(true/false) ‖ CheckHealth() → ready.Load()
func TestControllerSecret_CheckHealth_NoRace(t *testing.T) {
	config := testutil.NewTestConfig(t)
	config.Setup()
	t.Cleanup(config.Cleanup)

	health.InitHealthManager()

	clientset := k8sfake.NewClientset()
	cs := newSecretEventHandler(clientset, testutil.NewTestLogger(t))

	ctx, cancel := context.WithCancel(context.Background())
	readyCh := make(chan error, 1)
	runDone := make(chan struct{})

	go func() {
		defer close(runDone)

		cs.run(ctx, readyCh)
	}()

	select {
	case <-readyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("secret controller did not become ready")
	}

	stop := make(chan struct{})

	var wg sync.WaitGroup

	for i := 0; i < 4; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for {
				select {
				case <-stop:
					return
				default:
					_ = cs.CheckHealth(context.Background())
				}
			}
		}()
	}

	// Shutdown: run() writes ready=false in defer while readers are still working
	cancel()
	<-runDone

	close(stop)
	wg.Wait()
}
