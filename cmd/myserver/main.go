package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	"github.com/SelfScriptKiddies/tweaker/internal/config"
	"github.com/SelfScriptKiddies/tweaker/internal/handler"
	"github.com/SelfScriptKiddies/tweaker/internal/hooks"
	"github.com/SelfScriptKiddies/tweaker/internal/middleware"
	tmpl "github.com/SelfScriptKiddies/tweaker/internal/template"
	"github.com/SelfScriptKiddies/tweaker/internal/webserver"
	"github.com/SelfScriptKiddies/tweaker/web"
	"go.uber.org/zap"
)

func main() {
	configPath := flag.String("c", "config.yaml", "config file path")
	initConfig := flag.Bool("init", false, "generate default config.yaml and exit")
	flag.Parse()

	if *initConfig {
		if err := config.Generate(*configPath); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %s\n", err)
			os.Exit(1)
		}
		fmt.Printf("Config written to %s\n", *configPath)
		return
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Config error: %s\n", err)
		os.Exit(1)
	}

	log, err := config.InitLogger(cfg.Log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Logger error: %s\n", err)
		os.Exit(1)
	}

	// Embedded templates & static files
	tmplFS, err := fs.Sub(web.EmbeddedFS, "templates")
	if err != nil {
		log.Fatal("Template FS error", zap.Error(err))
	}
	staticFS, err := fs.Sub(web.EmbeddedFS, "static")
	if err != nil {
		log.Fatal("Static FS error", zap.Error(err))
	}
	renderer := tmpl.NewRenderer(tmplFS)

	// Handlers
	fileHandler := handler.NewFileHandler(cfg.Files.Directory)
	shellManager := handler.NewShellManager(log)

	if err := shellManager.StartListener(cfg.Shells.ListenPort); err != nil {
		log.Fatal("Shell listener failed", zap.Error(err))
	}

	templateManager := handler.NewTemplateManager(cfg.Templates.File, log)

	authConfig := middleware.AuthConfig{
		Username:     cfg.Auth.Username,
		Password:     cfg.Auth.Password,
		LoginURL:     "/login",
		SecretCookie: cfg.Auth.SecretCookie,
	}

	mux := http.NewServeMux()

	// Auth
	mux.HandleFunc("/login", middleware.LoginHandler(authConfig, renderer.Render))
	mux.HandleFunc("GET /logout", middleware.LogoutHandler())

	// Dashboard
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		renderer.Render(w, "default", map[string]interface{}{
			"ShellPort": cfg.Shells.ListenPort,
		})
	})

	// File API
	mux.HandleFunc("GET /api/files", fileHandler.List)
	mux.HandleFunc("POST /api/files/upload", fileHandler.Upload)
	mux.HandleFunc("POST /api/files/mkdir", fileHandler.Mkdir)
	mux.HandleFunc("DELETE /api/files", fileHandler.Delete)
	mux.HandleFunc("POST /api/files/rename", fileHandler.Rename)
	mux.HandleFunc("GET /api/files/download", fileHandler.Download)
	mux.HandleFunc("POST /api/files/serve", fileHandler.ServeTCP)
	mux.HandleFunc("POST /api/files/catch", fileHandler.CatchTCP)
	mux.HandleFunc("GET /api/files/preview", fileHandler.Preview)

	// Shell API
	mux.HandleFunc("GET /api/shells", shellManager.ListHandler)
	mux.HandleFunc("DELETE /api/shells/{id}", shellManager.KillHandler)
	mux.HandleFunc("POST /api/shells/listener", shellManager.RestartHandler)
	mux.HandleFunc("GET /ws/shell/{id}", shellManager.WebSocketHandler)

	// Template API
	mux.HandleFunc("GET /api/templates", templateManager.ListHandler)
	mux.HandleFunc("POST /api/templates", templateManager.AddHandler)
	mux.HandleFunc("DELETE /api/templates", templateManager.DeleteHandler)

	// Static (embedded)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFS)))

	// Public file download (for wget/curl from targets)
	mux.Handle("/dl/", http.StripPrefix("/dl/", handler.PublicDownloadNoListing(cfg.Files.Directory)))

	var svc *hooks.Service
	if cfg.Hooks.Enabled {
		svc = hooks.NewService(cfg.Hooks, log)
		svc.Register(mux)
	} else {
		hooks.RegisterDisabled(mux)
	}
	mgmt := middleware.SecurityHeaders(middleware.AuthMiddleware(authConfig)(mux))

	stop := make(chan struct{})
	signals := make(chan os.Signal, 1)
	if svc != nil {
		signal.Notify(signals, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM)
	} else {
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	}
	var rt atomic.Pointer[hooks.Runtime]
	go func() {
		for sig := range signals {
			if sig != syscall.SIGHUP {
				log.Info("Stopping", zap.String("signal", sig.String()))
				signal.Stop(signals)
				close(stop)
				return
			}
			if cfg.Hooks.TLSCert == "" {
				continue
			}
			r := rt.Load()
			if r == nil {
				continue
			}
			if err := r.ReloadCert(); err != nil {
				log.Error("Certificate reload failed", zap.Error(err))
			} else {
				log.Info("Certificate reloaded")
			}
		}
	}()

	shellPort := zap.Int("shell_port", cfg.Shells.ListenPort)
	if svc != nil {
		r, err := hooks.NewRuntime(cfg.Hooks, cfg.Files.Directory, log, svc, mgmt)
		if err != nil {
			log.Fatal("Hooks error", zap.Error(err))
		}
		rt.Store(r)
		r.Start()
		scheme := "http"
		if cfg.Hooks.TLSCert != "" {
			scheme = "https"
		}
		log.Info("Hooks started",
			zap.String("management", scheme+"://"+cfg.Hooks.ManagementHost),
			zap.String("domain", cfg.Hooks.Domain),
			zap.Error(svc.StoreErr()),
			shellPort)
		<-stop
		if err := r.Shutdown(); err != nil {
			log.Error("Hooks shutdown", zap.Error(err))
		}
	} else {
		httpSrv, err := webserver.New(fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port), mgmt)
		if err != nil {
			log.Fatal("Server error", zap.Error(err))
		}
		log.Info("Server started", zap.String("addr", httpSrv.Addr().String()), shellPort)
		if err := httpSrv.Serve(stop); err != nil {
			if errors.Is(err, webserver.ErrStopTimedOut) {
				log.Warn("Grace period expired, remaining connections closed")
			} else {
				log.Fatal("Server error", zap.Error(err))
			}
		}
	}
	shellManager.Close()
	log.Info("Server stopped")
}
