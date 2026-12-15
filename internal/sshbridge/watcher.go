package sshbridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const defaultWatchDebounce = 300 * time.Millisecond

// WatcherOptions configures host filesystem watching for Host SSH Bridge.
type WatcherOptions struct {
	HostConfigPath string
	KeysDir        string
	Debounce       time.Duration
	OnChange       func(ctx context.Context)
}

// Watcher monitors host SSH config (including recursively included files) and
// the dedicated Cage SSH keys directory, invoking OnChange after debouncing.
type Watcher struct {
	hostConfigPath string
	keysDir        string
	debounce       time.Duration
	onChange       func(ctx context.Context)

	fsw    *fsnotify.Watcher
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu           sync.Mutex
	watchedDirs  map[string]bool
	targetDirs   map[string]bool
	ancestorDirs map[string][]string // ancestor dir -> expected child paths along path to missing target
	closeOnce    sync.Once
	closeErr     error
}

// NewWatcher starts an fsnotify watcher for host SSH config and keys directory.
// Missing directories are handled gracefully by watching their nearest existing
// ancestor until the target directories are created.
func NewWatcher(opts WatcherOptions) (*Watcher, error) {
	hostCfg := strings.TrimSpace(opts.HostConfigPath)
	if hostCfg == "" {
		hostCfg = DefaultHostConfigPath()
	}
	if hostCfg != "" {
		if abs, err := filepath.Abs(hostCfg); err == nil {
			hostCfg = abs
		}
	}
	keysDir := strings.TrimSpace(opts.KeysDir)
	if keysDir != "" {
		if abs, err := filepath.Abs(keysDir); err == nil {
			keysDir = abs
		}
	}
	debounce := opts.Debounce
	if debounce <= 0 {
		debounce = defaultWatchDebounce
	}

	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	w := &Watcher{
		hostConfigPath: hostCfg,
		keysDir:        keysDir,
		debounce:       debounce,
		onChange:       opts.OnChange,
		fsw:            fsw,
		ctx:            ctx,
		cancel:         cancel,
		done:           make(chan struct{}),
		watchedDirs:    map[string]bool{},
		targetDirs:     map[string]bool{},
		ancestorDirs:   map[string][]string{},
	}

	w.refreshWatches()
	go w.loop()
	return w, nil
}

// Close stops watching and waits for the background loop and any active callback to exit.
func (w *Watcher) Close() error {
	if w == nil {
		return nil
	}
	w.closeOnce.Do(func() {
		w.cancel()
		w.closeErr = w.fsw.Close()
		<-w.done
	})
	return w.closeErr
}

func (w *Watcher) desiredTargetDirs() []string {
	seen := map[string]bool{}
	var out []string
	add := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "" || dir == "." || seen[dir] {
			return
		}
		seen[dir] = true
		out = append(out, dir)
	}
	if w.hostConfigPath != "" {
		add(filepath.Dir(w.hostConfigPath))
		if parsed, err := ParseHostConfig(w.hostConfigPath); err == nil && parsed != nil {
			for _, inc := range parsed.IncludedFiles {
				add(filepath.Dir(inc))
			}
		}
	}
	if w.keysDir != "" {
		add(w.keysDir)
	}
	return out
}

func (w *Watcher) refreshWatches() {
	targets := w.desiredTargetDirs()
	nextTargets := map[string]bool{}
	nextAncestors := map[string][]string{}
	nextWatch := map[string]bool{}

	for _, target := range targets {
		nextTargets[target] = true
		if isExistingDir(target) {
			nextWatch[target] = true
			continue
		}
		// Target directory does not exist yet: watch its nearest existing ancestor
		// and remember the immediate missing child segment to avoid spurious triggers.
		cur := target
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			if isExistingDir(parent) {
				nextWatch[parent] = true
				nextAncestors[parent] = append(nextAncestors[parent], cur)
				break
			}
			cur = parent
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	for dir := range w.watchedDirs {
		if !nextWatch[dir] {
			_ = w.fsw.Remove(dir)
			delete(w.watchedDirs, dir)
		}
	}
	for dir := range nextWatch {
		if !w.watchedDirs[dir] {
			if err := w.fsw.Add(dir); err == nil {
				w.watchedDirs[dir] = true
			}
		}
	}
	w.targetDirs = nextTargets
	w.ancestorDirs = nextAncestors
}

func (w *Watcher) shouldTrigger(ev fsnotify.Event) (trigger bool, refreshNow bool) {
	const relevantOps = fsnotify.Create | fsnotify.Write | fsnotify.Remove | fsnotify.Rename
	if ev.Op&relevantOps == 0 {
		return false, false
	}
	name := filepath.Clean(ev.Name)
	parent := filepath.Dir(name)

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.targetDirs[parent] || w.targetDirs[name] {
		return true, ev.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) != 0
	}
	for _, expectedChild := range w.ancestorDirs[parent] {
		if name == expectedChild {
			return true, true
		}
	}
	return false, false
}

func (w *Watcher) loop() {
	defer close(w.done)

	var timer *time.Timer
	var timerCh <-chan time.Time
	resetTimer := func() {
		if timer == nil {
			timer = time.NewTimer(w.debounce)
			timerCh = timer.C
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(w.debounce)
		timerCh = timer.C
	}
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}
	}
	defer stopTimer()

	for {
		select {
		case <-w.ctx.Done():
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			trigger, refreshNow := w.shouldTrigger(ev)
			if refreshNow {
				w.refreshWatches()
			}
			if trigger {
				resetTimer()
			}
		case _, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
		case <-timerCh:
			timerCh = nil
			w.refreshWatches()
			if w.onChange != nil && w.ctx.Err() == nil {
				w.onChange(w.ctx)
			}
		}
	}
}

func isExistingDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
