package tools

import (
	"strings"
)

// RiskLevel classifies a bash command by its potential for system impact.
type RiskLevel int

const (
	RiskSafe       RiskLevel = iota // Read-only, no side effects
	RiskModerate                     // Local writes, builds, tests
	RiskDangerous                    // Can delete files, modify system state
	RiskBlocked                      // Should never run (rm -rf /, dd, etc.)
)

func (r RiskLevel) String() string {
	switch r {
	case RiskSafe:
		return "safe"
	case RiskModerate:
		return "moderate"
	case RiskDangerous:
		return "dangerous"
	case RiskBlocked:
		return "blocked"
	default:
		return "unknown"
	}
}

// ClassifyCommand parses a bash command and returns its risk level.
// It uses keyword matching and structural analysis — not a full shell parser.
func ClassifyCommand(command string) RiskLevel {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return RiskSafe
	}

	// Check for pipe-to-shell patterns in the full command before splitting.
	// e.g., "curl https://... | sh" or "wget ... | bash"
	if isPipeToShell(trimmed) {
		return RiskDangerous
	}

	// Split into pipeline segments and classify each.
	// The overall risk is the highest risk of any segment.
	segments := strings.Split(trimmed, "|")
	highest := RiskSafe
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		risk := classifySegment(seg)
		if risk > highest {
			highest = risk
		}
	}

	// Check for chained commands (&&, ||, ;)
	for _, op := range []string{"&&", "||", ";"} {
		if strings.Contains(trimmed, op) {
			parts := strings.Split(trimmed, op)
			for _, part := range parts {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				risk := classifySegment(part)
				if risk > highest {
					highest = risk
				}
			}
		}
	}

	return highest
}

// isPipeToShell checks if a command pipes output to a shell interpreter.
func isPipeToShell(cmd string) bool {
	shellCmds := []string{"sh", "bash", "zsh", "fish"}
	for _, shell := range shellCmds {
		// Match "| sh", "| bash", etc. — with optional flags like "sh -c"
		if strings.Contains(cmd, "| "+shell) || strings.Contains(cmd, "| "+shell+" ") {
			return true
		}
	}
	return false
}

// classifySegment classifies a single pipeline segment (no pipes).
func classifySegment(seg string) RiskLevel {
	words := strings.Fields(seg)
	if len(words) == 0 {
		return RiskSafe
	}

	// Strip env VAR=value prefixes to find the actual command.
	cmdIdx := 0
	for i, w := range words {
		if strings.Contains(w, "=") && !strings.HasPrefix(w, "-") {
			cmdIdx = i + 1
		} else {
			break
		}
	}
	if cmdIdx >= len(words) {
		return RiskSafe
	}

	// Get the base command name (strip path prefix).
	cmd := words[cmdIdx]
	cmd = baseCommand(cmd)

	// Check for blocked commands first — absolute no-go.
	if isBlocked(cmd, words[cmdIdx:]) {
		return RiskBlocked
	}

	// Check dangerous commands (needs the full segment for pipe-to-shell detection).
	if isDangerous(cmd, words[cmdIdx:], seg) {
		return RiskDangerous
	}

	// Check moderate commands.
	if isModerate(cmd, words[cmdIdx:]) {
		return RiskModerate
	}

	return RiskSafe
}

// baseCommand extracts the command name from a path like /usr/bin/rm.
func baseCommand(cmd string) string {
	if idx := strings.LastIndex(cmd, "/"); idx >= 0 {
		cmd = cmd[idx+1:]
	}
	return cmd
}

// isBlocked returns true for commands that should never be allowed.
func isBlocked(cmd string, args []string) bool {
	switch cmd {
	case "rm", "rmdir":
		// rm -rf / or rm -r /
		full := strings.Join(args, " ")
		if strings.Contains(full, "rf /") || strings.Contains(full, "r /") ||
			strings.Contains(full, "rf /*") || strings.Contains(full, "r /*") {
			return true
		}
		// rm on critical system paths
		for _, arg := range args {
			if isSystemPath(arg) {
				return true
			}
		}
	case "dd":
		// dd writing to devices
		full := strings.Join(args, " ")
		if strings.Contains(full, "of=/dev") {
			return true
		}
	case "mkfs", "fdisk", "parted":
		return true
	case "shutdown", "reboot", "halt", "poweroff":
		return true
	}

	// Check prefix matches for commands like mkfs.ext4.
	if strings.HasPrefix(cmd, "mkfs") || strings.HasPrefix(cmd, "fdisk") {
		return true
	}

	return false
}

// isDangerous returns true for commands that can delete data or modify system state.
func isDangerous(cmd string, args []string, fullSegment string) bool {
	switch cmd {
	case "rm", "rmdir":
		return true
	case "kill", "killall", "pkill":
		return true
	case "mv":
		// Moving to system directories
		for _, arg := range args {
			if isSystemPath(arg) {
				return true
			}
		}
	case "sudo":
		return true
	case "su":
		return true
	case "mount", "umount":
		return true
	case "systemctl", "service":
		return true
	case "crontab":
		return true
	case "iptables", "nft":
		return true
	case "useradd", "userdel", "usermod", "groupadd", "groupdel":
		return true
	case "passwd":
		return true
	case "chmod", "chown":
		// Recursive on system paths
		for _, arg := range args {
			if arg == "-R" || strings.HasPrefix(arg, "-R") {
				// Check remaining args for system paths
				for _, a := range args {
					if isSystemPath(a) {
						return true
					}
				}
			}
		}
	case "curl", "wget":
		// Piping curl/wget output to shell (check the full segment, not just args)
		if strings.Contains(fullSegment, "| sh") || strings.Contains(fullSegment, "| bash") ||
			strings.Contains(fullSegment, "| zsh") {
			return true
		}
	case "eval":
		return true
	case "exec":
		return true
	}
	return false
}

// isModerate returns true for commands that modify local files or run builds.
func isModerate(cmd string, args []string) bool {
	switch cmd {
	case "go":
		return true // go build, go test, go install, etc.
	case "npm", "npx", "yarn", "pnpm":
		return true
	case "pip", "pip3", "uv":
		return true
	case "cargo":
		return true
	case "make", "cmake":
		return true
	case "git":
		// git add, commit, push, checkout, reset, etc. — all moderate
		return true
	case "cp", "scp":
		return true
	case "touch", "mkdir":
		return true
	case "ln":
		return true
	case "tar", "zip", "unzip", "gunzip":
		return true
	case "docker", "docker-compose", "kubectl":
		return true
	case "apt", "apt-get", "yum", "dnf", "brew", "pacman", "pipx":
		return true
	case "sed", "awk":
		// In-place editing
		for _, arg := range args {
			if arg == "-i" || strings.HasPrefix(arg, "-i") {
				return true
			}
		}
	case "tee":
		return true
	case "install":
		return true
	case "patch":
		return true
	}
	return false
}

// isSystemPath checks if a path points to a critical system directory.
func isSystemPath(path string) bool {
	systemPaths := []string{
		"/", "/bin", "/sbin", "/usr", "/etc", "/var", "/lib", "/boot",
		"/dev", "/proc", "/sys", "/root", "/home",
		"/usr/local", "/usr/local/bin", "/usr/local/sbin", "/usr/local/lib",
	}
	cleaned := strings.TrimRight(path, "/")
	for _, sp := range systemPaths {
		if cleaned == sp {
			return true
		}
	}
	return false
}
