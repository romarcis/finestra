package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.1.10", "0.1.9", true}, {"0.2", "0.1.9", true}, {"0.1.1", "0.1.1", false}, {"0.1.0", "0.1.1", false}, {"0.1.1", "dev", true}} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%s, %s)", c.a, c.b)
		}
	}
}

func TestUpdate(t *testing.T) {
	const fresh = "il nuovo programma"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(fresh)))
	tag, status := "v0.2.0", http.StatusOK
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/exe" {
			fmt.Fprint(w, fresh)
			return
		}
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":"altro.txt","browser_download_url":"x"},{"name":"Finestra.exe","browser_download_url":"%s/exe","digest":%q}]}`, tag, srv.URL, digest)
	}))
	defer srv.Close()
	exe := filepath.Join(t.TempDir(), "Finestra.exe")
	os.WriteFile(exe, []byte("vecchio"), 0o755)
	oldURL, oldPath, oldStart, oldVersion := releasesURL, ownPath, startNew, version
	defer func() {
		releasesURL, ownPath, startNew, version = oldURL, oldPath, oldStart, oldVersion
		available.release = release{}
	}()
	releasesURL, version = srv.URL, "0.1.1"
	ownPath = func() (string, error) { return exe, nil }
	var startErr error
	startNew = func(string) error { return startErr }
	is := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(exe); string(b) != want {
			t.Fatalf("eseguibile: %q", b)
		}
		if _, err := os.Stat(exe + ".new"); err == nil {
			t.Fatal("scaricamento lasciato a metà")
		}
	}

	status = http.StatusNotFound // private, or nothing published
	if checkUpdate() == nil || updateAvailable() != "" {
		t.Fatal("404 accettato")
	}
	status, tag = http.StatusOK, "v0.1.1"
	if err := checkUpdate(); err != nil || updateAvailable() != "" {
		t.Fatal("stessa versione offerta", err)
	}
	if applyUpdate() == nil {
		t.Fatal("aggiornato a nulla")
	}
	tag = "v0.2.0"
	good := digest
	for _, digest = range []string{"", "sha256:00"} {
		if err := checkUpdate(); err != nil || updateAvailable() != "0.2.0" {
			t.Fatal(err)
		}
		if applyUpdate() == nil {
			t.Fatal("file non verificato accettato")
		}
		is("vecchio")
	}
	digest = good
	checkUpdate()
	startErr = errors.New("non parte")
	if applyUpdate() == nil {
		t.Fatal("riuscito senza partire")
	}
	is("vecchio")
	startErr = nil
	if err := applyUpdate(); err != nil {
		t.Fatal(err)
	}
	is(fresh)
	cleanupUpdate()
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Fatal("vecchio eseguibile rimasto")
	}
}
