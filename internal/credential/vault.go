// Package credential keeps MCP secrets and sign-ins in the system's
// credential store, each under a fixed name.
package credential

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"sync"
)

var (
	ErrNotFound    = errors.New("credential not found")
	ErrUnavailable = errors.New("system credential store is unavailable")
)

// Backend is a credential store: the system's (NewSystem), or a test's. It
// fails with ErrNotFound, ErrUnavailable or the context's error.
type Backend interface {
	Get(ctx context.Context, account string) ([]byte, error)
	Put(ctx context.Context, account string, data []byte) error
	Delete(ctx context.Context, account string) error
}

// pieceSize is within every system store's limit for one value (Windows
// allows 2,560 bytes).
const pieceSize = 2048

// Vault stores each value as base64 in numbered pieces, under accounts
// scoped to one app data directory.
type Vault struct {
	backend Backend
	scope   string
	mu      sync.Mutex
	// cache holds what this session saved or loaded, so the store is asked
	// once per value.
	cache map[string][]byte
}

// New scopes credential accounts to the canonical app data directory.
func New(backend Backend, profile string) *Vault {
	if apart, ok := backend.(interface{ In(folder string) Backend }); ok {
		backend = apart.In(profile)
	}
	sum := sha256.Sum256([]byte(profile))
	return &Vault{backend: backend, scope: hex.EncodeToString(sum[:]), cache: map[string][]byte{}}
}

// Save overwrites the value under name.
func (v *Vault) Save(ctx context.Context, name string, data []byte) error {
	if v == nil {
		return ErrUnavailable
	}
	if err := v.write(ctx, name, data); err != nil {
		return err
	}
	v.remember(name, data)
	return v.removeFormer(ctx, name)
}

func (v *Vault) write(ctx context.Context, name string, data []byte) error {
	n := 0
	for piece := range slices.Chunk(base64.RawStdEncoding.AppendEncode(nil, data), pieceSize) {
		if err := v.backend.Put(ctx, v.account(name, n), piece); err != nil {
			return err
		}
		n++
	}
	return v.removeFrom(ctx, name, n) // of a longer value before
}

func (v *Vault) Load(ctx context.Context, name string) ([]byte, error) {
	if v == nil {
		return nil, ErrUnavailable
	}
	v.mu.Lock()
	cached, ok := v.cache[name]
	v.mu.Unlock()
	if ok {
		return bytes.Clone(cached), nil
	}
	var text []byte
	for n := 0; ; n++ {
		piece, err := v.backend.Get(ctx, v.account(name, n))
		if errors.Is(err, ErrNotFound) && n > 0 {
			break
		}
		if err != nil {
			return nil, err
		}
		text = append(text, piece...)
	}
	data, err := base64.RawStdEncoding.AppendDecode(nil, text)
	if err != nil {
		return nil, ErrUnavailable
	}
	v.remember(name, data)
	return data, nil
}

// Remove deletes the value under name, if there is one.
func (v *Vault) Remove(ctx context.Context, name string) error {
	if v == nil {
		return ErrUnavailable
	}
	v.mu.Lock()
	delete(v.cache, name)
	v.mu.Unlock()
	return errors.Join(v.removeFrom(ctx, name, 0), v.removeFormer(ctx, name))
}

// TakeOver moves the value under name from where an earlier version of the app
// kept it, if there is one. An interrupted move starts over: the old value goes
// only once the new one has been read back.
func (v *Vault) TakeOver(ctx context.Context, name string) error {
	if v == nil {
		return ErrUnavailable
	}
	former := v.former()
	if former == nil {
		return nil
	}
	data, err := former.Load(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := v.write(ctx, name, data); err != nil {
		return err
	}
	if saved, err := v.on(v.backend).Load(ctx, name); err != nil || !bytes.Equal(saved, data) {
		return cmp.Or(err, ErrUnavailable)
	}
	return v.removeFormer(context.WithoutCancel(ctx), name)
}

// on is a vault of the same data folder on backend that has loaded nothing.
func (v *Vault) on(backend Backend) *Vault {
	return &Vault{backend: backend, scope: v.scope, cache: map[string][]byte{}}
}

// former is where an earlier version of the app kept the values, or nil.
func (v *Vault) former() *Vault {
	if moved, ok := v.backend.(interface{ Former() Backend }); ok {
		return v.on(moved.Former())
	}
	return nil
}

// removeFormer deletes what an earlier version kept under name, so a value
// that was saved or removed since doesn't come back.
func (v *Vault) removeFormer(ctx context.Context, name string) error {
	if former := v.former(); former != nil {
		return former.removeFrom(ctx, name, 0)
	}
	return nil
}

func (v *Vault) removeFrom(ctx context.Context, name string, n int) error {
	for ; ; n++ {
		if err := v.backend.Delete(ctx, v.account(name, n)); errors.Is(err, ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

func (v *Vault) remember(name string, data []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.cache[name] = bytes.Clone(data)
}

func (v *Vault) account(name string, n int) string {
	return v.scope + "." + name + "." + strconv.Itoa(n)
}
