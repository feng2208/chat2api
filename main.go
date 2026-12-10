package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/handler"
	"github.com/basketikun/chatgpt2api/internal/repository"
	"github.com/basketikun/chatgpt2api/internal/service"
	"github.com/gin-gonic/gin"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load("config.yaml")
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Debug {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug})))
	}
	repo, err := repository.Open(cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer repo.Close()

	accountService := service.NewAccountService(repo, cfg)
	imageService := service.NewImageService(repo, cfg)
	catalogService := service.NewCatalogService(accountService, cfg)
	aiService := service.NewAIService(accountService, catalogService, imageService, cfg)
	audioService := service.NewAudioService(accountService, cfg)
	authService := service.NewAuthService(cfg.APIKey)

	systemHandler := handler.NewSystemHandler(cfg, repo)
	imageHandler := handler.NewImageHandler(imageService)

	engine := gin.New()
	engine.Use(gin.Recovery(), handler.CORS, handler.LimitBody(cfg))
	systemHandler.RegisterPublic(engine)
	imageHandler.RegisterPublic(engine)

	identity := handler.Identity(authService)
	api := engine.Group("/api", identity)
	systemHandler.RegisterRoutes(api)
	handler.NewAccountHandler(accountService).RegisterRoutes(api)

	v1 := engine.Group("/v1", identity)
	handler.NewCatalogHandler(catalogService, cfg).RegisterRoutes(v1)
	handler.NewAIHandler(aiService).RegisterRoutes(v1)
	handler.NewAudioHandler(audioService).RegisterRoutes(v1)

	repo.ResetAccountImageInflight(context.Background())
	scheduler := service.NewScheduler(accountService, imageService, cfg)
	scheduler.Run(ctx)

	server := &http.Server{
		Addr:              net.JoinHostPort(cfg.Bind, cfg.Port),
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	if err = server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
