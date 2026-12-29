package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const GB uint64 = 1_000_000_000

type Config struct {
	Executable, DataDirectory string
	ManageLogin               bool
	AgentRuns                 bool // the login entry starts the app the same way
}

type Runtime struct {
	cfg                   Config
	mu                    sync.Mutex
	active, awake, closed bool
	sleepAgain            func() // ends what keeps the computer awake, or nil
	loginMu               sync.Mutex
	loginFails            bool
}

func New(config Config) *Runtime {
	return &Runtime{cfg: config}
}

func (r *Runtime) WorkActivity(active bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active = active
	r.updateSleepLocked()
}

func (r *Runtime) KeepAwake(enabled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.awake = enabled
	r.updateSleepLocked()
}

func (r *Runtime) updateSleepLocked() {
	needed := r.awake && r.active && !r.closed
	if needed && r.sleepAgain == nil {
		r.sleepAgain, _ = holdAwake()
	} else if !needed && r.sleepAgain != nil {
		r.sleepAgain()
		r.sleepAgain = nil
	}
}

func (r *Runtime) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.updateSleepLocked()
}

type DiskUsage struct {
	Capacity, Free, Floor uint64
}

func Disk(path string) (DiskUsage, error) {
	if !filepath.IsAbs(path) {
		return DiskUsage{}, errors.New("storage admission requires an absolute path")
	}
	probe := path
	for {
		_, err := os.Stat(probe)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(probe) == probe {
			return DiskUsage{}, err
		}
		probe = filepath.Dir(probe)
	}
	capacity, free, err := diskBytes(probe)
	if err != nil {
		return DiskUsage{}, err
	}
	return DiskUsage{Capacity: capacity, Free: free, Floor: automaticFloor(capacity)}, nil
}

// automaticFloor is 20 GB, or a tenth of a large disk, but never more than a
// fifth: a small computer with a card of 32 GB would soon get no work.
func automaticFloor(capacity uint64) uint64 { return min(max(20*GB, capacity/10), capacity/5) }

// WithFreeFloor applies the operator's explicit floor to this volume.
func (d DiskUsage) WithFreeFloor(gigabytes *int) DiskUsage {
	if gigabytes != nil {
		d.Floor = uint64(*gigabytes) * GB
	}
	return d
}

type LowDiskError struct{ Free, Floor uint64 }

func (e *LowDiskError) Error() string {
	return fmt.Sprintf("low disk space: %.1f GB free, %.1f GB required", float64(e.Free)/float64(GB), float64(e.Floor)/float64(GB))
}

func (r *Runtime) AdmitWork(path string, floor *int) error {
	usage, err := Disk(path)
	if err != nil {
		return fmt.Errorf("cannot verify free space before starting work: %w", err)
	}
	usage = usage.WithFreeFloor(floor)
	if usage.Free < usage.Floor {
		return &LowDiskError{Free: usage.Free, Floor: usage.Floor}
	}
	return nil
}

// SetLoginPreference adds or removes the login entry and returns the
// system's error when it refuses the change.
func (r *Runtime) SetLoginPreference(enabled bool) error {
	if !r.cfg.ManageLogin {
		return nil
	}
	r.loginMu.Lock()
	defer r.loginMu.Unlock()
	err := setLogin(r.cfg, enabled)
	r.loginFails = enabled && err != nil
	return err
}

// LoginFails reports whether the app should start by itself but can't here.
func (r *Runtime) LoginFails() bool {
	r.loginMu.Lock()
	defer r.loginMu.Unlock()
	return r.loginFails
}
