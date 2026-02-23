package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Manager handles the auth file rotation logic.
type Manager struct {
	cfgMgr  *ConfigManager
	running atomic.Bool
	logDir  string
	logMu   sync.Mutex
}

func NewManager(cfgMgr *ConfigManager, logDir string) *Manager {
	return &Manager{cfgMgr: cfgMgr, logDir: logDir}
}

// RunRotation executes one rotation cycle. Returns error if already running.
func (m *Manager) RunRotation(trigger string) (*RotationLog, error) {
	if !m.running.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("rotation already in progress")
	}
	defer m.running.Store(false)

	cfg := m.cfgMgr.Get()
	checker := NewChecker(cfg.ProxyURL, cfg.ProxyToken)

	log.Printf("[rotation] === start (%s) === auth_dir=%s backup_dir=%s threshold=%d target=%d",
		trigger, cfg.AuthDir, cfg.BackupDir, cfg.UsedPercentThreshold, cfg.TargetAuthCount)

	rotLog := &RotationLog{
		Timestamp: time.Now().Format(time.RFC3339),
		Trigger:   trigger,
	}

	// Ensure directories exist
	if err := os.MkdirAll(cfg.AuthDir, 0750); err != nil {
		return nil, fmt.Errorf("create auth dir: %w", err)
	}
	if err := os.MkdirAll(cfg.BackupDir, 0750); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}

	// Step 1: Create temp directory
	tmpDir := filepath.Join(cfg.AuthDir, ".tmp_rotation")
	if err := os.MkdirAll(tmpDir, 0750); err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.Remove(tmpDir)

	// Step 2: Get file name list (directory entries only, no content read)
	entries, err := os.ReadDir(cfg.AuthDir)
	if err != nil {
		return nil, fmt.Errorf("read auth dir: %w", err)
	}

	remaining := 0

	// Count matching files first
	codexCount := 0
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && strings.HasPrefix(n, "codex") && strings.HasSuffix(n, ".json") {
			codexCount++
		}
	}
	log.Printf("[rotation] found %d codex*.json files in auth_dir (total entries: %d)", codexCount, len(entries))

	if codexCount == 0 {
		log.Println("[rotation] no codex*.json files found, skipping to replenish phase")
	}

	// Step 3: Process files one by one
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "codex") || !strings.HasSuffix(name, ".json") {
			continue
		}

		filePath := filepath.Join(cfg.AuthDir, name)
		result := checker.CheckFile(filePath)

		fr := FileResult{
			Filename:    name,
			UsedPercent: result.UsedPercent,
			StatusCode:  result.StatusCode,
		}

		if result.Err != nil {
			log.Printf("[rotation] error checking %s: %v", name, result.Err)
			fr.Action = "error"
			remaining++
		} else if result.StatusCode == 401 || result.StatusCode == 403 || result.StatusCode == 423 {
			bannedName := "banned_" + name
			dst := uniquePath(filepath.Join(cfg.BackupDir, bannedName))
			if err := moveFile(filePath, dst); err != nil {
				log.Printf("[rotation] failed to move banned file %s: %v", name, err)
				fr.Action = "error"
				remaining++
			} else {
				log.Printf("[rotation] banned %s (status %d)", name, result.StatusCode)
				fr.Action = "banned"
				rotLog.Banned++
			}
		} else if result.UsedPercent > cfg.UsedPercentThreshold {
			dst := filepath.Join(tmpDir, name)
			if err := moveFile(filePath, dst); err != nil {
				log.Printf("[rotation] failed to move %s to temp: %v", name, err)
				fr.Action = "error"
				remaining++
			} else {
				log.Printf("[rotation] rotated %s (used %d%%)", name, result.UsedPercent)
				fr.Action = "rotated"
			}
		} else {
			log.Printf("[rotation] kept %s (used %d%%)", name, result.UsedPercent)
			fr.Action = "kept"
			remaining++
		}

		rotLog.Results = append(rotLog.Results, fr)
	}

	// Step 4: Replenish from backup
	deficit := cfg.TargetAuthCount - remaining
	log.Printf("[rotation] phase 2: remaining=%d deficit=%d", remaining, deficit)
	if deficit > 0 {
		backupEntries, err := os.ReadDir(cfg.BackupDir)
		if err != nil {
			log.Printf("[rotation] failed to read backup dir: %v", err)
		} else {
			added := 0
			for _, entry := range backupEntries {
				if added >= deficit {
					break
				}
				name := entry.Name()
				if entry.IsDir() || !strings.HasPrefix(name, "codex") || !strings.HasSuffix(name, ".json") {
					continue
				}
				if strings.HasPrefix(name, "banned_") {
					continue
				}

				filePath := filepath.Join(cfg.BackupDir, name)
				result := checker.CheckFile(filePath)

				if result.Err != nil {
					log.Printf("[rotation] error checking backup %s: %v", name, result.Err)
					continue
				}
				if result.StatusCode == 401 || result.StatusCode == 403 || result.StatusCode == 423 {
					bannedName := "banned_" + name
					dst := uniquePath(filepath.Join(cfg.BackupDir, bannedName))
					if err := moveFile(filePath, dst); err != nil {
						log.Printf("[rotation] failed to ban backup %s: %v", name, err)
					}
					continue
				}

				if result.UsedPercent < cfg.UsedPercentThreshold {
					dst := filepath.Join(cfg.AuthDir, name)
					if err := moveFile(filePath, dst); err != nil {
						log.Printf("[rotation] failed to move backup %s to auth: %v", name, err)
						continue
					}
					log.Printf("[rotation] added %s from backup (used %d%%)", name, result.UsedPercent)
					rotLog.Results = append(rotLog.Results, FileResult{
						Filename:    name,
						Action:      "added",
						UsedPercent: result.UsedPercent,
						StatusCode:  result.StatusCode,
					})
					added++
					remaining++
					rotLog.Replaced++
				}
			}
		}
	}

	// Step 5: Move temp files to backup
	tmpEntries, _ := os.ReadDir(tmpDir)
	for _, entry := range tmpEntries {
		src := filepath.Join(tmpDir, entry.Name())
		dst := uniquePath(filepath.Join(cfg.BackupDir, entry.Name()))
		if err := moveFile(src, dst); err != nil {
			log.Printf("[rotation] failed to move temp %s to backup: %v", entry.Name(), err)
		}
	}

	rotLog.Remaining = remaining

	// Step 6: Save log
	m.saveLog(rotLog)

	log.Printf("[rotation] === done === remaining=%d banned=%d replaced=%d results=%d",
		remaining, rotLog.Banned, rotLog.Replaced, len(rotLog.Results))

	return rotLog, nil
}

// IsRunning returns whether a rotation is currently in progress.
func (m *Manager) IsRunning() bool {
	return m.running.Load()
}

func (m *Manager) saveLog(entry *RotationLog) {
	m.logMu.Lock()
	defer m.logMu.Unlock()

	if err := os.MkdirAll(m.logDir, 0750); err != nil {
		log.Printf("[log] failed to create log dir: %v", err)
		return
	}
	logFile := filepath.Join(m.logDir, "logs.json")

	var logs []RotationLog
	data, err := os.ReadFile(logFile)
	if err == nil {
		json.Unmarshal(data, &logs)
	}

	logs = append([]RotationLog{*entry}, logs...)
	if len(logs) > 200 {
		logs = logs[:200]
	}

	out, err := json.MarshalIndent(logs, "", "  ")
	if err != nil {
		log.Printf("[log] failed to marshal logs: %v", err)
		return
	}

	// Atomic write: write to tmp then rename
	tmpFile := logFile + ".tmp"
	if err := os.WriteFile(tmpFile, out, 0640); err != nil {
		log.Printf("[log] failed to write tmp log: %v", err)
		return
	}
	if err := os.Rename(tmpFile, logFile); err != nil {
		log.Printf("[log] failed to rename log file: %v", err)
		os.Remove(tmpFile)
	}
}

// GetLogs reads the log file and returns entries.
func (m *Manager) GetLogs(limit int) []RotationLog {
	m.logMu.Lock()
	defer m.logMu.Unlock()

	logFile := filepath.Join(m.logDir, "logs.json")
	data, err := os.ReadFile(logFile)
	if err != nil {
		return nil
	}

	var logs []RotationLog
	json.Unmarshal(data, &logs)

	if limit > 0 && len(logs) > limit {
		logs = logs[:limit]
	}
	return logs
}

// GetStatus returns info about current auth files in the working directory.
func (m *Manager) GetStatus() []map[string]string {
	cfg := m.cfgMgr.Get()
	entries, err := os.ReadDir(cfg.AuthDir)
	if err != nil {
		return nil
	}

	var files []map[string]string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "codex") || !strings.HasSuffix(name, ".json") {
			continue
		}
		files = append(files, map[string]string{
			"filename": name,
		})
	}
	return files
}

// uniquePath appends a timestamp suffix if the path already exists.
func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	return fmt.Sprintf("%s_%d%s", base, time.Now().UnixMilli(), ext)
}

// moveFile moves a file from src to dst.
// Uses os.Rename first; falls back to copy+remove only on cross-device (EXDEV).
func moveFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}

	// Only fallback to copy on cross-device error
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		if errors.Is(linkErr.Err, syscall.EXDEV) {
			return copyAndRemove(src, dst)
		}
	}
	return err
}

func copyAndRemove(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	info, err := srcFile.Stat()
	if err != nil {
		return err
	}

	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, info.Mode())
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		os.Remove(dst)
		return err
	}

	if err := dstFile.Sync(); err != nil {
		os.Remove(dst)
		return err
	}

	srcFile.Close()
	return os.Remove(src)
}
