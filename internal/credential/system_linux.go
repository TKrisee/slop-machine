package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/godbus/dbus/v5"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// NewSystem is the Secret Service, or a file on a computer that has none.
func NewSystem() Backend { return secretService{} }

type secretService struct{ system }

// In is the store of the installation with this data folder.
func (s secretService) In(folder string) Backend {
	return &orFile{Backend: s.system, path: filepath.Join(folder, "secrets.json"), offered: offered}
}

// orFile keeps the values in a file of the app's own where the system has no
// credential store at all, such as on a computer without a desktop. The first
// value decides the place for good, because a store can come later, also a few
// seconds after the app: the file has null when the system's has the values. A
// store that is only locked, or refuses, is no reason for a file.
type orFile struct {
	Backend
	path    string
	offered func(context.Context) bool
	mu      sync.Mutex
}

// file runs use on what is in the file. It reports false when the system's
// store counts.
func (o *orFile) file(ctx context.Context, use func(items map[string][]byte) error) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	items := map[string][]byte{}
	data, err := os.ReadFile(o.path)
	if errors.Is(err, fs.ErrNotExist) {
		if o.offered(ctx) {
			return false, ctx.Err()
		}
		err = ctx.Err()
	} else if err == nil {
		err = json.Unmarshal(data, &items)
	}
	if err != nil {
		return true, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if items == nil {
		return false, nil
	}
	return true, use(items)
}

func (o *orFile) Get(ctx context.Context, account string) (value []byte, err error) {
	here, err := o.file(ctx, func(items map[string][]byte) error {
		var ok bool
		if value, ok = items[account]; !ok {
			return ErrNotFound
		}
		return nil
	})
	if here || err != nil {
		return value, err
	}
	return o.stay(o.Backend.Get(ctx, account))
}

// stay notes that the values are in the system's store, once it has one.
func (o *orFile) stay(value []byte, err error) ([]byte, error) {
	if _, none := os.Stat(o.path); err == nil && none != nil {
		err = o.save(nil)
	}
	return value, err
}

func (o *orFile) Put(ctx context.Context, account string, data []byte) error {
	here, err := o.file(ctx, func(items map[string][]byte) error {
		items[account] = data
		return o.save(items)
	})
	if here || err != nil {
		return err
	}
	_, err = o.stay(nil, o.Backend.Put(ctx, account, data))
	return err
}

func (o *orFile) Delete(ctx context.Context, account string) error {
	here, err := o.file(ctx, func(items map[string][]byte) error {
		if _, ok := items[account]; !ok {
			return ErrNotFound
		}
		delete(items, account)
		return o.save(items)
	})
	if here || err != nil {
		return err
	}
	return o.Backend.Delete(ctx, account)
}

func (o *orFile) save(items map[string][]byte) error {
	data, err := json.Marshal(items)
	if err == nil {
		err = platform.Replace(o.path, data)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return nil
}

// offered reports whether the system has a Secret Service: one that runs, or
// that starts when it is asked. When that can't be found out it counts as one,
// so that no value is looked for in the wrong place.
func offered(ctx context.Context) bool {
	bus, err := dbus.SessionBusPrivateNoAutoStartup(dbus.WithContext(ctx))
	if err != nil {
		return os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" // set, but nothing answers there
	}
	defer bus.Close()
	if bus.Auth(nil) != nil || bus.Hello() != nil {
		return true
	}
	for _, list := range []string{"ListNames", "ListActivatableNames"} {
		var names []string
		if err := bus.BusObject().CallWithContext(ctx, "org.freedesktop.DBus."+list, 0).Store(&names); err != nil || slices.Contains(names, "org.freedesktop.secrets") {
			return true
		}
	}
	return false
}
