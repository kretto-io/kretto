package system

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/health"
)

const signalComponentName = "signal_component"

var (
	waitGroup     sync.WaitGroup
	shutdownState atomic.Bool
)

func InitGlobalContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

func CatchSignal(ctx context.Context, cancel context.CancelFunc, logger log.Logger) {
	logger = logger.WithComponent(signalComponentName)

	waitGroup.Add(1)
	defer waitGroup.Done()

	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)

	select {
	case typeSignal := <-c:
		shutdownState.Store(true)
		logger.WarnwCtx(ctx, "", "Signal received", "signal", typeSignal.String())

		health.GetHealthManager().SetShuttingDown()
		cancel()

		// A repeated signal forces an exit without waiting for the graceful shutdown
		go func() {
			<-c
			logger.WarnwCtx(ctx, "", "Second signal received, forcing exit")
			os.Exit(1)
		}()

	case <-ctx.Done():
		return
	}
}

func GetWaitGroup() *sync.WaitGroup {
	return &waitGroup
}

func IsShuttingDown(ctx context.Context) bool {
	// Check the global state
	if shutdownState.Load() {
		return true
	}

	// Check the context error
	if ctx.Err() != nil {
		return true
	}

	// Also check the special context value
	if val := ctx.Value("shutting_down"); val != nil {
		if b, ok := val.(bool); ok && b {
			return true
		}
	}

	return false
}
