package main

import (
	"context"
	"fmt"
	"os"
	"runtime/debug"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/dispatcher"
	"github.com/kretto-io/kretto/hub"
	webhookcontroller "github.com/kretto-io/kretto/internal/controller/webhook"
	"github.com/kretto-io/kretto/internal/manager"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system"
	"github.com/kretto-io/kretto/system/auth"
	"github.com/kretto-io/kretto/system/certificates"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/health"
	"github.com/kretto-io/kretto/system/lifecycle"
	"github.com/kretto-io/kretto/system/observability"
	"github.com/kretto-io/kretto/system/secrets"
	"github.com/kretto-io/kretto/version"
	"github.com/kretto-io/kretto/web"
)

const (
	// shutdownWaitTimeout is how long the background goroutines are awaited
	shutdownWaitTimeout = 10 * time.Second
)

func main() {
	exitCode := 0

	defer func() {
		if r := recover(); r != nil {
			if logger := log.GetBootstrapLogger(); logger != nil {
				logger.Errorf("FATAL PANIC: %v", r)
				logger.Errorf("Stack trace: %s", debug.Stack())
				logger.Sync()

			} else {
				fmt.Fprintf(os.Stderr, "FATAL PANIC: %v", r)
				fmt.Fprintf(os.Stderr, "Stack trace:\n%s", debug.Stack())
			}
		}

		if logger := log.GetBootstrapLogger(); logger != nil {
			logger.Sync()
		}

		os.Exit(exitCode)
	}()

	// Start the application
	if err := run(); err != nil {
		exitCode = 1
		if logger := log.GetBootstrapLogger(); logger != nil {
			logger.Errorf("Application failed: %v", err)
		} else {
			fmt.Printf("Application failed: %v\n", err)
		}
	}
}

func run() error {
	system.ApplyGoMemoryLimit()

	var err error
	if err = conf.InitConfig(); err != nil {
		return fmt.Errorf("config init: %w", err)
	}

	// Initialize the file manager
	fm := files.NewFileManager()
	defer fm.CloseAll()

	logMgr, err := log.NewLoggerManager(&conf.Config.Log, fm)
	if err != nil {
		return fmt.Errorf("logger init: %w", err)
	}
	defer logMgr.Sync()

	logger := logMgr.Logger()
	logger.Infof("Starting the application... release: %s, build time: %s, commit: %s, build tag: %s", version.Release, version.BuildTime, version.Commit, version.BuildTag)

	// Initialize the controller-runtime logger as early as possible. Otherwise, 30 seconds after
	// startup controller-runtime prints "[controller-runtime] log.SetLogger(...) was never
	// called" and stops logging.
	ctrl.SetLogger(log.InitControllerLogger(logger))

	// Create the root context
	ctx, cancel := system.InitGlobalContext()
	defer cancel()

	// Initialize the health manager
	health.InitHealthManager()

	// Start the signal handling in its own goroutine
	go system.CatchSignal(ctx, cancel, logMgr.Logger())

	// Initialize the observability components
	metricsManager := observability.NewMetricsManager()

	obsManager := observability.NewObservabilityManager(logMgr.Logger())
	if err := obsManager.Start(ctx, fm, logMgr, metricsManager); err != nil {
		return fmt.Errorf("observability start: %w", err)
	}

	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := obsManager.Shutdown(shutdownCtx); err != nil {
			logger.ErrorwCtx(shutdownCtx, "", "Observability shutdown failed", "error", err)
		}
	}()

	eventHub := hub.NewHub(logMgr.Logger(), metricsManager)

	// Set up the Kubernetes manager
	mgr, err := manager.SetupManager(ctx, manager.SetupOptions{
		HealthPort:            ":" + conf.Config.Kubernetes.HealthProbePort,
		ReadinessEndpointName: conf.Config.Kubernetes.ReadinessEndpointName,
		LivenessEndpointName:  conf.Config.Kubernetes.LivenessEndpointName,
		MetricsBindAddress:    "0",
		Metrics:               metricsManager,
		Passive:               conf.Config.Kubernetes.PassiveMode,
		LeaderElection:        conf.Config.Kubernetes.LeaderElection,
		LeaderElectionID:      conf.Config.Kubernetes.LeaderElectionID,
		EventHub:              eventHub,
	}, obsManager.GetTracingService(), logMgr)
	if err != nil {
		return fmt.Errorf("setup manager: %w", err)
	}

	logger.Infow("Kubernetes manager configured", "passive", conf.Config.Kubernetes.PassiveMode, "leader_election", conf.Config.Kubernetes.LeaderElection, "leader_election_id", conf.Config.Kubernetes.LeaderElectionID, "namespace", conf.Config.Kubernetes.Namespace)

	if conf.Config.Kubernetes.PassiveMode {
		logger.Infoln("Passive mode: running only health and webhook server")

		if err := mgr.Start(ctx); err != nil {
			return fmt.Errorf("controller manager: %w", err)
		}

		return nil
	}

	k8sClient := mgr.ClientSet

	// Secret metrics: one set per process
	secretMetrics := metricsManager.SecretMetrics()

	// Initialize the certificate manager
	certificateManager := certificates.NewCertificateManager(ctx, k8sClient, logMgr.Logger(), certificates.WithSecretMetrics(secretMetrics))
	defer certificateManager.Shutdown()

	mgr.Controllers.Action.CertificateManager = certificateManager
	mgr.Controllers.ActionExecution.CertificateManager = certificateManager

	// Initialize the webhook manager
	webhookManager := webhookcontroller.NewWebhookConfigManager(k8sClient, certificateManager, logMgr.Logger())

	// Register the webhooks for controller-runtime
	manager.RegisterWebhooks(webhookManager.WebhookRegistry, logMgr.Logger())

	authManager := auth.NewAuthManager(ctx, k8sClient, logMgr.Logger(), secretMetrics)

	secretRegistry := secrets.NewRegistry[*secrets.Data](k8sClient, conf.Config.Kubernetes.Namespace, secrets.DecodeData, logMgr.Logger().WithComponent("secret_registry"), secrets.WithMetrics(secrets.ComponentWebhookDelivery, secretMetrics))

	mgr.Controllers.Action.SecretRegistry = secretRegistry
	mgr.Controllers.ActionExecution.SecretRegistry = secretRegistry

	leaderStart := func(runCtx context.Context) error {
		logger.Infoln("Waiting for manager cache to sync")

		if !mgr.GetCache().WaitForCacheSync(runCtx) {
			logger.Infoln("Manager cache sync interrupred by shutdown")

			return nil
		}
		logger.Infoln("Manager cache synced successfully")

		if err := webhookManager.WaitForWebhookServerReady(runCtx); err != nil {
			if runCtx.Err() != nil {
				return nil
			}

			return fmt.Errorf("controller manager not ready: %w", err)
		}

		// Initialize the dispatcher
		leaderDispatcher, err := dispatcher.NewDispatcher(runCtx, k8sClient, certificateManager, webhookManager, obsManager, metricsManager, mgr, authManager, secretRegistry, logMgr)
		if err != nil {
			return fmt.Errorf("dispatcher create: %w", err)
		}

		// Initialize the metrics
		collectors := leaderDispatcher.InitializeMetricsCollectors(runCtx, logMgr)

		// Set up the event hub
		leaderDispatcher.SetupEventHub(runCtx, collectors)

		// Start the dispatcher
		if err := leaderDispatcher.Run(runCtx); err != nil {
			if runCtx.Err() != nil {
				return nil
			}

			return fmt.Errorf("dispatcher run: %w", err)
		}
		logger.Infoln("Dispatcher started successfully")

		// Start the web server once the dispatcher is ready
		webServer := web.NewWebServer(runCtx, obsManager.GetTracingService(), metricsManager, leaderDispatcher, authManager, logMgr.Logger())
		if err := webServer.Start(runCtx); err != nil {
			if runCtx.Err() != nil {
				return nil
			}

			return fmt.Errorf("web server: %w", err)
		}

		return nil
	}

	if err := mgr.Add(lifecycle.LeaderRunnable{StartFunc: leaderStart}); err != nil {
		return fmt.Errorf("add leader runnable: %w", err)
	}

	logger.Infoln("Starting Kubernetes controller manager")

	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("controller manager: %w", err)
	}

	logger.Infoln("All processes completed successfully")
	waitForRemainingGoroutines(logger, shutdownWaitTimeout)

	return nil
}

func waitForRemainingGoroutines(logger log.Logger, timeout time.Duration) {
	done := make(chan struct{})

	go func() {
		system.GetWaitGroup().Wait()
		close(done)
	}()

	select {
	case <-done:
		logger.Infow("All background goroutines finished")

	case <-time.After(timeout):
		logger.WarnwCtx(context.Background(), "", "Timed out waiting for background goroutines")
	}
}
