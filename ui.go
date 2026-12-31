package main

import (
	"embed"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html web/view.html
var webFS embed.FS

type uiState struct {
	status
	Autostart bool   `json:"autostart"`
	Update    string `json:"update"` // newer version on GitHub
	OS        string `json:"os"`
}

func exit() { os.Exit(0) }

// serveUI serves the window's page, the viewer and a small JSON API, only to
// this computer and only with the secret token embedded in the pages.
func serveUI(ln net.Listener, app *App) error {
	token := app.cfg.UIToken
	mux := http.NewServeMux()
	page := func(path, file string) {
		b, _ := webFS.ReadFile(file)
		b = []byte(strings.Replace(string(b), "__TOKEN__", token, 1))
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("t") != token {
				http.Error(w, "Apri Finestra dalla sua icona.", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Write(b)
		})
	}
	page("/{$}", "web/index.html")
	page("/view", "web/view.html")
	mux.HandleFunc("GET /log", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") != token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		b, _ := os.ReadFile(logFile())
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="finestra-log.txt"`)
		w.Write(b)
	})
	mux.HandleFunc("GET /view/events", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") != token {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		app.viewEvents(w, r)
	})
	api := func(path string, h func(b map[string]string) any) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Finestra-Token") != token {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			body := map[string]string{}
			if r.Method == http.MethodPost {
				json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&body)
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(h(body))
		})
	}
	ok := map[string]string{"ok": "1"}
	state := func() any {
		return uiState{status: app.status(), Autostart: autostartEnabled(), Update: updateAvailable(), OS: thisOS()}
	}
	api("GET /api/state", func(map[string]string) any { return state() })
	api("POST /api/role", func(b map[string]string) any { app.setRole(b["role"]); return state() })
	api("POST /api/code", func(b map[string]string) any { app.showCode(b["on"] == "1"); return state() })
	api("POST /api/connect", func(b map[string]string) any {
		if n := app.running(); n != nil && n.role == roleClient && b["addr"] != "" && b["code"] != "" {
			n.pair(b["id"], strings.TrimSpace(b["addr"]), b["code"])
		}
		return state()
	})
	api("POST /api/clearerror", func(map[string]string) any { app.clearError(); return state() })
	api("POST /api/layout", func(b map[string]string) any {
		x, errX := strconv.Atoi(b["x"])
		y, errY := strconv.Atoi(b["y"])
		if errX != nil || errY != nil || abs(x) > 50 || abs(y) > 50 || !app.moveScreen(b["id"], cell{x, y}) {
			return map[string]string{"error": "Ogni schermo deve toccarne un altro su un lato."}
		}
		return state()
	})
	api("POST /api/open", func(b map[string]string) any {
		if n := app.running(); n != nil {
			n.call(func() { n.open(b["id"]) })
		}
		return state()
	})
	api("POST /api/forget", func(b map[string]string) any { app.forget(b["id"]); return state() })
	api("POST /api/name", func(b map[string]string) any {
		if name := strings.TrimSpace(b["name"]); name != "" && len(name) <= 60 {
			app.change(func(c *config) { c.Name = name })
		}
		return state()
	})
	api("POST /api/clipboard", func(b map[string]string) any { app.setClipboard(b["on"] == "1"); return state() })
	api("POST /api/stats", func(b map[string]string) any {
		on := b["on"] == "1"
		app.change(func(c *config) { c.ShowStats = on })
		app.view.send(viewEvent{Type: "options", On: on})
		return state()
	})
	api("POST /api/autostart", func(b map[string]string) any {
		if err := setAutostart(b["on"] == "1"); err != nil {
			logf("avvio automatico: %v", err)
		}
		return state()
	})
	api("POST /api/pause", func(b map[string]string) any {
		if b["on"] == "1" {
			app.pause()
		} else {
			app.start()
		}
		return state()
	})
	api("POST /api/show", func(map[string]string) any { showWindow(); return ok })
	api("POST /api/checkupdate", func(map[string]string) any {
		if err := checkUpdate(); err != nil {
			logf("controllo aggiornamenti: %v", err)
			return map[string]string{"error": err.Error()}
		}
		return state()
	})
	api("POST /api/update", func(map[string]string) any {
		if err := applyUpdate(); err != nil {
			logf("aggiornamento non riuscito: %v", err)
			return map[string]string{"error": err.Error()}
		}
		time.AfterFunc(500*time.Millisecond, func() { quitApp(app) })
		return ok
	})
	api("POST /api/quit", func(map[string]string) any {
		time.AfterFunc(200*time.Millisecond, func() { quitApp(app) })
		return ok
	})
	api("POST /api/view/answer", func(b map[string]string) any {
		gen, _ := strconv.ParseUint(b["gen"], 10, 32)
		if n := app.running(); n != nil {
			n.call(func() { n.videoAnswer(b["id"], uint32(gen), b["sdp"]) })
		}
		return ok
	})
	api("POST /api/view/log", func(b map[string]string) any {
		if s := b["text"]; len(s) <= 1000 {
			logf("visualizzatore: %s", strings.ReplaceAll(s, "\n", " "))
		}
		return ok
	})

	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Refuse requests that reach us through another host name
			// (DNS rebinding from a web page).
			host, _, _ := net.SplitHostPort(r.Host)
			if host != "127.0.0.1" && host != "localhost" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			mux.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return srv.Serve(ln)
}

// viewEvents streams to the viewer page what it has to do.
func (a *App) viewEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	write := func(e viewEvent) error {
		b, _ := json.Marshal(e)
		_, err := w.Write([]byte("data: " + string(b) + "\n\n"))
		fl.Flush()
		return err
	}
	ch := a.view.subscribe()
	defer a.view.unsubscribe(ch)
	a.mu.Lock()
	on := a.cfg.ShowStats
	a.mu.Unlock()
	if write(viewEvent{Type: "options", On: on}) != nil {
		return
	}
	logf("visualizzatore pronto")
	if n := a.running(); n != nil {
		n.call(n.viewerReady)
	}
	for {
		select {
		case e, open := <-ch:
			if !open || write(e) != nil {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
