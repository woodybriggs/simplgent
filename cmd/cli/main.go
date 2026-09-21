package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"simplgent"
	"os"
	"strings"
)

func main() {
	storeDir := flag.String("store", "threads", "thread store directory")
	flag.Parse()

	system, err := simplgent.NewSystem(".", *storeDir, os.Stderr)
	if err != nil {
		log.Fatalf("failed to initialize system: %v", err)
	}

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
			case "error":
				fmt.Printf("\nerror: %s\n", event.Error)
			case "done":
				fmt.Printf("\n\n")
			}
		}
	}
}
