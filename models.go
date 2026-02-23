package main

// AuthFile represents a codex auth JSON file.
type AuthFile struct {
	Type         string `json:"type"`
	Email        string `json:"email"`
	Expired      string `json:"expired"`
	IDToken      string `json:"id_token"`
	AccountID    string `json:"account_id"`
	AccessToken  string `json:"access_token"`
	LastRefresh  string `json:"last_refresh"`
	RefreshToken string `json:"refresh_token"`
}

// ProxyRequest is the request body sent to the management proxy.
type ProxyRequest struct {
	Method string            `json:"method"`
	URL    string            `json:"url"`
	Header map[string]string `json:"header"`
}

// ProxyResponse is the response from the management proxy.
type ProxyResponse struct {
	StatusCode int    `json:"status_code"`
	Body       string `json:"body"`
}

// UsageResponse is the parsed body from the usage API.
type UsageResponse struct {
	RateLimit struct {
		PrimaryWindow struct {
			UsedPercent int   `json:"used_percent"`
			ResetAt     int64 `json:"reset_at"`
		} `json:"primary_window"`
	} `json:"rate_limit"`
}

// CheckResult holds the result of checking a single auth file.
type CheckResult struct {
	StatusCode  int
	UsedPercent int
	ResetAt     int64
	Err         error
}

// RotationLog records one rotation operation.
type RotationLog struct {
	Timestamp string       `json:"timestamp"`
	Trigger   string       `json:"trigger"` // "manual" | "scheduled"
	Results   []FileResult `json:"results"`
	Replaced  int          `json:"replaced"`
	Banned    int          `json:"banned"`
	Remaining int          `json:"remaining"`
}

// FileResult records the action taken on a single file.
type FileResult struct {
	Filename    string `json:"filename"`
	Action      string `json:"action"` // "kept" | "rotated" | "banned" | "added" | "skipped"
	UsedPercent int    `json:"used_percent"`
	StatusCode  int    `json:"status_code"`
}
