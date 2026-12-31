package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Finestra looks for a newer release on GitHub and, when asked from the
// window, replaces its own executable and restarts.

// Replaced by the tests.
var (
	releasesURL = "https://api.github.com/repos/romarcis/finestra/releases/latest"
	ownPath     = os.Executable
	startNew    = func(exe string) error { return exec.Command(exe, "--after-update").Start() }
)

// assetName is the release file for this system, as built by build.sh.
var assetName = map[string]string{"windows": "Finestra.exe", "linux": "finestra-linux-x64"}[runtime.GOOS]

type release struct{ version, url, sha256 string }

var available struct {
	sync.Mutex
	release // newer than this one, if any
}

// updating: only one download at a time.
var updating sync.Mutex

// newer tells whether version a (like "1.2.10") is after b.
func newer(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(pa), len(pb)) {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// watchUpdates checks GitHub soon after start and then every few hours.
func watchUpdates() {
	if version == "dev" || assetName == "" {
		return
	}
	time.Sleep(10 * time.Second)
	for {
		if err := checkUpdate(); err != nil {
			logf("controllo aggiornamenti: %v", err)
		}
		time.Sleep(6 * time.Hour)
	}
}

func checkUpdate() error {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(releasesURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errors.New("nessuna versione pubblicata su GitHub")
	}
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	var rel struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return err
	}
	v := strings.TrimPrefix(rel.Tag, "v")
	if !newer(v, version) {
		return nil
	}
	for _, a := range rel.Assets {
		if a.Name == assetName {
			available.Lock()
			if available.version != v {
				logf("disponibile Finestra %s", v)
			}
			available.release = release{v, a.URL, strings.TrimPrefix(a.Digest, "sha256:")}
			available.Unlock()
		}
	}
	return nil
}

func updateAvailable() string {
	available.Lock()
	defer available.Unlock()
	return available.version
}

// applyUpdate downloads the new executable, puts it in place of this one and
// starts it; the caller then quits. If anything fails this one stays.
func applyUpdate() error {
	if !updating.TryLock() {
		return errors.New("aggiornamento già in corso")
	}
	defer updating.Unlock()
	available.Lock()
	rel := available.release
	available.Unlock()
	if rel.url == "" {
		return errors.New("nessun aggiornamento disponibile")
	}
	exe, err := ownPath()
	if err != nil {
		return err
	}
	logf("scarico Finestra %s", rel.version)
	if err := download(rel, exe+".new"); err != nil {
		os.Remove(exe + ".new")
		return err
	}
	// Windows lets a running executable be renamed, not overwritten.
	os.Remove(exe + ".old")
	if err := os.Rename(exe, exe+".old"); err != nil {
		os.Remove(exe + ".new")
		return err
	}
	err = os.Rename(exe+".new", exe)
	if err == nil {
		err = startNew(exe)
	}
	if err != nil {
		os.Remove(exe)
		os.Rename(exe+".old", exe)
		os.Remove(exe + ".new")
		return err
	}
	logf("aggiornato a Finestra %s, riavvio", rel.version)
	return nil
}

func download(rel release, to string) error {
	c := &http.Client{Timeout: 5 * time.Minute}
	resp, err := c.Get(rel.url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download: %s", resp.Status)
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// The digest GitHub computed when the file was published.
	if hex.EncodeToString(sum.Sum(nil)) != rel.sha256 {
		return errors.New("il file scaricato non corrisponde a quello pubblicato")
	}
	return nil
}

// cleanupUpdate removes the executable left behind by the last update.
func cleanupUpdate() {
	if exe, err := ownPath(); err == nil {
		os.Remove(exe + ".old")
	}
}
