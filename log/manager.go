package log

import (
	"fmt"
	"os"
	"path/filepath"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	conf "github.com/kretto-io/kretto/config"
	"github.com/kretto-io/kretto/system/files"
)

// Manager owns the logger lifecycle
type Manager struct {
	logger      *LoggerWrapper
	atomicLevel zap.AtomicLevel
	fileManager *files.Manager
}

// NewLoggerManager creates the logger from the configuration
func NewLoggerManager(cfg *conf.LogConfiguration, fm *files.Manager) (*Manager, error) {
	if cfg == nil {
		return nil, fmt.Errorf("log configuration is nil")
	}

	var outputPaths []string = []string{"stderr"}

	encoderCfg := zap.NewProductionEncoderConfig()
	encoderCfg.TimeKey = "timestamp"
	encoderCfg.EncodeTime = zapcore.ISO8601TimeEncoder
	encoderCfg.EncodeLevel = traceLevelEncoder

	// When a log file path is set, create it through fm
	if path := cfg.Path; path != "" {
		logPath, err := prepareLogPathWithFileManager(fm, path)
		if err != nil {
			if bl := GetBootstrapLogger(); bl != nil {
				bl.Errorw("Failed to prepare log file", "path", path, "error", err)
			}
		} else {
			outputPaths = append(outputPaths, logPath)
		}
	}

	atomicLevel := zap.NewAtomicLevelAt(parseLogLevel(cfg.Level))

	config := zap.Config{
		Level:             atomicLevel,
		Development:       false,
		DisableCaller:     true,
		DisableStacktrace: false,
		Sampling:          nil,
		Encoding:          cfg.Encoding,
		EncoderConfig:     encoderCfg,
		OutputPaths:       outputPaths,
	}

	zapLogger, err := config.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to build zap logger: %w", err)
	}

	return &Manager{
		logger: &LoggerWrapper{
			SugaredLogger: zapLogger.Sugar(),
			atomicLevel:   &atomicLevel,
		},
		atomicLevel: atomicLevel,
		fileManager: fm,
	}, nil
}

// Logger returns the root logger
func (m *Manager) Logger() *LoggerWrapper {
	return m.logger
}

// NamedLogger returns a named logger
func (m *Manager) NamedLogger(name string) *LoggerWrapper {
	return &LoggerWrapper{
		SugaredLogger: m.logger.SugaredLogger,
		atomicLevel:   &m.atomicLevel,
		component:     name,
	}
}

// Sync flushes the buffers.
func (m *Manager) Sync() error {
	return m.logger.Sync()
}

// prepareLogPathWithFM readies the log file through the FileManager
func prepareLogPathWithFileManager(fm *files.Manager, path string) (string, error) {
	var typeData string

	if conf.IsDirectory(path) {
		typeData = filepath.Base(os.Args[0])
	}

	file, err := fm.CreateLogFile(path, typeData)
	if err != nil {
		return "", fmt.Errorf("failed to create log file: %w", err)
	}

	return file.Name(), nil
}

// NewManagerFromLogger creates a Manager from a ready LoggerWrapper.
func NewManagerFromLogger(logger *LoggerWrapper) *Manager {
	var level zap.AtomicLevel
	if logger != nil && logger.atomicLevel != nil {
		level = *logger.atomicLevel
	} else {
		level = zap.NewAtomicLevelAt(zapcore.ErrorLevel)
	}

	return &Manager{
		logger:      logger,
		atomicLevel: level,
	}
}
