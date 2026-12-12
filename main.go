//go:build !native && !cli

package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed desktop/index.html desktop/style.css desktop/app.js
var desktop embed.FS

const defaultPort = 18765

type application struct {
	runner *runner
	keys   []string
	host   string
	quit   func()
}

func respond(w http.ResponseWriter, status int, value any) {
	b, err := json.Marshal(value)
	if err != nil {
		status, b = 500, []byte(`{"error":"Không thể đọc trạng thái hiện tại."}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func apiError(w http.ResponseWriter, status int, err error) {
	respond(w, status, map[string]string{"error": err.Error()})
}

func (a application) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("X-Token-Consume-App", "1")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	if req.Host != a.host || (req.Header.Get("Origin") != "" && req.Header.Get("Origin") != "http://"+a.host) {
		apiError(w, 403, errors.New("chỉ truy cập qua địa chỉ của ứng dụng"))
		return
	}
	if req.Method == http.MethodGet {
		switch req.URL.Path {
		case "/api/bootstrap":
			keys := effectiveKeys(nil, a.keys)
			respond(w, 200, map[string]any{"config": a.runner.local.public(), "has_api_key": len(keys) > 0, "key_count": len(keys)})
		case "/api/state":
			respond(w, 200, a.runner.dashboard())
		case "/", "/index.html", "/style.css", "/app.js":
			name := strings.TrimPrefix(req.URL.Path, "/")
			if name == "" {
				name = "index.html"
			}
			asset, err := desktop.ReadFile("desktop/" + name)
			if err != nil {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", map[string]string{
				"index.html": "text/html", "style.css": "text/css", "app.js": "text/javascript",
			}[name]+"; charset=utf-8")
			_, _ = w.Write(asset)
		default:
			http.NotFound(w, req)
		}
		return
	}
	if req.Method != http.MethodPost || req.Header.Get("X-Token-Consume") != "1" {
		apiError(w, 403, errors.New("thao tác phải được gửi từ giao diện ứng dụng"))
		return
	}
	if strings.TrimSpace(strings.SplitN(req.Header.Get("Content-Type"), ";", 2)[0]) != "application/json" {
		apiError(w, 415, errors.New("yêu cầu kiểu dữ liệu JSON"))
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 128*1024))
	if err != nil {
		apiError(w, 400, errors.New("không thể đọc JSON hoặc dữ liệu vượt quá 128 KB"))
		return
	}
	switch req.URL.Path {
	case "/api/stop":
		respond(w, 200, a.runner.stop())
		return
	case "/api/quit":
		if !a.runner.closeIdle() {
			apiError(w, 409, errors.New("hãy dừng các team và đợi request còn lại trước khi thoát"))
			return
		}
		respond(w, 200, map[string]bool{"ok": true})
		a.quit()
		return
	}
	cfg, err := mergeConfig(a.runner.local, raw)
	if err != nil {
		apiError(w, 400, err)
		return
	}
	if req.URL.Path == "/api/preview" {
		respond(w, 200, previewConfig(cfg))
		return
	}
	entered, err := credentials(raw)
	if err != nil {
		apiError(w, 400, err)
		return
	}
	keys := effectiveKeys(entered, a.keys)
	if err := validateKeys(keys); err != nil {
		apiError(w, 400, err)
		return
	}
	if len(keys) == 0 {
		apiError(w, 400, errors.New("cần ít nhất một khóa API"))
		return
	}
	switch req.URL.Path {
	case "/api/start":
		if cfg.Model == "" {
			apiError(w, 400, errors.New("cần nhập tên model"))
			return
		}
		state, err := a.runner.start(cfg, keys)
		if err != nil {
			apiError(w, 409, err)
			return
		}
		respond(w, 200, state)
	case "/api/models":
		ctx, cancel := context.WithTimeout(req.Context(), 20*time.Second)
		defer cancel()
		models, err := fetchModels(ctx, cfg, keys[0])
		if err != nil {
			apiError(w, 502, errors.New(redact(err.Error(), keys)))
			return
		}
		if models == nil {
			models = []string{}
		}
		respond(w, 200, map[string]any{"models": models})
	default:
		http.NotFound(w, req)
	}
}

func existingApp(address string) bool {
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(address + "/api/bootstrap")
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK && res.Header.Get("X-Token-Consume-App") == "1"
}

func runApp() error {
	port := flag.Int("port", defaultPort, "loopback port; 0 selects a free port")
	noBrowser := flag.Bool("no-browser", false, "start without opening the browser")
	settings := flag.String("config", "", "path to the local settings JSON")
	runRoot := flag.String("runs", "", "directory for run results")
	flag.Parse()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	base := filepath.Dir(exe)
	if *settings == "" {
		*settings = filepath.Join(base, ".local-settings.json")
	}
	if *runRoot == "" {
		*runRoot = filepath.Join(base, "runs")
	}
	cfg, keys, err := loadLocal(*settings)
	if err != nil {
		return fmt.Errorf("không thể đọc hoặc xác thực file cấu hình: %w", err)
	}
	if *port < 0 || *port > 65535 {
		return errors.New("cổng phải nằm trong khoảng 0–65535")
	}
	bind := net.JoinHostPort("127.0.0.1", strconv.Itoa(*port))
	listener, err := net.Listen("tcp4", bind)
	if err != nil {
		if !*noBrowser && existingApp("http://"+bind) {
			openInterface("http://" + bind)
			return nil
		}
		return err
	}
	defer listener.Close()
	host := listener.Addr().String()
	address := "http://" + host
	r := &runner{local: cfg, root: *runRoot, provide: callProvider}
	quit := make(chan struct{})
	var once sync.Once
	handler := application{runner: r, keys: keys, host: host, quit: func() { once.Do(func() { close(quit) }) }}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second,
		WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024, ErrorLog: log.New(io.Discard, "", 0)}
	fmt.Println(address)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		select {
		case <-signals:
			for r.stop().Running {
				time.Sleep(200 * time.Millisecond)
			}
		case <-quit:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	if !*noBrowser {
		go openInterface(address)
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-closed
	return nil
}

func main() {
	if err := runApp(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		showError(err.Error())
		os.Exit(1)
	}
}
