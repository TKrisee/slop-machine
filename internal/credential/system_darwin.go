package credential

import (
	"context"
	"errors"

	mac "github.com/keybase/go-keychain"
)

// NewSystem is the macOS Keychain.
func NewSystem() Backend { return keychain{service: "Slop Machine"} }

// keychain makes and reads the items in the app's own process. macOS then lets
// only this app read them, known by its signature, and asks the operator for
// their password when another program tries, such as an agent's command.
type keychain struct{ service string }

// Former is where versions up to 0.4.0 kept the values.
func (keychain) Former() Backend { return system{} }

func (k keychain) Get(ctx context.Context, account string) ([]byte, error) {
	value, err := call(ctx, func() (string, error) {
		data, err := mac.GetGenericPassword(k.service, account, "", "")
		if err == nil && data == nil {
			err = ErrNotFound
		}
		return string(data), err
	})
	return []byte(value), err
}

func (k keychain) Put(ctx context.Context, account string, data []byte) error {
	_, err := call(ctx, func() (string, error) {
		found, value := mac.NewItem(), mac.NewItem()
		found.SetSecClass(mac.SecClassGenericPassword)
		found.SetService(k.service)
		found.SetAccount(account)
		value.SetData(data)
		err := mac.UpdateItem(found, value)
		if errors.Is(err, mac.ErrorItemNotFound) {
			err = mac.AddItem(mac.NewGenericPassword(k.service, account, k.service, data, ""))
		}
		return "", err
	})
	return err
}

func (k keychain) Delete(ctx context.Context, account string) error {
	_, err := call(ctx, func() (string, error) {
		err := mac.DeleteGenericPasswordItem(k.service, account)
		if errors.Is(err, mac.ErrorItemNotFound) {
			err = ErrNotFound
		}
		return "", err
	})
	return err
}
