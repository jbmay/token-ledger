package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options configures optional server behavior such as development live reload.
type Options struct {
	DevStaticDir string
	ShutdownCh   <-chan struct{}
}

type devReloader struct {
	dir        string
	bootID     string
	stopCh     <-chan struct{}
	mu         sync.Mutex
	clients    map[chan struct{}]struct{}
	lastDigest string
}

func newDevReloader(dir string, shutdownCh <-chan struct{}) *devReloader {
	if shutdownCh == nil {
		shutdownCh = make(chan struct{})
	}
	cleanDir := filepath.Clean(strings.TrimSpace(dir))
	r := &devReloader{
		dir:        cleanDir,
		bootID:     strconv.FormatInt(time.Now().UnixNano(), 10),
		stopCh:     shutdownCh,
		clients:    make(map[chan struct{}]struct{}),
		lastDigest: computeDirDigest(cleanDir),
	}
	go r.pollLoop()
	return r
}

func (r *devReloader) pollLoop() {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopCh:
			return
		case <-ticker.C:
			digest := computeDirDigest(r.dir)
			if digest != "" && digest != r.lastDigest {
				r.lastDigest = digest
				r.broadcastReload()
			}
		}
	}
}

func computeDirDigest(dir string) string {
	h := sha256.New()
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		_, _ = fmt.Fprintf(h, "%s:%d:%d\n", rel, info.ModTime().UnixNano(), info.Size())
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))
}

func (r *devReloader) subscribe() chan struct{} {
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	r.clients[ch] = struct{}{}
	r.mu.Unlock()
	return ch
}

func (r *devReloader) unsubscribe(ch chan struct{}) {
	r.mu.Lock()
	delete(r.clients, ch)
	r.mu.Unlock()
}

func (r *devReloader) broadcastReload() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ch := range r.clients {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (r *devReloader) serveIndex(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/" && req.URL.Path != "/index.html" {
		http.NotFound(w, req)
		return
	}
	raw, err := os.ReadFile(filepath.Join(r.dir, "index.html"))
	if err != nil {
		http.Error(w, "dev index.html not found", http.StatusNotFound)
		return
	}
	html := string(raw)
	const snippet = `<script src="/__dev/reload.js" defer></script>`
	if strings.Contains(html, "</body>") {
		html = strings.Replace(html, "</body>", "  "+snippet+"\n</body>", 1)
	} else {
		html += "\n" + snippet + "\n"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(html))
}

const devReloadClientJS = `(() => {
  if (!window.EventSource) return;
  let bootId = null;
  let reloading = false;
  function triggerReload() {
    if (reloading) return;
    reloading = true;
    window.location.reload();
  }
  const es = new EventSource('/__dev/reload');
  es.addEventListener('boot', (ev) => {
    const incoming = ev.data || '';
    if (bootId !== null && incoming && incoming !== bootId) {
      triggerReload();
      return;
    }
    bootId = incoming;
  });
  es.addEventListener('reload', () => {
    triggerReload();
  });
})();
`

func (r *devReloader) serveScript(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(devReloadClientJS))
}

func (r *devReloader) serveSSE(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Clear net/http WriteTimeout so the SSE stream stays open cleanly.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	ch := r.subscribe()
	defer r.unsubscribe(ch)

	_, _ = fmt.Fprintf(w, "retry: 400\nevent: boot\ndata: %s\n\n", r.bootID)
	_ = rc.Flush()

	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.stopCh:
			return
		case <-req.Context().Done():
			return
		case <-ch:
			_, _ = fmt.Fprintf(w, "event: reload\ndata: %d\n\n", time.Now().UnixNano())
			if err := rc.Flush(); err != nil {
				return
			}
		case <-ping.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}
