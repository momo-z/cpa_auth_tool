package main

import (
	"encoding/json"
	"os"
	"sync"
)

// Config holds all application configuration.
type Config struct {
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

// ConfigManager handles loading and saving config with thread safety.
type ConfigManager struct {
	mu       sync.RWMutex
	cfg      Config
	filePath string
}

func NewConfigManager(filePath string) *ConfigManager {
	return &ConfigManager{filePath: filePath}
}

func (cm *ConfigManager) Load() error {
	data, err := os.ReadFile(cm.filePath)
	if err != nil {
		return err
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return json.Unmarshal(data, &cm.cfg)
}

func (cm *ConfigManager) Get() Config {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.cfg
}

func (cm *ConfigManager) Update(newCfg Config) error {
	data, err := json.MarshalIndent(newCfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(cm.filePath, data, 0640); err != nil {
		return err
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.cfg = newCfg
	return nil
}
