package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"simplgent"
	"strings"
)

func main() {
	storeDir := flag.String("store", "threads", "thread store directory")
	flag.Parse()

	system, err := simplgent.NewSystem(".", *storeDir, os.Stderr)
	if err != nil {
		log.Fatalf("failed to initialize system: %v", err)
	}
	defer system.Close()

	// Prompt-policy tool calls wait for our stdin answer instead of being
	// denied outright (see the approval_request case below).
	system.EnableApprovals()

	scanner := bufio.NewScanner(os.Stdin)
	var threadID string

	fmt.Println("simplgent")
	fmt.Println()

	for {
		fmt.Print("> ")
		if !scanner.Scan() {
			break
		}

		input := strings.TrimSpace(scanner.Text())
		if input == "" {
			continue
		}
		if input == "quit" || input == "exit" {
			break
		}
		if input == "/new" {
			threadID = ""
			fmt.Println("new thread")
			continue
		}

		events, tid := system.HandleMessage(input, threadID)
		threadID = tid

		for event := range events {
			switch event.Type {
			case "text":
				fmt.Print(strings.ReplaceAll(event.Content, "\r", ""))
			case "tool_call":
				fmt.Printf("\n[calling %s]\n", event.ToolName)
				if event.Arguments != "" {
					var pretty map[string]any
					if json.Unmarshal([]byte(event.Arguments), &pretty) == nil {
						if b, err := json.MarshalIndent(pretty, "  ", "  "); err == nil {
							fmt.Printf("  %s\n", string(b))
						}
					}
				}
			case "tool_result":
				result := strings.ReplaceAll(event.Result, "\r", "")
				if len(result) > 500 {
					result = result[:500] + "..."
				}
				fmt.Printf("[result: %s]\n", result)
			case "approval_request":
				if event.Approval == nil {
					continue
				}
				a := event.Approval
				fmt.Printf("\n[approval] tool=%s risk=%s scope=%s\n", a.Tool, a.Risk, a.Scope)
				fmt.Printf("  arguments: %s\n", strings.ReplaceAll(a.Arguments, "\r", ""))
				fmt.Print("allow? [y=allow, s=allow for session, anything else=deny]: ")
				// Reuse the input scanner: one line, y / s / anything else.
				var d simplgent.ApprovalDecision = simplgent.Deny
				if scanner.Scan() {
					switch strings.ToLower(strings.TrimSpace(scanner.Text())) {
					case "y":
						d = simplgent.Allow
					case "s":
						d = simplgent.AllowSession
					}
				}
				system.ResolveApproval(a.ID, d)
			case "plan_update":
				table, err := formatPlanTable(event.Result)
				if err != nil {
					fmt.Printf("\n[plan] bad snapshot: %v\n", err)
					continue
				}
				if table != "" {
					fmt.Print(table)
				}
			case "error":
				fmt.Printf("\nerror: %s\n", event.Error)
			case "done":
				fmt.Printf("\n\n")
			}
		}
	}
}
