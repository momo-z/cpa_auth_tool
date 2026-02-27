package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var resetAtRe = regexp.MustCompile(`_resetAt\d+`)

// stripResetAt removes any _resetAt{timestamp} suffix from a filename.
func stripResetAt(name string) string {
	return resetAtRe.ReplaceAllString(name, "")
}

// addResetAt strips old suffix then adds _resetAt{ts} before .json extension.
func addResetAt(name string, resetAt int64) string {
	stripped := stripResetAt(name)
	ext := filepath.Ext(stripped)
	base := strings.TrimSuffix(stripped, ext)
	return fmt.Sprintf("%s_resetAt%d%s", base, resetAt, ext)
}

// parseResetAt extracts the unix timestamp from _resetAt{ts} in a filename. Returns 0 if absent.
func parseResetAt(name string) int64 {
	m := regexp.MustCompile(`_resetAt(\d+)`).FindStringSubmatch(name)
	if len(m) < 2 {
		return 0
	}
	ts, _ := strconv.ParseInt(m[1], 10, 64)
	return ts
}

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
	now := time.Now().Unix()

	log.Printf("[rotation] === start (%s) === auth_dir=%s backup_dir=%s invalid_dir=%s threshold=%d target=%d workers=%d",
		trigger, cfg.AuthDir, cfg.BackupDir, cfg.InvalidDir, cfg.UsedPercentThreshold, cfg.TargetAuthCount, cfg.CheckWorkers)

	rotLog := &RotationLog{
		Timestamp: time.Now().Format(time.RFC3339),
		Trigger:   trigger,
	}

	if err := os.MkdirAll(cfg.AuthDir, 0750); err != nil {
		return nil, fmt.Errorf("create auth dir: %w", err)
	}
	if err := os.MkdirAll(cfg.BackupDir, 0750); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}
	if err := os.MkdirAll(cfg.InvalidDir, 0750); err != nil {
		return nil, fmt.Errorf("create invalid dir: %w", err)
	}

	tmpDir := filepath.Join(cfg.AuthDir, ".tmp_rotation")
	if err := os.MkdirAll(tmpDir, 0750); err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.Remove(tmpDir)

	entries, err := os.ReadDir(cfg.AuthDir)
	if err != nil {
		return nil, fmt.Errorf("read auth dir: %w", err)
	}

	remaining := 0
	codexCount := 0
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && strings.HasPrefix(n, "codex") && strings.HasSuffix(n, ".json") {
			codexCount++
		}
	}
	log.Printf("[rotation] found %d codex*.json files in auth_dir (total entries: %d)", codexCount, len(entries))

	type checkTask struct {
		name          string
		filePath      string
		cachedResetAt int64
		skipCheck     bool
		result        CheckResult
	}
	type checkJob struct {
		index    int
		filePath string
	}
	type checkResult struct {
		index  int
		result CheckResult
	}

	var tasks []checkTask
	var checkIndexes []int
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, "codex") || !strings.HasSuffix(name, ".json") {
			continue
		}

		filePath := filepath.Join(cfg.AuthDir, name)
		cachedResetAt := parseResetAt(name)
		task := checkTask{
			name:          name,
			filePath:      filePath,
			cachedResetAt: cachedResetAt,
			skipCheck:     cachedResetAt > 0 && now < cachedResetAt,
		}
		tasks = append(tasks, task)
		if !task.skipCheck {
			checkIndexes = append(checkIndexes, len(tasks)-1)
		}
	}

	for _, idx := range checkIndexes {
		tasks[idx].result = checker.CheckFile(tasks[idx].filePath)
	}

	// Step 3: Apply actions in original file order
	for _, task := range tasks {
		name := task.name
		filePath := task.filePath
		fr := FileResult{Filename: name}

		if task.skipCheck {
			log.Printf("[rotation] skipped %s (cached reset_at %s, %ds remaining)",
				name, time.Unix(task.cachedResetAt, 0).Format(time.RFC3339), task.cachedResetAt-now)
			dst := filepath.Join(tmpDir, name)
			if err := moveFile(filePath, dst); err != nil {
				log.Printf("[rotation] failed to move skipped %s to temp: %v", name, err)
				fr.Action = "error"
				remaining++
			} else {
				fr.Action = "skipped"
			}
			rotLog.Results = append(rotLog.Results, fr)
			continue
		}

		result := task.result
		fr.UsedPercent = result.UsedPercent
		fr.StatusCode = result.StatusCode

		if result.Err != nil {
			log.Printf("[rotation] error checking %s: %v", name, result.Err)
			fr.Action = "error"
			remaining++
		} else if result.StatusCode == 401 || result.StatusCode == 403 || result.StatusCode == 423 {
			// Banned: strip resetAt suffix, add banned_ prefix, move to invalid_dir
			cleanName := stripResetAt(name)
			bannedName := "banned_" + cleanName
			dst := uniquePath(filepath.Join(cfg.InvalidDir, bannedName))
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
			// Over threshold: rename with _resetAt suffix and move to temp
			dstName := name
			if result.ResetAt > 0 {
				dstName = addResetAt(name, result.ResetAt)
			}
			dst := filepath.Join(tmpDir, dstName)
			if err := moveFile(filePath, dst); err != nil {
				log.Printf("[rotation] failed to move %s to temp: %v", name, err)
				fr.Action = "error"
				remaining++
			} else {
				log.Printf("[rotation] rotated %s (used %d%%, reset_at %d) -> %s",
					name, result.UsedPercent, result.ResetAt, dstName)
				fr.Action = "rotated"
			}
		} else {
			// Under threshold: strip _resetAt suffix if present (it has recovered)
			cleanName := stripResetAt(name)
			if cleanName != name {
				newPath := filepath.Join(cfg.AuthDir, cleanName)
				if err := os.Rename(filePath, newPath); err != nil {
					log.Printf("[rotation] failed to strip resetAt from %s: %v", name, err)
				} else {
					log.Printf("[rotation] kept %s (used %d%%, stripped suffix -> %s)", name, result.UsedPercent, cleanName)
				}
				fr.Filename = cleanName
			} else {
				log.Printf("[rotation] kept %s (used %d%%)", name, result.UsedPercent)
			}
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
			type backupTask struct {
				name          string
				filePath      string
				cachedResetAt int64
				result        CheckResult
			}

			var backupTasks []backupTask
			for _, entry := range backupEntries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasPrefix(name, "codex") || !strings.HasSuffix(name, ".json") {
					continue
				}
				if strings.HasPrefix(name, "banned_") {
					continue
				}
				backupTasks = append(backupTasks, backupTask{
					name:          name,
					filePath:      filepath.Join(cfg.BackupDir, name),
					cachedResetAt: parseResetAt(name),
				})
			}

			checkCount := 0
			if len(backupTasks) > 0 {
				workerCount := cfg.CheckWorkers
				if workerCount < 1 {
					workerCount = 1
				}
				if workerCount > len(backupTasks) {
					workerCount = len(backupTasks)
				}

				jobs := make(chan checkJob)
				results := make(chan checkResult, len(backupTasks))
				var wg sync.WaitGroup
				for i := 0; i < workerCount; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for job := range jobs {
							res := checker.CheckFile(job.filePath)
							results <- checkResult{index: job.index, result: res}
						}
					}()
				}

				for i, task := range backupTasks {
					if task.cachedResetAt > 0 && now < task.cachedResetAt {
						continue
					}
					jobs <- checkJob{index: i, filePath: task.filePath}
					checkCount++
				}
				close(jobs)

				for i := 0; i < checkCount; i++ {
					res := <-results
					backupTasks[res.index].result = res.result
				}
				wg.Wait()
			}

			added := 0
			for _, task := range backupTasks {
				if added >= deficit {
					break
				}
				name := task.name
				filePath := task.filePath

				if task.cachedResetAt > 0 && now < task.cachedResetAt {
					log.Printf("[rotation] backup %s still cooling down (reset_at %s)", name,
						time.Unix(task.cachedResetAt, 0).Format(time.RFC3339))
					continue
				}

				result := task.result
				if result.Err != nil {
					log.Printf("[rotation] error checking backup %s: %v", name, result.Err)
					continue
				}
				if result.StatusCode == 401 || result.StatusCode == 403 || result.StatusCode == 423 {
					cleanName := stripResetAt(name)
					bannedName := "banned_" + cleanName
					dst := uniquePath(filepath.Join(cfg.InvalidDir, bannedName))
					if err := moveFile(filePath, dst); err != nil {
						log.Printf("[rotation] failed to ban backup %s: %v", name, err)
					}
					continue
				}

				if result.UsedPercent < cfg.UsedPercentThreshold {
					// Strip _resetAt suffix when promoting to auth
					cleanName := stripResetAt(name)
					dst := filepath.Join(cfg.AuthDir, cleanName)
					if err := moveFile(filePath, dst); err != nil {
						log.Printf("[rotation] failed to move backup %s to auth: %v", name, err)
						continue
					}
					log.Printf("[rotation] added %s from backup (used %d%%) -> %s", name, result.UsedPercent, cleanName)
					rotLog.Results = append(rotLog.Results, FileResult{
						Filename:    cleanName,
						Action:      "added",
						UsedPercent: result.UsedPercent,
						StatusCode:  result.StatusCode,
					})
					added++
					remaining++
					rotLog.Replaced++
				} else if result.ResetAt > 0 {
					// Over threshold in backup: update _resetAt suffix
					newName := addResetAt(name, result.ResetAt)
					if newName != name {
						os.Rename(filePath, filepath.Join(cfg.BackupDir, newName))
					}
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
