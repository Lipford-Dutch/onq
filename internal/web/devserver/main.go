// Command devserver serves the web UI over a data folder, for looking at
// it in a browser while working on it. It is not part of onq; onq serve
// mounts the same handler.
//
//	go run ./internal/web/devserver -data <dir> [-addr 127.0.0.1:8080]
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Lipford-Dutch/onq/internal/secrets"
	"github.com/Lipford-Dutch/onq/internal/store"
	"github.com/Lipford-Dutch/onq/internal/web"
)

func main() {
	data := flag.String("data", "", "the data folder (required)")
	addr := flag.String("addr", "127.0.0.1:0", "the loopback address to listen on")
	flag.Parse()
	if *data == "" {
		fmt.Fprintln(os.Stderr, "usage: go run ./internal/web/devserver -data <dir> [-addr 127.0.0.1:8080]")
		os.Exit(2)
	}
	sec, warnings, err := secrets.Load(filepath.Join(*data, secrets.FileName), os.Environ())
	if err != nil {
		log.Fatal(err)
	}
	for _, w := range warnings {
		log.Print(w)
	}
	db, err := store.Open(*data)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	folder := &web.Folder{DB: db, Data: *data, Secrets: sec}
	h := web.New(web.Options{History: folder, Workflows: folder, Runner: folder, Redactor: secrets.NewRedactor(sec)})
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	if ip := ln.Addr().(*net.TCPAddr).IP; !ip.IsLoopback() {
		log.Fatalf("devserver listens on loopback only, not %s", ip)
	}
	fmt.Printf("http://%s/\n", ln.Addr())
	log.Fatal(http.Serve(ln, h))
}
