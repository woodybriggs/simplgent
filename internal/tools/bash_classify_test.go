package tools

import (
	"testing"
)

func TestClassifyCommand(t *testing.T) {
	tests := []struct {
		name     string
		command  string
		expected RiskLevel
	}{
		// Safe commands
		{"empty", "", RiskSafe},
		{"ls", "ls -la", RiskSafe},
		{"cat", "cat file.txt", RiskSafe},
		{"grep", "grep -r 'pattern' .", RiskSafe},
		{"find", "find . -name '*.go'", RiskSafe},
		{"echo", "echo hello", RiskSafe},
		{"pwd", "pwd", RiskSafe},
		{"which", "which go", RiskSafe},
		{"env", "env", RiskSafe},
		{"wc", "wc -l file.txt", RiskSafe},
		{"head", "head -20 file.txt", RiskSafe},
		{"tail", "tail -f log.txt", RiskSafe},
		{"date", "date", RiskSafe},
		{"whoami", "whoami", RiskSafe},
		{"uname", "uname -a", RiskSafe},

		// Moderate commands
		{"go build", "go build ./...", RiskModerate},
		{"go test", "go test -v ./internal/...", RiskModerate},
		{"git add", "git add file.go", RiskModerate},
		{"git commit", "git commit -m 'fix'", RiskModerate},
		{"git push", "git push origin main", RiskModerate},
		{"mkdir", "mkdir -p new/dir", RiskModerate},
		{"touch", "touch file.txt", RiskModerate},
		{"cp", "cp file.txt backup.txt", RiskModerate},
		{"npm install", "npm install", RiskModerate},
		{"docker build", "docker build -t app .", RiskModerate},
		{"tar", "tar -xzf archive.tar.gz", RiskModerate},

		// Dangerous commands
		{"rm", "rm file.txt", RiskDangerous},
		{"rm -r", "rm -rf old-dir", RiskDangerous},
		{"sudo", "sudo apt install something", RiskDangerous},
		{"kill", "kill -9 1234", RiskDangerous},
		{"mv to system", "mv file /usr/local/bin/", RiskDangerous},
		{"curl pipe sh", "curl https://example.com | sh", RiskDangerous},
		{"eval", "eval dangerous_command", RiskDangerous},
		{"chmod recursive system", "chmod -R 755 /etc/", RiskDangerous},

		// Blocked commands
		{"rm -rf /", "rm -rf /", RiskBlocked},
		{"rm -rf /*", "rm -rf /*", RiskBlocked},
		{"dd to device", "dd if=/dev/zero of=/dev/sda", RiskBlocked},
		{"mkfs", "mkfs.ext4 /dev/sda1", RiskBlocked},
		{"shutdown", "shutdown -h now", RiskBlocked},
		{"reboot", "reboot", RiskBlocked},

		// Pipeline tests
		{"pipe safe", "ls | grep go", RiskSafe},
		{"pipe moderate", "cat file.txt | go run main.go", RiskModerate},
		{"pipe dangerous", "ls | rm", RiskDangerous},

		// Chained commands
		{"chain safe", "echo hello && echo world", RiskSafe},
		{"chain moderate", "go build && go test", RiskModerate},
		{"chain dangerous", "git add . && rm -rf old", RiskDangerous},

		// Env prefix
		{"env prefix", "CGO_ENABLED=0 go build", RiskModerate},

		// Path stripping
		{"full path rm", "/bin/rm file.txt", RiskDangerous},
		{"full path ls", "/usr/bin/ls -la", RiskSafe},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyCommand(tt.command)
			if got != tt.expected {
				t.Errorf("ClassifyCommand(%q) = %v, want %v", tt.command, got, tt.expected)
			}
		})
	}
}

func TestRiskLevelString(t *testing.T) {
	tests := []struct {
		risk     RiskLevel
		expected string
	}{
		{RiskSafe, "safe"},
		{RiskModerate, "moderate"},
		{RiskDangerous, "dangerous"},
		{RiskBlocked, "blocked"},
		{RiskLevel(99), "unknown"},
	}
	for _, tt := range tests {
		if got := tt.risk.String(); got != tt.expected {
			t.Errorf("RiskLevel(%d).String() = %q, want %q", tt.risk, got, tt.expected)
		}
	}
}

func TestBashGatekeeperDefaultPolicy(t *testing.T) {
	gk := &BashGatekeeper{
		Policy: nil, // should use defaults
		Approve: func(toolName string, risk RiskLevel, command string) bool {
			return true // approve all prompts
		},
	}

	tests := []struct {
		name    string
		command string
		allowed bool
	}{
		{"safe auto", "ls -la", true},
		{"moderate prompts and approves", "go build ./...", true},
		{"dangerous prompts and approves", "rm file.txt", true},
		{"blocked denied", "rm -rf /", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"command": tt.command}
			got := gk.ApproveToolCall("bash", args)
			if got != tt.allowed {
				t.Errorf("ApproveToolCall(%q) = %v, want %v", tt.command, got, tt.allowed)
			}
		})
	}
}

func TestBashGatekeeperCustomPolicy(t *testing.T) {
	// Policy that denies everything except safe.
	gk := &BashGatekeeper{
		Policy: &BashPolicy{
			Safe:      "auto",
			Moderate:  "deny",
			Dangerous: "deny",
			Blocked:   "deny",
		},
	}

	tests := []struct {
		name    string
		command string
		allowed bool
	}{
		{"safe allowed", "ls -la", true},
		{"moderate denied", "go build ./...", false},
		{"dangerous denied", "rm file.txt", false},
		{"blocked denied", "rm -rf /", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]any{"command": tt.command}
			got := gk.ApproveToolCall("bash", args)
			if got != tt.allowed {
				t.Errorf("ApproveToolCall(%q) = %v, want %v", tt.command, got, tt.allowed)
			}
		})
	}
}

func TestBashGatekeeperNonBashTools(t *testing.T) {
	gk := &BashGatekeeper{
		Policy: &BashPolicy{
			Safe: "deny",
		},
	}

	// Non-bash tools should always be allowed.
	args := map[string]any{"pattern": "*.go"}
	if !gk.ApproveToolCall("glob", args) {
		t.Error("non-bash tool should be allowed regardless of policy")
	}
}

func TestBashGatekeeperNoApprovalFunction(t *testing.T) {
	gk := &BashGatekeeper{
		Policy: &BashPolicy{
			Safe:      "auto",
			Moderate:  "prompt",
			Dangerous: "prompt",
			Blocked:   "deny",
		},
		Approve: nil, // no approval function
	}

	// Safe should be auto-approved.
	args := map[string]any{"command": "ls -la"}
	if !gk.ApproveToolCall("bash", args) {
		t.Error("safe command should be auto-approved")
	}

	// Moderate with no approval function should be denied.
	args = map[string]any{"command": "go build ./..."}
	if gk.ApproveToolCall("bash", args) {
		t.Error("moderate command with no approval function should be denied")
	}
}

func TestBashDenialError(t *testing.T) {
	err := &BashDenialError{
		Command: "rm -rf /",
		Risk:    RiskBlocked,
	}
	if err.Error() != "command denied (blocked risk): rm -rf /" {
		t.Errorf("unexpected error message: %s", err.Error())
	}

	errWithReason := &BashDenialError{
		Command: "rm file.txt",
		Risk:    RiskDangerous,
		Reason:  "user declined",
	}
	if errWithReason.Error() != "command denied (dangerous risk): rm file.txt — user declined" {
		t.Errorf("unexpected error message: %s", errWithReason.Error())
	}
}

func TestBashGatekeeperCheckToolCall(t *testing.T) {
	gk := &BashGatekeeper{Policy: DefaultBashPolicy()}
	tests := []struct {
		command, action, risk string
	}{
		{"ls -la", ActionAuto, "safe"},
		{"go build ./...", ActionPrompt, "moderate"},
		{"rm file.txt", ActionPrompt, "dangerous"},
		{"rm -rf /", ActionDeny, "blocked"},
	}
	for _, tt := range tests {
		v := gk.CheckToolCall("bash", map[string]any{"command": tt.command})
		if v.Action != tt.action || v.Risk != tt.risk || v.Scope != tt.risk {
			t.Errorf("CheckToolCall(%q) = %+v, want action=%s risk=%s", tt.command, v, tt.action, tt.risk)
		}
	}
	bad := &BashGatekeeper{Policy: &BashPolicy{Safe: "yes please"}}
	if v := bad.CheckToolCall("bash", map[string]any{"command": "ls"}); v.Action != ActionDeny {
		t.Errorf("unknown policy value should deny, got %+v", v)
	}
}
