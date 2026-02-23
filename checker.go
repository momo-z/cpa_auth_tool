package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// Checker calls the proxy API to check quota for a single auth file.
type Checker struct {
	proxyURL   string
	proxyToken string
	client     *http.Client
}

func NewChecker(proxyURL, proxyToken string) *Checker {
	return &Checker{
		proxyURL:   proxyURL,
		proxyToken: proxyToken,
		client:     &http.Client{Timeout: 30 * time.Second},
	}
}

// CheckFile reads an auth file and queries its usage via the proxy API.
func (c *Checker) CheckFile(filePath string) CheckResult {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return CheckResult{Err: fmt.Errorf("read auth file: %w", err)}
	}

	var auth AuthFile
	if err := json.Unmarshal(data, &auth); err != nil {
		return CheckResult{Err: fmt.Errorf("parse auth file: %w", err)}
	}

	return c.checkUsage(auth.AccessToken, auth.AccountID)
}

func (c *Checker) checkUsage(accessToken, accountID string) CheckResult {
	reqBody := ProxyRequest{
		Method: "GET",
		URL:    "https://chatgpt.com/backend-api/wham/usage",
		Header: map[string]string{
			"Authorization":    "Bearer " + accessToken,
			"Content-Type":     "application/json",
			"User-Agent":       "codex_cli_rs/0.76.0 (Debian 13.0.0; x86_64) WindowsTerminal",
			"Chatgpt-Account-Id": accountID,
		},
	}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return CheckResult{Err: fmt.Errorf("marshal proxy request: %w", err)}
	}

	req, err := http.NewRequest("POST", c.proxyURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return CheckResult{Err: fmt.Errorf("create request: %w", err)}
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Authorization", "Bearer "+c.proxyToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return CheckResult{Err: fmt.Errorf("proxy request: %w", err)}
	}
	defer resp.Body.Close()

	respData, err := io.ReadAll(resp.Body)
	if err != nil {
		return CheckResult{Err: fmt.Errorf("read proxy response: %w", err)}
	}

	var proxyResp ProxyResponse
	if err := json.Unmarshal(respData, &proxyResp); err != nil {
		return CheckResult{Err: fmt.Errorf("parse proxy response: %w", err)}
	}

	// Check for banned status codes
	if proxyResp.StatusCode == 401 || proxyResp.StatusCode == 403 || proxyResp.StatusCode == 423 {
		return CheckResult{StatusCode: proxyResp.StatusCode}
	}

	if proxyResp.StatusCode != 200 {
		return CheckResult{
			StatusCode: proxyResp.StatusCode,
			Err:        fmt.Errorf("unexpected status code: %d", proxyResp.StatusCode),
		}
	}

	// Parse the body (which is a JSON string)
	var usage UsageResponse
	if err := json.Unmarshal([]byte(proxyResp.Body), &usage); err != nil {
		return CheckResult{
			StatusCode: proxyResp.StatusCode,
			Err:        fmt.Errorf("parse usage body: %w", err),
		}
	}

	return CheckResult{
		StatusCode:  proxyResp.StatusCode,
		UsedPercent: usage.RateLimit.PrimaryWindow.UsedPercent,
	}
}
