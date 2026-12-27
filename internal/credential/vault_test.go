package credential_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
)

func TestVaultSplitsOverwritesAndRemoves(t *testing.T) {
	backend := credentialtest.New()
	backend.Before = func(op, account string, data []byte) error {
		if len(account) > 160 || strings.Contains(account, "/") {
			t.Fatal("account exposed or exceeded its scope")
		}
		if op == "put" && (len(data) > 2048 || bytes.IndexFunc(data, func(r rune) bool { return r < 32 || r > 126 }) >= 0) {
			t.Fatal("a stored value was oversized or not ASCII")
		}
		return nil
	}
	ctx := t.Context()
	vault := credential.New(backend, "/synthetic/profile")
	expect := func(want []byte, items int) {
		t.Helper()
		got, err := credential.New(backend, "/synthetic/profile").Load(ctx, "server")
		if err != nil || !bytes.Equal(got, want) || backend.Count() != items {
			t.Fatalf("a new session loaded %d bytes from %d items: %v", len(got), backend.Count(), err)
		}
	}
	long := bytes.Repeat([]byte{0x00, 0x7f, 0x81, 0xff}, 5000)
	if err := vault.Save(ctx, "server", long); err != nil {
		t.Fatal(err)
	}
	expect(long, 14)
	if _, err := credential.New(backend, "/synthetic/other-profile").Load(ctx, "server"); !errors.Is(err, credential.ErrNotFound) {
		t.Fatal("the value was available in another profile")
	}
	if err := vault.Save(ctx, "server", []byte("short")); err != nil {
		t.Fatal(err)
	}
	expect([]byte("short"), 1)
	for range 2 {
		if err := vault.Remove(ctx, "server"); err != nil || backend.Count() != 0 {
			t.Fatalf("remove left %d items: %v", backend.Count(), err)
		}
	}
	if _, err := vault.Load(ctx, "server"); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("a removed value still loads: %v", err)
	}
}

func TestVaultSessionCacheAsksTheStoreOnce(t *testing.T) {
	backend := credentialtest.New()
	ctx := t.Context()
	if err := credential.New(backend, "fixture").Save(ctx, "server", []byte("secret")); err != nil {
		t.Fatal(err)
	}
	vault := credential.New(backend, "fixture")
	for range 2 {
		if got, err := vault.Load(ctx, "server"); err != nil || string(got) != "secret" {
			t.Fatal(err)
		}
		backend.Before = func(string, string, []byte) error { return errors.New("the store was asked again") }
	}
}

// A store that is locked when a value changes keeps the value it has.
func TestVaultLockedStoreKeepsTheValue(t *testing.T) {
	backend := credentialtest.New()
	ctx := t.Context()
	vault := credential.New(backend, "fixture")
	if err := vault.Save(ctx, "server", []byte("first")); err != nil {
		t.Fatal(err)
	}
	backend.Before = func(string, string, []byte) error { return credential.ErrUnavailable }
	if err := vault.Save(ctx, "server", []byte("second")); !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("a locked store accepted a value: %v", err)
	}
	backend.Before = nil
	if got, err := credential.New(backend, "fixture").Load(ctx, "server"); err != nil || string(got) != "first" {
		t.Fatalf("a refused save changed the value: %q %v", got, err)
	}
}

type movedBackend struct {
	*credentialtest.Backend
	former *credentialtest.Backend
}

func (b movedBackend) Former() credential.Backend { return b.former }

// A value moves whole from where an earlier version kept it, and stays there
// until it has.
func TestVaultTakesOverFromTheFormerStore(t *testing.T) {
	ctx := t.Context()
	backend := movedBackend{credentialtest.New(), credentialtest.New()}
	long := bytes.Repeat([]byte("sign-in "), 1000)
	if err := credential.New(backend.former, "profile").Save(ctx, "server", long); err != nil {
		t.Fatal(err)
	}
	pieces := backend.former.Count()
	puts := 0
	backend.Before = func(op, _ string, _ []byte) error {
		if op == "put" {
			puts++
		}
		if puts == 3 {
			return credential.ErrUnavailable
		}
		return nil
	}
	if err := credential.New(backend, "profile").TakeOver(ctx, "server"); !errors.Is(err, credential.ErrUnavailable) || backend.former.Count() != pieces {
		t.Fatalf("an interrupted move left %d of %d pieces: %v", backend.former.Count(), pieces, err)
	}
	backend.Before = nil
	for range 2 { // the next start, and the one after it
		if err := credential.New(backend, "profile").TakeOver(ctx, "server"); err != nil || backend.former.Count() != 0 {
			t.Fatalf("%d pieces left behind: %v", backend.former.Count(), err)
		}
		if got, err := credential.New(backend, "profile").Load(ctx, "server"); err != nil || !bytes.Equal(got, long) {
			t.Fatalf("the moved value loads as %d bytes: %v", len(got), err)
		}
	}
}

// A value the operator entered again or removed, because it couldn't be moved,
// doesn't come back at the next start.
func TestVaultFormerValueDoesNotComeBack(t *testing.T) {
	ctx := t.Context()
	backend := movedBackend{credentialtest.New(), credentialtest.New()}
	for _, name := range []string{"changed", "removed"} {
		if err := credential.New(backend.former, "profile").Save(ctx, name, []byte("old")); err != nil {
			t.Fatal(err)
		}
	}
	vault := credential.New(backend, "profile")
	if err := errors.Join(vault.Save(ctx, "changed", []byte("new")), vault.Remove(ctx, "removed")); err != nil {
		t.Fatal(err)
	}
	vault = credential.New(backend, "profile")
	if err := errors.Join(vault.TakeOver(ctx, "changed"), vault.TakeOver(ctx, "removed")); err != nil {
		t.Fatal(err)
	}
	if got, err := vault.Load(ctx, "changed"); err != nil || string(got) != "new" {
		t.Fatalf("the new value became %q: %v", got, err)
	}
	if _, err := vault.Load(ctx, "removed"); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("the removed value is back: %v", err)
	}
}
