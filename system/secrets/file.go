package secrets

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kretto-io/kretto/log"
	"github.com/kretto-io/kretto/system/files"
	"github.com/kretto-io/kretto/system/hotvalue"
)

// FileProvider holds a typed Secret snapshot assembled from a directory of files.
//
// The layout is "one file = one key", the same as with a Secret mounted into a pod
// (/etc/kretto-auth/{username,password-hash,bearer-token}) or rendered by the Secrets Store CSI
// Driver. That is why Decoder[T] is shared with Provider: the directory is assembled into a
// *corev1.Secret and handed to the same decoder, so no second parsing format appears.
//
// The provider does not implement Subscriber: changes come from system/files.Watcher (mtime
// plus file sizes), not from a Kubernetes watch. The fail-safe policy is the same as with
// Provider: an invalid snapshot never overwrites the last valid one
type FileProvider[T any] struct {
	value *hotvalue.Value[T]

	fpMu sync.RWMutex

	dir      string
	interval time.Duration

	decode   Decoder[T]
	settings providerSettings

	logger log.Logger

	lastFingerPrint []files.Fingerprint
}

// NewFileProvider creates a snapshot provider over the directory dir
func NewFileProvider[T any](dir string, decode Decoder[T], logger log.Logger, interval time.Duration, opts ...ProviderOption) *FileProvider[T] {
	if interval <= 0 {
		interval = files.DefaultWatchInterval
	}

	p := &FileProvider[T]{
		value:    hotvalue.NewEmpty[T](),
		dir:      dir,
		interval: interval,
		decode:   decode,
		logger:   logger,
	}

	for _, opt := range opts {
		opt(&p.settings)
	}

	if p.settings.metrics != nil {
		p.settings.metrics.RegisterState(p.settings.component, p.isLoaded)
	}

	return p
}

// Init performs the initial snapshot load (fail-fast: the error goes to the caller)
func (p *FileProvider[T]) Init(ctx context.Context) error {
	return p.Reload(ctx)
}

// Get returns the current snapshot and whether it is loaded
func (p *FileProvider[T]) Get() (T, bool) {
	return p.value.Get()
}

// OnChange registers a change listener: with a snapshot present it is called right away
func (p *FileProvider[T]) OnChange(fn func(T)) {
	p.value.OnChange(fn)
}

func (p *FileProvider[T]) Reload(ctx context.Context) error {
	if p.decode == nil {
		return fmt.Errorf("credentials dir %s: decoder is not set", p.dir)
	}

	// The key list is computed once: it serves both the fingerprint and the file reads
	keys, err := p.keyPaths()
	if err != nil {
		p.reportReload(ReloadFailed)
		p.logger.WarnwCtx(ctx, "", "Failed to read credentials dir, keeping last known value", "dir", p.dir, "error", err)

		return err
	}

	fingerprint, ferr := files.FingerprintsOf(keys...)
	if ferr != nil {
		p.logger.DebugwCtx(ctx, "", "Failed to fingerprint credentials dir", "dir", p.dir, "error", ferr)
	}

	secret, err := p.load(keys)
	if err != nil {
		p.reportReload(ReloadFailed)
		p.logger.WarnwCtx(ctx, "", "Failed to read credentials dir, keeping last known value", "dir", p.dir, "error", err)

		return err
	}

	value, err := p.decode(secret)
	if err != nil {
		p.reportReload(ReloadFailed)
		p.logger.ErrorwCtx(ctx, "", "Invalid credentials snapshot, keeping last known value", "dir", p.dir, "error", err)

		return err
	}

	p.store(value)
	p.setFingerPrint(fingerprint)

	p.logger.InfowCtx(ctx, "", "Credentials reloaded from files", "dir", p.dir, "keys", len(secret.Data))

	return nil
}

// Run re-reads the snapshot when the directory files change, until the context is cancelled
func (p *FileProvider[T]) Run(ctx context.Context) {
	if p.dir == "" {
		return
	}

	files.NewPoller(p.keyPaths, p.fingerprintSnapshot(), p.interval, func() error {
		return p.Reload(ctx)
	}, func(err error) {
		p.logger.WarnwCtx(ctx, "", "Failed to stat credentials dir", "dir", p.dir, "error", err)
	}).Run(ctx)
}

// keyPaths lists the key files of the directory
func (p *FileProvider[T]) keyPaths() ([]string, error) {
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		return nil, fmt.Errorf("failed to read credentials dir %s: %w", p.dir, err)
	}

	paths := make([]string, 0, len(entries))

	for _, entry := range entries {
		if serviceEntry(entry.Name()) || entry.IsDir() {
			continue
		}

		path := filepath.Join(p.dir, entry.Name())

		if entry.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil {
				return nil, fmt.Errorf("failed to stat %s: %w", entry.Name(), err)
			}

			if info.IsDir() {
				continue
			}
		}

		paths = append(paths, path)
	}

	sort.Strings(paths)

	return paths, nil
}

// setFingerprint remembers the fingerprint of the last applied snapshot
func (p *FileProvider[T]) setFingerPrint(fingerprint []files.Fingerprint) {
	p.fpMu.Lock()
	p.lastFingerPrint = fingerprint
	p.fpMu.Unlock()
}

// fingerprintSnapshot returns the fingerprint of the last successful snapshot
func (p *FileProvider[T]) fingerprintSnapshot() []files.Fingerprint {
	p.fpMu.RLock()
	defer p.fpMu.RUnlock()

	if len(p.lastFingerPrint) == 0 {
		return nil
	}

	snapshot := make([]files.Fingerprint, len(p.lastFingerPrint))
	copy(snapshot, p.lastFingerPrint)

	return snapshot
}

// load assembles a Secret from the key files: "one file = one key"
func (p *FileProvider[T]) load(keys []string) (*corev1.Secret, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("no credential files in %s", p.dir)
	}

	data := make(map[string][]byte, len(keys))

	for _, path := range keys {
		value, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("failed to read %s: %w", filepath.Base(path), err)
		}

		data[filepath.Base(path)] = trimTrailingNewline(value)
	}

	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: filepath.Base(p.dir)},
		Data:       data,
	}, nil
}

func (p *FileProvider[T]) isLoaded() bool {
	return p.value.Loaded()
}

// reportReload records the snapshot apply result
func (p *FileProvider[T]) reportReload(result ReloadResult) {
	if p.settings.metrics == nil {
		return
	}

	p.settings.metrics.Reload(p.settings.component, "file:"+filepath.Base(p.dir), result)
}

func (p *FileProvider[T]) store(value T) {
	p.value.Store(value)
}

// trimTrailingNewline drops one trailing \n or \r\n
func trimTrailingNewline(value []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(value, []byte("\n")), []byte("\r"))
}

// serviceEntry reports whether a directory entry is a service one
func serviceEntry(name string) bool {
	return strings.HasPrefix(name, "..")
}
