package main

import (
	"log"
	"sync"

	"github.com/robfig/cron/v3"
)

// Scheduler manages cron-based rotation triggering.
type Scheduler struct {
	mu      sync.Mutex
	c       *cron.Cron
	entryID cron.EntryID
	manager *Manager
	cfgMgr  *ConfigManager
}

func NewScheduler(manager *Manager, cfgMgr *ConfigManager) *Scheduler {
	return &Scheduler{
		c:       cron.New(),
		manager: manager,
		cfgMgr:  cfgMgr,
	}
}

// Start initializes and starts the scheduler based on current config.
func (s *Scheduler) Start() {
	cfg := s.cfgMgr.Get()
	if cfg.ScheduleEnabled && cfg.ScheduleCron != "" {
		s.mu.Lock()
		id, err := s.c.AddFunc(cfg.ScheduleCron, func() {
			log.Println("[scheduler] triggered rotation")
			result, err := s.manager.RunRotation("scheduled")
			if err != nil {
				log.Printf("[scheduler] rotation failed: %v", err)
				return
			}
			log.Printf("[scheduler] rotation done: remaining=%d banned=%d replaced=%d",
				result.Remaining, result.Banned, result.Replaced)
		})
		if err != nil {
			log.Printf("[scheduler] failed to add cron job: %v", err)
		} else {
			s.entryID = id
		}
		s.mu.Unlock()
	}
	s.c.Start()
}

// Update reconfigures the scheduler with new cron settings.
func (s *Scheduler) Update() {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Remove old entry
	if s.entryID != 0 {
		s.c.Remove(s.entryID)
		s.entryID = 0
	}

	cfg := s.cfgMgr.Get()
	if !cfg.ScheduleEnabled || cfg.ScheduleCron == "" {
		log.Println("[scheduler] disabled")
		return
	}

	id, err := s.c.AddFunc(cfg.ScheduleCron, func() {
		log.Println("[scheduler] triggered rotation")
		result, err := s.manager.RunRotation("scheduled")
		if err != nil {
			log.Printf("[scheduler] rotation failed: %v", err)
			return
		}
		log.Printf("[scheduler] rotation done: remaining=%d banned=%d replaced=%d",
			result.Remaining, result.Banned, result.Replaced)
	})
	if err != nil {
		log.Printf("[scheduler] failed to add cron job: %v", err)
		return
	}
	s.entryID = id
	log.Printf("[scheduler] updated cron: %s", cfg.ScheduleCron)
}

// Stop gracefully stops the scheduler.
func (s *Scheduler) Stop() {
	s.c.Stop()
}
