package credential

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// refusing is a store that is there but locked.
type refusing struct{ asked int }

func (r *refusing) Get(context.Context, string) ([]byte, error) {
	r.asked++
	return nil, ErrUnavailable
}
func (r *refusing) Put(context.Context, string, []byte) error { r.asked++; return ErrUnavailable }
func (r *refusing) Delete(context.Context, string) error      { r.asked++; return ErrUnavailable }

// A computer without a desktop has no credential store. What the app keeps in
// its own file stays there when one is installed later.
func TestWithoutACredentialStoreTheValuesGoInAFile(t *testing.T) {
	ctx, system, there := t.Context(), &refusing{}, false
	file := filepath.Join(t.TempDir(), "secrets.json")
	open := func() *Vault {
		return New(&orFile{Backend: system, path: file, offered: func(context.Context) bool { return there }}, "data")
	}
	if _, err := open().Load(ctx, "key"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	long := bytes.Repeat([]byte("secret"), 1000)
	if err := open().Save(ctx, "key", long); err != nil {
		t.Fatal(err)
	}
	there = true
	if err := open().Save(ctx, "other", []byte("2")); err != nil {
		t.Fatal(err)
	}
	if value, err := open().Load(ctx, "key"); err != nil || !bytes.Equal(value, long) {
		t.Fatalf("%d bytes, %v", len(value), err)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	if err := open().Remove(ctx, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := open().Load(ctx, "key"); !errors.Is(err, ErrNotFound) || system.asked != 0 {
		t.Fatalf("%v, the system's store was asked %d times", err, system.asked)
	}
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := open().Save(ctx, "key", long); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a damaged file is written over: %v", err)
	}
}

// What the system's store has stays there too: some come a little later than
// the app when the computer starts.
func TestACredentialStoreThatIsNotThereYetIsNoReasonForAFile(t *testing.T) {
	ctx, there := t.Context(), true
	system := memory{}
	vault := New(&orFile{Backend: system, path: filepath.Join(t.TempDir(), "secrets.json"), offered: func(context.Context) bool { return there }}, "data")
	if err := vault.Save(ctx, "key", []byte("1")); err != nil {
		t.Fatal(err)
	}
	there = false
	if err := vault.Save(ctx, "key", []byte("2")); err != nil || len(system) != 1 {
		t.Fatalf("%v %v", system, err)
	}
	if value, err := vault.Load(ctx, "key"); err != nil || string(value) != "2" {
		t.Fatalf("%q %v", value, err)
	}
}

type memory map[string][]byte

func (m memory) Get(_ context.Context, account string) ([]byte, error) {
	if value, ok := m[account]; ok {
		return value, nil
	}
	return nil, ErrNotFound
}
func (m memory) Put(_ context.Context, account string, data []byte) error {
	m[account] = data
	return nil
}

func (m memory) Delete(ctx context.Context, account string) error {
	_, err := m.Get(ctx, account)
	delete(m, account)
	return err
}

func TestALockedCredentialStoreIsNoReasonForAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "secrets.json")
	vault := New(&orFile{Backend: &refusing{}, path: file, offered: func(context.Context) bool { return true }}, "data")
	if err := vault.Save(t.Context(), "key", []byte("1")); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the value went in a file")
	}
}
