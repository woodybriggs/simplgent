package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"simplgent"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	storeDir := flag.String("store", "threads", "thread store directory")
	flag.Parse()

	system, err := simplgent.NewSystem(".", *storeDir, os.Stdout)
	if err != nil {
		log.Fatalf("failed to initialize system: %v", err)
	}

	server := simplgent.NewServer(system)
	fmt.Printf("simplgent server listening on %s\n", *addr)
	err = server.Listen(*addr)
	system.Close()
	log.Fatal(err)
}
