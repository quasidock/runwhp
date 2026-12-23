//go:build windows

package e2e

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// alpineCDN is where Alpine's images fetch packages from.
const alpineCDN = "https://dl-cdn.alpinelinux.org"

// apkMirror is a server in this process of Alpine's packages, which it
// fetches from the CDN and keeps under out\e2e-images\apk. The CDN resets a
// connection halfway now and then, the host's own curl's too, or lets one
// wait for 40 s, and apk gives up at the first: a dev container's feature,
// which installs 149 packages, failed four runs of the suite so.
var apkMirror struct {
	once sync.Once
	port string
	mu   sync.Mutex
	// files has a lock for each file, held while it is fetched.
	files map[string]*sync.Mutex
	fresh map[string]bool // the indexes fetched by this process
}

// apkFrom is a shell command that has an Alpine container fetch its
// packages from the mirror, which it reaches on its gateway if it may reach
// the host.
func apkFrom(t *testing.T) string {
	t.Helper()
	apkMirror.once.Do(func() {
		dir, err := filepath.Abs(filepath.Join("..", "..", "out", "e2e-images", "apk"))
		if err != nil {
			t.Fatal(err)
		}
		apkMirror.files, apkMirror.fresh = map[string]*sync.Mutex{}, map[string]bool{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path, err := apkFile(dir, r.URL.Path)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			http.ServeFile(w, r, path)
		}))
		apkMirror.port = srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	})
	return "sed -i s#" + alpineCDN + "#http://10.0.2.2:" + apkMirror.port + "# /etc/apk/repositories"
}

// apkFile returns the file kept for a path of the CDN's, fetching it if
// there is none. A package's never changes; an index is fetched once by
// each process, and an older one does if that fails.
func apkFile(dir, url string) (string, error) {
	index := strings.HasSuffix(url, "/APKINDEX.tar.gz")
	if !strings.HasPrefix(url, "/alpine/v") || strings.ContainsAny(url, `\:`) || strings.Contains(url, "..") || !index && !strings.HasSuffix(url, ".apk") {
		return "", fmt.Errorf("%s is no package", url)
	}
	apkMirror.mu.Lock()
	file := apkMirror.files[url]
	if file == nil {
		file = &sync.Mutex{}
		apkMirror.files[url] = file
	}
	apkMirror.mu.Unlock()
	file.Lock()
	defer file.Unlock()

	path := filepath.Join(dir, filepath.FromSlash(url))
	_, missing := os.Stat(path)
	apkMirror.mu.Lock()
	fresh := !index || apkMirror.fresh[url]
	apkMirror.mu.Unlock()
	if missing == nil && fresh {
		return path, nil
	}
	var errs []error
	for try := range 5 {
		time.Sleep(time.Duration(try) * time.Second)
		err := fetchTo(path, alpineCDN+url)
		if err == nil {
			apkMirror.mu.Lock()
			apkMirror.fresh[url] = true
			apkMirror.mu.Unlock()
			return path, nil
		}
		errs = append(errs, err)
	}
	if missing == nil {
		return path, nil
	}
	return "", errors.Join(errs...)
}

// fetchTo downloads url to path, which has all of it or is left alone.
func fetchTo(path, url string) error {
	c := http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// In place, not renamed there: a scanner may hold a file just written.
	// A write cut short leaves a file apk would refuse, so it goes.
	if err := os.WriteFile(path, b, 0o644); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}
