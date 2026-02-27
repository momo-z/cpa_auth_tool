package main

import (
	"fmt"
	"log"
	"os"

	"github.com/gin-gonic/gin"
)

func main() {
	configPath := os.Getenv("CONFIG_PATH")
	if configPath == "" {
		configPath = "/etc/cpa-auth-tool/config.json"
	}
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		configPath = "config.json"
	}

	logDir := os.Getenv("LOG_DIR")
	if logDir == "" {
		logDir = "/data/logs"
	}

	webDir := os.Getenv("WEB_DIR")
	if webDir == "" {
		webDir = "web"
		if _, err := os.Stat(webDir); os.IsNotExist(err) {
			webDir = "/web"
		}
	}

	// Load config
	cfgMgr := NewConfigManager(configPath)
	if err := cfgMgr.Load(); err != nil {
		log.Fatalf("failed to load config from %s: %v", configPath, err)
	}
	cfg := cfgMgr.Get()
	log.Printf("config loaded: auth_dir=%s backup_dir=%s invalid_dir=%s threshold=%d target=%d workers=%d",
		cfg.AuthDir, cfg.BackupDir, cfg.InvalidDir, cfg.UsedPercentThreshold, cfg.TargetAuthCount, cfg.CheckWorkers)

	// Create manager and scheduler
	manager := NewManager(cfgMgr, logDir)
	scheduler := NewScheduler(manager, cfgMgr)
	scheduler.Start()
	defer scheduler.Stop()

	// Setup HTTP server
	gin.SetMode(gin.ReleaseMode)
	r := gin.Default()

	// Optional BasicAuth via environment variables
	authUser := os.Getenv("AUTH_USER")
	authPass := os.Getenv("AUTH_PASS")

	handler := NewHandler(cfgMgr, manager, scheduler)

	// API routes
	api := r.Group("/api")
	if authUser != "" && authPass != "" {
		api.Use(gin.BasicAuth(gin.Accounts{authUser: authPass}))
		log.Println("basic auth enabled for API routes")
	}
	api.GET("/config", handler.GetConfig)
	api.PUT("/config", handler.UpdateConfig)
	api.POST("/trigger", handler.TriggerRotation)
	api.GET("/logs", handler.GetLogs)
	api.GET("/status", handler.GetStatus)

	// Serve frontend (behind same auth if configured)
	if authUser != "" && authPass != "" {
		authorized := r.Group("/", gin.BasicAuth(gin.Accounts{authUser: authPass}))
		authorized.StaticFile("/", webDir+"/index.html")
		authorized.Static("/static", webDir)
	} else {
		r.StaticFile("/", webDir+"/index.html")
		r.Static("/static", webDir)
	}

	addr := fmt.Sprintf(":%d", cfg.Port)
	log.Printf("server starting on %s", addr)
	if err := r.Run(addr); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
