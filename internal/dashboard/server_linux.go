package dashboard

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/sinxy-sai/Caskern/internal/engine"
)

//go:embed static
var assets embed.FS

func Serve(e *engine.Engine, version string, port int) error {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer listener.Close()
	host := listener.Addr().String()
	token := rand.Text()
	server := &http.Server{Handler: handler(e, host, token, version), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16384}
	fmt.Printf("http://%s/#%s\n", host, token)
	return server.Serve(listener)
}

func handler(e *engine.Engine, host, token, version string) http.Handler {
	sub, _ := fs.Sub(assets, "static")
	files := http.FileServerFS(sub)
	// Serialize slow image downloads without blocking state and log reads.
	downloads := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if r.Host != host || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+host) {
			http.Error(w, "invalid host or origin", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		enc := json.NewEncoder(w)
		fail := func(code int, msg string) { w.WriteHeader(code); _ = enc.Encode(map[string]string{"error": msg}) }
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			fail(401, "请从终端重新打开完整的控制台链接")
			return
		}
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/api/state":
				s, err := e.Snapshot()
				if err != nil {
					fail(500, err.Error())
					return
				}
				for i := range s.Containers {
					s.Containers[i].Env = nil
					s.Containers[i].ProcessKey = ""
				}
				for i := range s.Images {
					s.Images[i].Config.Env = nil
				}
				_ = enc.Encode(struct {
					engine.Snapshot
					Version string `json:"version"`
					Arch    string `json:"arch"`
				}{s, version, runtime.GOARCH})
			case "/api/logs":
				data, err := e.Logs(r.URL.Query().Get("name"), 128<<10)
				if err != nil {
					fail(400, err.Error())
					return
				}
				_ = enc.Encode(map[string]string{"text": string(data)})
			default:
				fail(404, "unknown endpoint")
			}
			return
		}
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			fail(405, "expected a JSON POST")
			return
		}
		var req engine.RunOptions
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		d.DisallowUnknownFields()
		if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
			fail(400, "invalid input")
			return
		}
		var err error
		switch r.URL.Path {
		case "/api/run", "/api/pull":
			select {
			case downloads <- struct{}{}:
				defer func() { <-downloads }()
			default:
				fail(409, "已有镜像任务在进行中")
				return
			}
			if r.URL.Path == "/api/pull" {
				_, err = e.Pull(r.Context(), req.Image)
			} else {
				req.Detached = true
				_, _, err = e.Run(r.Context(), req)
			}
		case "/api/start":
			_, err = e.Start(req.Name)
		case "/api/stop":
			err = e.Stop(req.Name, 3*time.Second)
		case "/api/rm":
			err = e.Remove(req.Name)
		case "/api/rmi":
			err = e.RemoveImage(req.Image)
		default:
			err = errors.New("unknown endpoint")
		}
		if err != nil {
			fail(400, err.Error())
			return
		}
		_ = enc.Encode(map[string]bool{"ok": true})
	})
}
