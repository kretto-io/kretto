package observability

import (
	"context"
	"runtime"
	"slices"
	"time"

	"github.com/grafana/pyroscope-go"
	"go.uber.org/zap"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/version"
)

const observabilityProfilingComponentName = "observability_profiling_component"

var (
	ProfileTypeMapping = map[string]pyroscope.ProfileType{
		"cpu":            pyroscope.ProfileCPU,
		"alloc_objects":  pyroscope.ProfileAllocObjects,
		"alloc_space":    pyroscope.ProfileAllocSpace,
		"inuse_objects":  pyroscope.ProfileInuseObjects,
		"inuse_space":    pyroscope.ProfileInuseSpace,
		"goroutines":     pyroscope.ProfileGoroutines,
		"mutex_count":    pyroscope.ProfileMutexCount,
		"mutex_duration": pyroscope.ProfileMutexDuration,
		"block_count":    pyroscope.ProfileBlockCount,
		"block_duration": pyroscope.ProfileBlockDuration,
	}

	sortedProfileTypeNames = []string{
		"cpu",
		"alloc_objects",
		"alloc_space",
		"inuse_objects",
		"inuse_space",
		"goroutines",
		"mutex_count",
		"mutex_duration",
		"block_count",
		"block_duration",
	}
)

func NewPyroscopeMonitor(ctx context.Context, logger log.Logger) (*pyroscope.Profiler, error) {
	logger = logger.WithComponent(observabilityProfilingComponentName)

	if conf.Config.Pyroscope.UploadRate < 5*time.Second {
		logger.WarnfCtx(ctx, "", "UploadRate %s is very low, may cause high server load", conf.Config.Pyroscope.UploadRate)
	}

	tags := make(map[string]string)
	tags["namespace"] = conf.Config.Kubernetes.Namespace
	tags["version"] = version.Release

	profileTypes := PrepareProfileTypes(ctx, logger)
	if slices.Contains(profileTypes, pyroscope.ProfileMutexCount) || slices.Contains(profileTypes, pyroscope.ProfileMutexDuration) {
		runtime.SetMutexProfileFraction(conf.Config.Pyroscope.MutexProfileFraction)
	}

	if slices.Contains(profileTypes, pyroscope.ProfileBlockCount) || slices.Contains(profileTypes, pyroscope.ProfileBlockDuration) {
		runtime.SetBlockProfileRate(conf.Config.Pyroscope.BlockProfileRate)
	}

	// Pyroscope only calls Infof/Debugf/Errorf, which in LoggerWrapper ignore the component
	// field (it is added by the *Ctx methods only). That is why Pyroscope gets its own zap
	// logger with the component already set.
	pyroscopeLogger := logger.ZapLogger().With(zap.String("component", observabilityProfilingComponentName)).Sugar()

	pyroscopeConfig := pyroscope.Config{
		ApplicationName:   version.ProductName,
		ServerAddress:     conf.Config.Pyroscope.ServerAddress,
		BasicAuthUser:     conf.Config.Pyroscope.BasicAuthUser,
		BasicAuthPassword: string(conf.Config.Pyroscope.BasicAuthPassword),
		TenantID:          conf.Config.Pyroscope.TenantID,
		Logger:            pyroscopeLogger,
		Tags:              tags,
		ProfileTypes:      profileTypes,
		DisableGCRuns:     conf.Config.Pyroscope.DisableGCRuns,
		UploadRate:        conf.Config.Pyroscope.UploadRate,
	}

	return pyroscope.Start(pyroscopeConfig)
}

func PrepareProfileTypes(ctx context.Context, logger log.Logger) []pyroscope.ProfileType {
	var profileTypes []pyroscope.ProfileType
	var profileNames []string

	switch conf.Config.Pyroscope.ProfTypes {
	case "all":
		for _, name := range sortedProfileTypeNames {
			profileTypes = append(profileTypes, ProfileTypeMapping[name])
		}
		profileNames = append(profileNames, sortedProfileTypeNames...)

		logger.InfowCtx(ctx, "", "Use for Pyroscope all profile types")

	case "":
		profileTypes = pyroscope.DefaultProfileTypes
		for _, value := range profileTypes {
			profileNames = append(profileNames, string(value))
		}

		logger.InfowCtx(ctx, "", "Use for Pyroscope default profile types")

	default:
		for _, name := range conf.Config.Pyroscope.ProfileTypes {
			if profile, ok := ProfileTypeMapping[name]; ok {
				profileTypes = append(profileTypes, profile)
				profileNames = append(profileNames, name)
			}
		}
	}

	conf.Config.Pyroscope.ProfileTypes = profileNames

	return profileTypes
}
