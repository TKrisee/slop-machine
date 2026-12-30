package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// ErrOtherFile is a download that isn't the file it should be.
var ErrOtherFile = errors.New("that isn't the file the app expects")

// Download saves what is at url in a file, if its SHA-256 is sum.
func Download(ctx context.Context, url, sum, file string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	return Fetch(http.DefaultClient, request, sum, file)
}

// Fetch saves the answer to a request in a file, if its SHA-256 is sum.
func Fetch(client *http.Client, request *http.Request, sum, file string) error {
	body, err := Get(client, request)
	if err != nil {
		return err
	}
	defer body.Close()
	out, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, hash), body)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != sum {
		return fmt.Errorf("%s: %w", request.URL, ErrOtherFile)
	}
	return nil
}

// Get opens the answer to a request. An error names only the address that was
// asked: the one that GitHub sends the app to for a private file has a key in it.
func Get(client *http.Client, request *http.Request) (io.ReadCloser, error) {
	response, err := client.Do(request)
	if failed := (*url.Error)(nil); errors.As(err, &failed) {
		err = fmt.Errorf("%s: %w", request.URL, failed.Err)
	}
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, errors.Join(fmt.Errorf("%s answered %s", request.URL, response.Status), response.Body.Close())
	}
	if response.ContentLength < 0 {
		return response.Body, nil
	}
	// Codeberg often doesn't end its answer after the last byte.
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(response.Body, response.ContentLength), response.Body}, nil
}

// Unpack puts what is in a zip or tar.gz archive into a new folder. It uses the
// system's own tar, which on macOS also keeps an app's signature whole.
func Unpack(ctx context.Context, archive, folder string) error {
	if err := errors.Join(os.RemoveAll(folder), os.Mkdir(folder, 0o700)); err != nil {
		return err
	}
	tar := "tar"
	switch runtime.GOOS { // GNU tar, which people add to theirs, can't read a zip
	case "windows":
		tar = filepath.Join(os.Getenv("SystemRoot"), "System32", "tar.exe")
	case "darwin":
		tar = "/usr/bin/tar"
	}
	if out, err := exec.CommandContext(ctx, tar, "-xf", archive, "-C", folder).CombinedOutput(); err != nil {
		return fmt.Errorf("unpack %s: %w: %s", filepath.Base(archive), err, out)
	}
	return nil
}
