package main

import (
	"fmt"
	"log"
	"net/http"
	"net/url"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
)

// Handler holds HTTP route handlers.
type Handler struct {
	cfgMgr    *ConfigManager
	manager   *Manager
	scheduler *Scheduler
}

func NewHandler(cfgMgr *ConfigManager, manager *Manager, scheduler *Scheduler) *Handler {
	return &Handler{cfgMgr: cfgMgr, manager: manager, scheduler: scheduler}
}

// ConfigResponse is the public config view with sensitive fields masked.
type ConfigResponse struct {
	AuthDir              string `json:"auth_dir"`
	BackupDir            string `json:"backup_dir"`
	InvalidDir           string `json:"invalid_dir"`
	ProxyURL             string `json:"proxy_url"`
	ProxyToken           string `json:"proxy_token"`
	UsedPercentThreshold int    `json:"used_percent_threshold"`
	TargetAuthCount      int    `json:"target_auth_count"`
	CheckWorkers         int    `json:"check_workers"`
	ScheduleCron         string `json:"schedule_cron"`
	ScheduleEnabled      bool   `json:"schedule_enabled"`
	Port                 int    `json:"port"`
}

func maskToken(token string) string {
	if len(token) <= 4 {
		return "****"
	}
	return token[:2] + "****" + token[len(token)-2:]
}

func (h *Handler) GetConfig(c *gin.Context) {
	cfg := h.cfgMgr.Get()
	resp := ConfigResponse{
		AuthDir:              cfg.AuthDir,
		BackupDir:            cfg.BackupDir,
		InvalidDir:           cfg.InvalidDir,
		ProxyURL:             cfg.ProxyURL,
		ProxyToken:           maskToken(cfg.ProxyToken),
		UsedPercentThreshold: cfg.UsedPercentThreshold,
		TargetAuthCount:      cfg.TargetAuthCount,
		CheckWorkers:         cfg.CheckWorkers,
		ScheduleCron:         cfg.ScheduleCron,
		ScheduleEnabled:      cfg.ScheduleEnabled,
		Port:                 cfg.Port,
	}
	c.JSON(http.StatusOK, resp)
}

func validateConfig(cfg Config) error {
	if cfg.AuthDir == "" {
		return fmt.Errorf("auth_dir is required")
	}
	if cfg.BackupDir == "" {
		return fmt.Errorf("backup_dir is required")
	}
	if cfg.InvalidDir == "" {
		return fmt.Errorf("invalid_dir is required")
	}
	if cfg.UsedPercentThreshold < 0 || cfg.UsedPercentThreshold > 100 {
		return fmt.Errorf("used_percent_threshold must be 0-100")
	}
	if cfg.TargetAuthCount < 1 {
		return fmt.Errorf("target_auth_count must be >= 1")
	}
	if cfg.CheckWorkers < 1 {
		return fmt.Errorf("check_workers must be >= 1")
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("port must be 1-65535")
	}
	if cfg.ProxyURL == "" {
		return fmt.Errorf("proxy_url is required")
	}
	if _, err := url.ParseRequestURI(cfg.ProxyURL); err != nil {
		return fmt.Errorf("proxy_url is invalid: %w", err)
	}
	if cfg.ScheduleCron != "" {
		if _, err := cron.ParseStandard(cfg.ScheduleCron); err != nil {
			return fmt.Errorf("schedule_cron is invalid: %w", err)
		}
	}
	return nil
}

func (h *Handler) UpdateConfig(c *gin.Context) {
	var newCfg Config
	if err := c.ShouldBindJSON(&newCfg); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// If proxy_token is masked, keep the original
	current := h.cfgMgr.Get()
	if newCfg.ProxyToken == maskToken(current.ProxyToken) || newCfg.ProxyToken == "" {
		newCfg.ProxyToken = current.ProxyToken
	}

	if err := validateConfig(newCfg); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.cfgMgr.Update(newCfg); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	h.scheduler.Update()

	c.JSON(http.StatusOK, gin.H{"message": "config updated"})
}

func (h *Handler) TriggerRotation(c *gin.Context) {
	go func() {
		log.Println("[trigger] manual rotation starting")
		result, err := h.manager.RunRotation("manual")
		if err != nil {
			log.Printf("[trigger] manual rotation failed: %v", err)
			return
		}
		log.Printf("[trigger] manual rotation done: remaining=%d banned=%d replaced=%d",
			result.Remaining, result.Banned, result.Replaced)
	}()
	c.JSON(http.StatusAccepted, gin.H{"message": "rotation triggered"})
}

func (h *Handler) GetLogs(c *gin.Context) {
	logs := h.manager.GetLogs(100)
	if logs == nil {
		logs = []RotationLog{}
	}
	c.JSON(http.StatusOK, logs)
}

func (h *Handler) GetStatus(c *gin.Context) {
	cfg := h.cfgMgr.Get()
	files := h.manager.GetStatus()
	if files == nil {
		files = []map[string]string{}
	}
	c.JSON(http.StatusOK, gin.H{
		"files":            files,
		"count":            len(files),
		"target":           cfg.TargetAuthCount,
		"running":          h.manager.IsRunning(),
		"schedule_enabled": cfg.ScheduleEnabled,
		"schedule_cron":    cfg.ScheduleCron,
	})
}
