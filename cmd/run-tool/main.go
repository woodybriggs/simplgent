package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"simplgent/internal/luasbox"
	"simplgent/internal/markdown"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	// Extract --args value manually so it works in any position.
	var argsStr string
	var positional []string
	for i := 1; i < len(os.Args); i++ {
		if os.Args[i] == "--args" && i+1 < len(os.Args) {
			argsStr = os.Args[i+1]
			i++
		} else if strings.HasPrefix(os.Args[i], "--args=") {
			argsStr = strings.TrimPrefix(os.Args[i], "--args=")
		} else {
			positional = append(positional, os.Args[i])
		}
	}

	if argsStr == "" {
		argsStr = "{}"
	}

	if len(positional) < 1 {
		printUsage()
		os.Exit(1)
	}

	toolPath := positional[0]

	// Parse the tool markdown.
	fm, _, err := markdown.ParseFile(toolPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if fm.Script == "" {
		fmt.Fprintf(os.Stderr, "error: tool %q is not a Lua tool (no script field)\n", fm.Name)
		os.Exit(1)
	}

	// Resolve the script path relative to the tool file.
	scriptPath := fm.Script
	if !filepath.IsAbs(scriptPath) {
		scriptPath = filepath.Join(filepath.Dir(toolPath), scriptPath)
	}

	// Parse the Lua table arguments.
	toolArgs, err := luasbox.ParseLuaTable(argsStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error parsing args: %v\n", err)
		os.Exit(1)
	}

	// Execute the script.
	sb := luasbox.NewSandbox(fm.Policy, nil)
	defer sb.Close()

	output, err := sb.Execute(scriptPath, toolArgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if output != "" {
		fmt.Print(output)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, "Usage: simplgent-run-tool [--args '{...}'] <tool.md>\n\n")
	fmt.Fprintf(os.Stderr, "Execute a Lua-backed tool with the given arguments.\n\n")
	fmt.Fprintf(os.Stderr, "Flags:\n")
	fmt.Fprintf(os.Stderr, "  --args '{ key = value }'   Lua table of arguments\n\n")
	fmt.Fprintf(os.Stderr, "Examples:\n")
	fmt.Fprintf(os.Stderr, "  simplgent-run-tool tools/glob.md --args '{ pattern = \"*.go\" }'\n")
	fmt.Fprintf(os.Stderr, "  simplgent-run-tool --args '{ input = \"hello\" }' tools/summarize.md\n")
}
